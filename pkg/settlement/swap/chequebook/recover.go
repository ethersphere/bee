// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package chequebook

import (
	"context"
	"errors"
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/sctx"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/transaction"
)

// ErrNotIssuer is the error when a chequebook is not owned by the given account.
var ErrNotIssuer = errors.New("chequebook is not owned by this account")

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
