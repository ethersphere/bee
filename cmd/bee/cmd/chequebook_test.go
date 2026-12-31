// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd_test

import (
	"bytes"
	"context"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/cmd/bee/cmd"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/keystore"
	filekeystore "github.com/ethersphere/bee/v2/pkg/keystore/file"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/node"
	"github.com/ethersphere/bee/v2/pkg/settlement/swap/chequebook"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	transactionmock "github.com/ethersphere/bee/v2/pkg/transaction/mock"
)

func TestChequebookRecoverOptions(t *testing.T) {
	t.Parallel()

	const (
		endpoint = "http://127.0.0.1:1"
		address  = "0x0000000000000000000000000000000000000001"
	)

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{name: "invalid address", args: []string{"--address", "0x12", "--blockchain-rpc-endpoint", endpoint}, want: "invalid chequebook address"},
		{name: "no address", args: []string{"--blockchain-rpc-endpoint", endpoint}, want: "no chequebook address"},
		{name: "no endpoint", args: []string{"--address", address}, want: "no blockchain RPC endpoint"},
		{name: "no key", args: []string{"--address", address, "--blockchain-rpc-endpoint", endpoint}, want: "no swarm key"},
		{name: "positional argument", args: []string{"0x12"}, want: "unknown command"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dataDir := t.TempDir()
			args := append([]string{"chequebook", "recover", "--data-dir", dataDir, "--password", "test"}, tc.args...)
			err := newCommand(t, cmd.WithArgs(args...), cmd.WithOutput(new(bytes.Buffer))).Execute()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got error %v, want %q", err, tc.want)
			}

			// a new account must not be created
			entries, err := os.ReadDir(dataDir)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("data directory was changed: %v", entries)
			}
		})
	}
}

// passwordReaderMock returns the passwords in order and then an error.
type passwordReaderMock struct{ passwords []string }

func (r *passwordReaderMock) ReadPassword() (string, error) {
	if len(r.passwords) == 0 {
		return "", errors.New("unexpected password prompt")
	}
	password := r.passwords[0]
	r.passwords = r.passwords[1:]
	return password, nil
}

func TestChequebookRecoverSwarmKeyOnly(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name         string
		prompted     string
		passwordFile bool
		wantInvalid  bool
	}{
		{name: "prompt", prompted: "existing"},
		{name: "wrong password", prompted: "new", wantInvalid: true},
		{name: "password file", passwordFile: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dataDir := t.TempDir()
			keysDir := filepath.Join(dataDir, "keys")
			if _, _, err := filekeystore.New(keysDir).Key("swarm", "existing", crypto.EDGSecp256_K1); err != nil {
				t.Fatal(err)
			}

			args := []string{
				"chequebook", "recover", "--data-dir", dataDir,
				"--address", "0x0000000000000000000000000000000000000001",
				"--blockchain-rpc-endpoint", "http://127.0.0.1:1", // not reachable
			}
			reader := new(passwordReaderMock)
			if tc.prompted != "" {
				reader.passwords = []string{tc.prompted}
			}
			if tc.passwordFile {
				passwordFile := filepath.Join(t.TempDir(), "password")
				if err := os.WriteFile(passwordFile, []byte("existing\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				args = append(args, "--password-file", passwordFile)
			}

			err := newCommand(t, cmd.WithArgs(args...), cmd.WithOutput(new(bytes.Buffer)), cmd.WithPasswordReader(reader)).Execute()
			if tc.wantInvalid {
				if !errors.Is(err, keystore.ErrInvalidPassword) {
					t.Fatalf("got error %v, want %v", err, keystore.ErrInvalidPassword)
				}
			} else if err == nil || !strings.Contains(err.Error(), "init chain") {
				t.Fatalf("got error %v, want it from the unreachable endpoint", err)
			}

			entries, err := os.ReadDir(keysDir)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 1 {
				t.Fatalf("other keys were created: %v", entries)
			}
		})
	}
}

func TestChequebookRecover(t *testing.T) {
	t.Parallel()

	var (
		first  = common.HexToAddress("0x01")
		empty  = common.HexToAddress("0x02")
		second = common.HexToAddress("0x03")
	)
	owned := []*chequebook.Owned{
		{Address: first, Balance: big.NewInt(10)},
		{Address: empty, Balance: big.NewInt(0)},
		{Address: second, Balance: big.NewInt(30)},
	}

	for _, tc := range []struct {
		name    string
		owned   []*chequebook.Owned
		input   string
		yes     bool
		emptied common.Address // has no balance left when withdrawing
		status  uint64
		wantOut string
		want    []common.Address
		wantErr error
	}{
		{name: "confirmed", owned: owned, input: "y\n", status: types.ReceiptStatusSuccessful, want: []common.Address{first, second}},
		{name: "yes option", owned: owned, yes: true, status: types.ReceiptStatusSuccessful, want: []common.Address{first, second}},
		{name: "declined", owned: owned, input: "n\n"},
		{name: "default answer", owned: owned, input: "\n"},
		{name: "no input", owned: owned},
		{name: "only empty", owned: owned[1:2], yes: true, wantOut: "Nothing to withdraw"},
		{name: "emptied is skipped", owned: owned, yes: true, emptied: first, status: types.ReceiptStatusSuccessful, want: []common.Address{second}, wantOut: "Skipped " + first.String()},
		{name: "reverted stops", owned: owned, yes: true, status: types.ReceiptStatusFailed, want: []common.Address{first}, wantErr: transaction.ErrTransactionReverted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var sent []common.Address
			service := transactionmock.New(
				transactionmock.WithCallFunc(func(_ context.Context, request *transaction.TxRequest) ([]byte, error) {
					for _, cb := range tc.owned {
						if cb.Address == *request.To && cb.Address != tc.emptied {
							return common.BigToHash(cb.Balance).Bytes(), nil
						}
					}
					return common.Hash{}.Bytes(), nil
				}),
				transactionmock.WithSendFunc(func(_ context.Context, request *transaction.TxRequest, _ int) (common.Hash, error) {
					sent = append(sent, *request.To)
					return common.HexToHash("0xaa"), nil
				}),
				transactionmock.WithWaitForReceiptFunc(func(context.Context, common.Hash) (*types.Receipt, error) {
					return &types.Receipt{Status: tc.status}, nil
				}),
			)

			var out bytes.Buffer
			err := cmd.RecoverChequebooksForTest(context.Background(), strings.NewReader(tc.input), &out, service, tc.owned, tc.yes)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("got error %v, want %v", err, tc.wantErr)
			}
			if !strings.Contains(out.String(), tc.wantOut) {
				t.Fatalf("got output %q, want %q", out.String(), tc.wantOut)
			}
			if len(sent) != len(tc.want) {
				t.Fatalf("got withdrawals from %v, want %v", sent, tc.want)
			}
			for i := range sent {
				if sent[i] != tc.want[i] {
					t.Fatalf("got withdrawals from %v, want %v", sent, tc.want)
				}
			}
		})
	}
}

func TestFormatTokenAmount(t *testing.T) {
	t.Parallel()

	for plur, want := range map[string]string{
		"0":                    "0",
		"1":                    "0.0000000000000001",
		"10000000000000000":    "1",
		"15000000000000000":    "1.5",
		"1234567890000000000":  "123.456789",
		"10000000000000000001": "1000.0000000000000001",
	} {
		v, ok := new(big.Int).SetString(plur, 10)
		if !ok {
			t.Fatalf("invalid number %q", plur)
		}
		if got := cmd.FormatTokenAmount(v); got != want {
			t.Errorf("amount %s: got %q, want %q", plur, got, want)
		}
	}
}

func TestWarnForgetChequebook(t *testing.T) {
	t.Parallel()

	address := common.HexToAddress("0xabcd")

	warn := func(dataDir string) string {
		var out bytes.Buffer
		cmd.WarnForgetChequebook(log.NewLogger(t.Name(), log.WithSink(&out), log.WithVerbosity(log.VerbosityAll)), dataDir)
		return out.String()
	}

	t.Run("stored chequebook", func(t *testing.T) {
		t.Parallel()

		dataDir := t.TempDir()
		store, _, err := node.InitStateStore(log.Noop, dataDir, 10)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Put("swap_chequebook", address); err != nil {
			t.Fatal(err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		if got := warn(dataDir); !strings.Contains(strings.ToLower(got), strings.ToLower(address.Hex())) {
			t.Fatalf("address not logged: %q", got)
		}
	})

	t.Run("no statestore", func(t *testing.T) {
		t.Parallel()

		dataDir := t.TempDir()
		if got := warn(dataDir); got != "" {
			t.Fatalf("unexpected warning: %q", got)
		}
		if _, err := os.Stat(filepath.Join(dataDir, "statestore")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("statestore was created: %v", err)
		}
	})
}
