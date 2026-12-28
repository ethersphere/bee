// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package chequebook

import (
	"context"
	"errors"
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/sctx"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	"github.com/ethersphere/bee/v2/pkg/util/abiutil"
	"github.com/ethersphere/go-sw3-abi/sw3abi"
)

// minLogBlockRange is the smallest block range used to search for deposits. An
// RPC endpoint that refuses even this range would need too many requests to
// cover the whole chain.
const minLogBlockRange = 100_000

var (
	// ErrNotIssuer is the error when a chequebook is not owned by the given account.
	ErrNotIssuer = errors.New("chequebook is not owned by this account")

	erc20ABI          = abiutil.MustParseABI(sw3abi.ERC20ABIv0_6_9)
	transferEventType = erc20ABI.Events["Transfer"]
)

// LogFilterer reads event logs from the blockchain.
type LogFilterer interface {
	BlockNumber(ctx context.Context) (uint64, error)
	FilterLogs(ctx context.Context, query ethereum.FilterQuery) ([]types.Log, error)
}

// Owned is a chequebook that belongs to a known account.
type Owned struct {
	Address common.Address
	// Balance is the amount the owner can withdraw. Cheques that are not cashed
	// yet are not deducted, as the blockchain does not know about them.
	Balance *big.Int
}

// StoredAddress returns the address of the chequebook used by the node that
// owns the state store.
func StoredAddress(store storage.StateStorer) (address common.Address, found bool, err error) {
	err = store.Get(chequebookKey, &address)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return common.Address{}, false, nil
		}
		return common.Address{}, false, err
	}
	return address, true, nil
}

// LookupOwned checks that the chequebook was deployed by the factory and is
// owned by owner, and returns it with its balance.
func LookupOwned(ctx context.Context, factory Factory, transactionService transaction.Service, address, owner common.Address) (*Owned, error) {
	if err := factory.VerifyChequebook(ctx, address); err != nil {
		return nil, fmt.Errorf("verify chequebook %s: %w", address, err)
	}

	contract := newChequebookContract(address, transactionService)

	issuer, err := contract.Issuer(ctx)
	if err != nil {
		return nil, fmt.Errorf("read issuer of chequebook %s: %w", address, err)
	}
	if issuer != owner {
		return nil, fmt.Errorf("chequebook %s, owner %s: %w", address, issuer, ErrNotIssuer)
	}

	balance, err := contract.LiquidBalance(ctx)
	if err != nil {
		return nil, fmt.Errorf("read balance of chequebook %s: %w", address, err)
	}

	return &Owned{Address: address, Balance: balance}, nil
}

// FindOwned returns the chequebooks owned by owner that received a deposit from
// it. The factory does not record who owns a chequebook, so they are found
// through the token transfers sent by the owner. A chequebook that was funded
// only from other accounts is not found.
func FindOwned(ctx context.Context, logs LogFilterer, factory Factory, transactionService transaction.Service, owner common.Address) ([]*Owned, error) {
	token, err := factory.ERC20Address(ctx)
	if err != nil {
		return nil, fmt.Errorf("read token address: %w", err)
	}

	recipients, err := transferRecipients(ctx, logs, token, owner)
	if err != nil {
		return nil, err
	}

	var owned []*Owned
	for _, address := range recipients {
		chequebook, err := LookupOwned(ctx, factory, transactionService, address, owner)
		if err != nil {
			if errors.Is(err, ErrNotDeployedByFactory) || errors.Is(err, ErrNotIssuer) {
				continue
			}
			return nil, err
		}
		owned = append(owned, chequebook)
	}
	return owned, nil
}

// transferRecipients returns every address that received the token from sender,
// in the order of the first transfer. It starts with the whole chain and
// reduces the block range when the RPC endpoint refuses it.
func transferRecipients(ctx context.Context, logs LogFilterer, token, sender common.Address) ([]common.Address, error) {
	head, err := logs.BlockNumber(ctx)
	if err != nil {
		return nil, fmt.Errorf("read block number: %w", err)
	}

	var (
		recipients []common.Address
		seen       = make(map[common.Address]struct{})
		blockRange = head + 1
	)
	for from := uint64(0); from <= head; {
		to := min(from+blockRange-1, head)

		// head can be an estimate ahead of the chain, which RPC endpoints refuse,
		// so the last search is open-ended
		var toBlock *big.Int
		if to < head {
			toBlock = new(big.Int).SetUint64(to)
		}

		events, err := logs.FilterLogs(ctx, ethereum.FilterQuery{
			FromBlock: new(big.Int).SetUint64(from),
			ToBlock:   toBlock,
			Addresses: []common.Address{token},
			Topics:    [][]common.Hash{{transferEventType.ID}, {common.BytesToHash(sender.Bytes())}},
		})
		if err != nil {
			if ctx.Err() != nil || blockRange <= minLogBlockRange {
				return nil, fmt.Errorf("search token transfers in blocks %d to %d: %w", from, to, err)
			}
			blockRange = max(blockRange/2, minLogBlockRange)
			continue
		}

		for _, event := range events {
			if len(event.Topics) != 3 {
				continue
			}
			recipient := common.BytesToAddress(event.Topics[2].Bytes())
			if _, ok := seen[recipient]; ok {
				continue
			}
			seen[recipient] = struct{}{}
			recipients = append(recipients, recipient)
		}
		from = to + 1
	}
	return recipients, nil
}

// WithdrawOwned sends the transaction that moves up to limit from the chequebook
// to its owner, which must be the account of the transaction service. It returns
// the withdrawn amount, which is lower than limit when the balance has dropped.
// No transaction is sent when the amount is zero.
func WithdrawOwned(ctx context.Context, transactionService transaction.Service, address common.Address, limit *big.Int) (txHash common.Hash, amount *big.Int, err error) {
	// a cheque could have been cashed since the balance was shown to the user,
	// and withdrawing more than the balance reverts
	amount, err = newChequebookContract(address, transactionService).LiquidBalance(ctx)
	if err != nil {
		return common.Hash{}, nil, fmt.Errorf("read balance: %w", err)
	}
	if amount.Cmp(limit) > 0 {
		amount = limit
	}
	if amount.Sign() == 0 {
		return common.Hash{}, amount, nil
	}

	callData, err := chequebookABI.Pack("withdraw", amount)
	if err != nil {
		return common.Hash{}, nil, err
	}

	txHash, err = transactionService.Send(ctx, &transaction.TxRequest{
		To:          &address,
		Data:        callData,
		GasPrice:    sctx.GetGasPrice(ctx),
		FeePriority: sctx.GetFeePriority(ctx),
		Value:       big.NewInt(0),
		Description: fmt.Sprintf("recovery of %d PLUR from chequebook %s", amount, address),
	}, transaction.DefaultTipBoostPercent)
	if err != nil {
		return common.Hash{}, nil, err
	}
	return txHash, amount, nil
}
