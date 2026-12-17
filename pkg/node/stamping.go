// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"errors"
	"fmt"
	"time"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/postage"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	"golang.org/x/sync/semaphore"
)

// Stamping is the node's stamping state, for programs that embed the node and
// stamp chunks themselves. They receive it through Bee.Stamping after the
// node starts.
//
// There is one instance per node, and the node's own upload paths use it too.
// So a batch's bucket counters and the stamps already issued are kept once,
// whoever stamps: two copies would hand out the same index twice and
// overwrite chunks.
type Stamping struct {
	// Issuers holds the stamp issuers of the batches this node owns: their
	// bucket counters and whether a batch is usable.
	Issuers postage.Service
	// Stamps is the stamper store: the stamp issued for each batch and chunk
	// identity, so a chunk uploaded again keeps its index.
	Stamps storage.Store
	// Batches is the node's view of all batches on chain.
	Batches postage.Storer
	// Signer signs stamps. It is the node key, the owner of the node's
	// batches.
	Signer crypto.Signer
	// ChainEnabled is false on an ultra-light node, which has no chain
	// backend: no batches, and bee's postage routes answer 403.
	ChainEnabled bool
	// BlockTime is the chain's block time, used to estimate a batch's TTL.
	BlockTime time.Duration
	// SyncStatus reports whether the postage sync has reached the chain tip,
	// and its error if it failed. Until then bee's postage routes answer 503.
	SyncStatus func() (isDone bool, err error)
	// Contract is what a program needs to buy and change the node's batches
	// with its own postage contract client (postagecontract.New). It is nil
	// when the node has no chain backend.
	Contract *PostageContract
}

// PostageContract describes the postage stamp contract the node uses, and the
// node's transaction service to send to it.
//
// The transaction service signs with the node key and keeps the node's nonce
// sequence. Bee sends its own transactions (chequebook, staking,
// redistribution) through it too, so a program that buys batches with the
// node key must use this service: a second one with the same key would hand
// out the same nonces.
type PostageContract struct {
	// Owner is the node's Ethereum address, which owns the batches it buys.
	Owner common.Address
	// Address and ABI are the postage stamp contract's.
	Address common.Address
	ABI     abi.ABI
	// BZZToken is the token the batches are paid with.
	BZZToken common.Address
	// Transactions is the node's transaction service.
	Transactions transaction.Service
	// GasLimit is the fixed gas limit for contract transactions, or 0 to
	// estimate it, as bee does.
	GasLimit uint64
	// MinFeePriority and MaxFeePriority bound the Fee-Priority header, as
	// bee's API does.
	MinFeePriority, MaxFeePriority int
	// Writes allows one batch write (buy, top up, dilute) at a time. Bee's
	// API takes it for its own, and answers 429 while it is held, so a
	// program that sends batch writes takes it too. Two writes at once can
	// fail on chain: each sends an ERC-20 approve that replaces the
	// allowance the other one is about to spend.
	Writes *semaphore.Weighted
}

// StampingParams is what opening the node's stamping state needs.
type StampingParams struct {
	Logger log.Logger
	// DataDir is the node's data directory. Empty means in memory.
	DataDir string
	// Batches is the node's batch store.
	Batches postage.Storer
	ChainID int64
}

// sharePostageWrites returns the lock that allows one batch write at a time
// for bee's API, and gives the same lock to st.Contract, if any, so that the
// API and programs that use st.Contract take turns.
func sharePostageWrites(st *Stamping) *semaphore.Weighted {
	writes := semaphore.NewWeighted(1)
	if st.Contract != nil {
		st.Contract.Writes = writes
	}
	return writes
}

// OpenStampingFunc opens the node's stamping state: the stamper store, and
// the stamp issuers on top of it. It runs once, while the node starts. The
// node uses both for its own upload paths, hands them out as Bee.Stamping,
// and closes them on shutdown, the issuers first.
//
// Options.OpenStamping lets a program that embeds the node and stamps itself
// own the state; without it the node uses OpenStamping. Whoever opens it,
// there is still one instance per node (see Stamping).
//
// It must return both or an error: the node refuses to start with
// ErrNoStampingState otherwise.
type OpenStampingFunc func(StampingParams) (stamps storage.Store, issuers postage.Service, err error)

// ErrNoStampingState is returned when an OpenStampingFunc returns no error but
// no stamper store or no stamp issuers.
var ErrNoStampingState = errors.New("node: the stamping opener returned no stamper store or no stamp issuers")

// OpenStamping is the node's own stamping state: the stamper store in
// <data-dir>/stamperstore, and the stamp issuers read from it. After an
// unclean shutdown the issuers recover their bucket counts from the stamps
// in the store.
func OpenStamping(p StampingParams) (storage.Store, postage.Service, error) {
	stamps, dirty, err := InitStamperStore(p.Logger, p.DataDir, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("stamper store: %w", err)
	}
	issuers, err := postage.NewService(p.Logger, stamps, p.Batches, p.ChainID, dirty)
	if err != nil {
		_ = stamps.Close()
		return nil, nil, fmt.Errorf("postage service: %w", err)
	}
	return stamps, issuers, nil
}
