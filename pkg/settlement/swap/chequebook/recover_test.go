// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package chequebook_test

import (
	"bytes"
	"context"
	"errors"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/settlement/swap/chequebook"
	storemock "github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	transactionmock "github.com/ethersphere/bee/v2/pkg/transaction/mock"
)

func TestLookupOwned(t *testing.T) {
	t.Parallel()

	var (
		owner    = common.HexToAddress("0xa1")
		stranger = common.HexToAddress("0xa2")
		mine     = common.HexToAddress("0xc1")
		foreign  = common.HexToAddress("0xc2") // chequebook of another account
		wallet   = common.HexToAddress("0xc3") // not a chequebook
	)
	issuers := map[common.Address]common.Address{mine: owner, foreign: stranger}

	factory := &factoryMock{
		verifyChequebook: func(_ context.Context, address common.Address) error {
			if _, ok := issuers[address]; !ok {
				return chequebook.ErrNotDeployedByFactory
			}
			return nil
		},
	}
	service := transactionmock.New(transactionmock.WithCallFunc(func(_ context.Context, request *transaction.TxRequest) ([]byte, error) {
		switch {
		case bytes.Equal(request.Data, chequebookABI.Methods["issuer"].ID):
			return common.LeftPadBytes(issuers[*request.To].Bytes(), 32), nil
		case bytes.Equal(request.Data, chequebookABI.Methods["liquidBalance"].ID):
			return common.LeftPadBytes([]byte{42}, 32), nil
		}
		return nil, errors.New("unexpected call")
	}))

	for _, tc := range []struct {
		name    string
		address common.Address
		wantErr error
	}{
		{name: "owned", address: mine},
		{name: "not owned", address: foreign, wantErr: chequebook.ErrNotIssuer},
		{name: "not deployed by factory", address: wallet, wantErr: chequebook.ErrNotDeployedByFactory},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := chequebook.LookupOwned(context.Background(), factory, service, tc.address, owner)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("got error %v, want %v", err, tc.wantErr)
			}
			if tc.wantErr == nil && (got.Address != tc.address || got.Balance.Int64() != 42) {
				t.Fatalf("got chequebook %s with balance %d", got.Address, got.Balance)
			}
		})
	}
}

func TestWithdrawOwned(t *testing.T) {
	t.Parallel()

	address := common.HexToAddress("0xc1")
	limit := big.NewInt(42)
	txHash := common.HexToHash("0xdd")

	for _, tc := range []struct {
		name    string
		balance int64
		want    int64
	}{
		{name: "unchanged balance", balance: 42, want: 42},
		{name: "lower balance", balance: 10, want: 10},
		{name: "higher balance", balance: 50, want: 42},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, amount, err := chequebook.WithdrawOwned(context.Background(), transactionmock.New(
				transactionmock.WithABICall(&chequebookABI, address, common.BigToHash(big.NewInt(tc.balance)).Bytes(), "liquidBalance"),
				transactionmock.WithABISend(&chequebookABI, txHash, address, big.NewInt(0), "withdraw", big.NewInt(tc.want)),
				transactionmock.WithWaitForReceiptFunc(func(_ context.Context, hash common.Hash) (*types.Receipt, error) {
					return &types.Receipt{TxHash: hash, Status: types.ReceiptStatusSuccessful}, nil
				}),
			), address, limit)
			if err != nil {
				t.Fatal(err)
			}
			if got.TxHash != txHash {
				t.Fatalf("got transaction %s, want %s", got.TxHash, txHash)
			}
			if amount.Int64() != tc.want {
				t.Fatalf("got amount %d, want %d", amount, tc.want)
			}
		})
	}

	t.Run("empty", func(t *testing.T) {
		t.Parallel()

		// sending is not mocked, so it would return an error
		got, amount, err := chequebook.WithdrawOwned(context.Background(), transactionmock.New(
			transactionmock.WithABICall(&chequebookABI, address, common.Hash{}.Bytes(), "liquidBalance"),
		), address, limit)
		if err != nil {
			t.Fatal(err)
		}
		if got != nil || amount.Sign() != 0 {
			t.Fatalf("got receipt %v and amount %d, want none", got, amount)
		}
	})

	t.Run("not mined in time", func(t *testing.T) {
		t.Parallel()

		_, _, err := chequebook.WithdrawOwned(context.Background(), transactionmock.New(
			transactionmock.WithABICall(&chequebookABI, address, common.BigToHash(limit).Bytes(), "liquidBalance"),
			transactionmock.WithABISend(&chequebookABI, txHash, address, big.NewInt(0), "withdraw", limit),
			transactionmock.WithWaitForReceiptFunc(func(ctx context.Context, _ common.Hash) (*types.Receipt, error) {
				if _, ok := ctx.Deadline(); !ok {
					return nil, errors.New("wait has no time limit")
				}
				return nil, context.DeadlineExceeded
			}),
		), address, limit)
		var timeoutErr *transaction.ReceiptTimeoutError
		if !errors.As(err, &timeoutErr) || timeoutErr.Hash != txHash {
			t.Fatalf("got error %v, want a receipt timeout of %s", err, txHash)
		}
	})
}

func TestCheckPending(t *testing.T) {
	t.Parallel()

	var (
		address = common.HexToAddress("0xc1")
		other   = common.HexToAddress("0xc2")
		stored  = map[common.Hash]*transaction.StoredTransaction{
			common.HexToHash("0xd1"): {To: &address},
			common.HexToHash("0xd2"): {To: &other},
			common.HexToHash("0xd3"): {}, // contract creation
		}
	)

	for _, tc := range []struct {
		name    string
		pending []common.Hash
		wantErr error
	}{
		{name: "none"},
		{name: "other recipients", pending: []common.Hash{common.HexToHash("0xd2"), common.HexToHash("0xd3")}},
		{name: "same chequebook", pending: []common.Hash{common.HexToHash("0xd2"), common.HexToHash("0xd1")}, wantErr: chequebook.ErrPendingTransaction},
		{name: "unknown", pending: []common.Hash{common.HexToHash("0xd4")}, wantErr: transaction.ErrUnknownTransaction},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := chequebook.CheckPending(transactionmock.New(
				transactionmock.WithPendingTransactionsFunc(func() ([]common.Hash, error) { return tc.pending, nil }),
				transactionmock.WithStoredTransactionFunc(func(txHash common.Hash) (*transaction.StoredTransaction, error) {
					tx, ok := stored[txHash]
					if !ok {
						return nil, transaction.ErrUnknownTransaction
					}
					return tx, nil
				}),
			), address)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("got error %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestStoredAddress(t *testing.T) {
	t.Parallel()

	store := storemock.NewStateStore()
	if _, found, err := chequebook.StoredAddress(store); err != nil || found {
		t.Fatalf("got found %v, error %v for an empty store", found, err)
	}

	want := common.HexToAddress("0xabcd")
	if err := store.Put(chequebook.ChequebookKey, want); err != nil {
		t.Fatal(err)
	}
	got, found, err := chequebook.StoredAddress(store)
	if err != nil {
		t.Fatal(err)
	}
	if !found || got != want {
		t.Fatalf("got %s, found %v, want %s", got, found, want)
	}
}
