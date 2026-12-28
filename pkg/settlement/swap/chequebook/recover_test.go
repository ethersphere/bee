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

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethersphere/bee/v2/pkg/settlement/swap/chequebook"
	storemock "github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	transactionmock "github.com/ethersphere/bee/v2/pkg/transaction/mock"
)

var errRange = errors.New("block range too large")

// transferLog filters token transfers. It refuses ranges over maxRange blocks
// and ranges that end after the last block.
type transferLog struct {
	head      uint64
	ahead     uint64 // how far the reported block number is ahead of head
	maxRange  uint64
	transfers map[uint64]common.Address // recipient by block
	calls     int
}

func (l *transferLog) BlockNumber(context.Context) (uint64, error) {
	return l.head + l.ahead, nil
}

func (l *transferLog) FilterLogs(_ context.Context, q ethereum.FilterQuery) ([]types.Log, error) {
	l.calls++
	from, to := q.FromBlock.Uint64(), l.head
	if q.ToBlock != nil {
		to = q.ToBlock.Uint64()
	}
	if to > l.head || to-from+1 > l.maxRange {
		return nil, errRange
	}
	var logs []types.Log
	for block, recipient := range l.transfers {
		if block >= from && block <= to {
			logs = append(logs, types.Log{Topics: []common.Hash{q.Topics[0][0], q.Topics[1][0], common.BytesToHash(recipient.Bytes())}})
		}
	}
	return logs, nil
}

func TestFindOwned(t *testing.T) {
	t.Parallel()

	var (
		owner    = common.HexToAddress("0xa1")
		stranger = common.HexToAddress("0xa2")
		token    = common.HexToAddress("0xb1")
		mine     = common.HexToAddress("0xc1")
		mineToo  = common.HexToAddress("0xc2")
		foreign  = common.HexToAddress("0xc3") // chequebook of another account
		wallet   = common.HexToAddress("0xc4") // not a chequebook
	)
	issuers := map[common.Address]common.Address{mine: owner, mineToo: owner, foreign: stranger}

	factory := &factoryMock{
		erc20Address: func(context.Context) (common.Address, error) { return token, nil },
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
			return common.LeftPadBytes([]byte{request.To[19]}, 32), nil
		}
		return nil, errors.New("unexpected call")
	}))
	newLogs := func(maxRange uint64) *transferLog {
		return &transferLog{head: 1_000_000, maxRange: maxRange, transfers: map[uint64]common.Address{
			0: mine, 300_000: wallet, 500_000: foreign, 700_000: mine, 1_000_000: mineToo,
		}}
	}

	for _, tc := range []struct {
		name     string
		maxRange uint64
		ahead    uint64
	}{
		{name: "whole chain", maxRange: 1_000_001},
		{name: "estimated head", maxRange: 1_000_001, ahead: 3},
		{name: "limited range", maxRange: 130_000},
		{name: "smallest range", maxRange: 100_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			logs := newLogs(tc.maxRange)
			logs.ahead = tc.ahead
			got, err := chequebook.FindOwned(context.Background(), logs, factory, service, owner)
			if err != nil {
				t.Fatal(err)
			}
			balances := make(map[common.Address]int64)
			for _, cb := range got {
				balances[cb.Address] = cb.Balance.Int64()
			}
			if len(got) != 2 || balances[mine] != 0xc1 || balances[mineToo] != 0xc2 {
				t.Fatalf("got chequebooks %v", balances)
			}
		})
	}

	t.Run("range refused", func(t *testing.T) {
		t.Parallel()

		logs := newLogs(100)
		_, err := chequebook.FindOwned(context.Background(), logs, factory, service, owner)
		if !errors.Is(err, errRange) {
			t.Fatalf("got error %v, want %v", err, errRange)
		}
		if logs.calls > 10 {
			t.Fatalf("got %d requests before giving up", logs.calls)
		}
	})

	t.Run("lookup not owned", func(t *testing.T) {
		t.Parallel()

		_, err := chequebook.LookupOwned(context.Background(), factory, service, foreign, owner)
		if !errors.Is(err, chequebook.ErrNotIssuer) {
			t.Fatalf("got error %v, want %v", err, chequebook.ErrNotIssuer)
		}
	})

	t.Run("lookup not deployed by factory", func(t *testing.T) {
		t.Parallel()

		_, err := chequebook.LookupOwned(context.Background(), factory, service, wallet, owner)
		if !errors.Is(err, chequebook.ErrNotDeployedByFactory) {
			t.Fatalf("got error %v, want %v", err, chequebook.ErrNotDeployedByFactory)
		}
	})
}

func TestTransferTopic(t *testing.T) {
	t.Parallel()

	want := crypto.Keccak256Hash([]byte("Transfer(address,address,uint256)"))
	if chequebook.TransferEventID != want {
		t.Fatalf("got topic %s, want %s", chequebook.TransferEventID, want)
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
			), address, limit)
			if err != nil {
				t.Fatal(err)
			}
			if got != txHash {
				t.Fatalf("got transaction %s, want %s", got, txHash)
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
		if got != (common.Hash{}) || amount.Sign() != 0 {
			t.Fatalf("got transaction %s and amount %d, want none", got, amount)
		}
	})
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
