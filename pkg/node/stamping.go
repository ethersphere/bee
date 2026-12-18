// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"errors"
	"fmt"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/postage"
	"github.com/ethersphere/bee/v2/pkg/postage/postagecontract"
	"github.com/ethersphere/bee/v2/pkg/storage"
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
	Issuers StampIssuers
	// Batches is the node's view of all batches on chain.
	Batches BatchReader
	// Owner is the node's Ethereum address: it owns the node's batches and
	// signs their stamps.
	Owner common.Address
	// NewStamper returns a stamper for one of the node's batches. It signs
	// with the node key and keeps the stamp issued for each chunk identity in
	// the node's stamper store, so a chunk uploaded again keeps its index.
	// The key and the store stay in the node.
	NewStamper func(*postage.StampIssuer) postage.Stamper
	// BlockTime is the chain's block time, used to estimate a batch's TTL.
	BlockTime time.Duration
	// SyncStatus reports whether the postage sync has reached the chain tip,
	// and its error if it failed. Until then bee's postage routes answer 503.
	SyncStatus func() (isDone bool, err error)
	// Contract is the node's postage contract client, to buy and change the
	// node's batches. It is nil when the node has no chain backend (an
	// ultra-light node): no batches, and bee's postage routes answer 403.
	Contract *PostageContract
}

// StampIssuers is the node's stamp issuers as Stamping hands them out: to
// list them, stamp with them and label them. The node adds batches to them,
// follows the chain's batch events and closes them.
type StampIssuers interface {
	StampIssuers() []*postage.StampIssuer
	GetStampIssuer(batchID []byte) (*postage.StampIssuer, func() error, error)
	IssuerUsable(*postage.StampIssuer) bool
	UpdateIssuerLabel(batchID []byte, label string) error
}

// BatchReader reads the node's batch store. The node's postage sync writes
// it.
type BatchReader interface {
	Get(id []byte) (*postage.Batch, error)
	Exists(id []byte) (bool, error)
	Iterate(func(*postage.Batch) (bool, error)) error
	GetChainState() *postage.ChainState
}

// stampIssuers and batchReader hand out a service's methods but not the
// service, so a program can't reach the rest of it (Close, Add, Save).
type stampIssuers struct{ s postage.Service }

func (i stampIssuers) StampIssuers() []*postage.StampIssuer { return i.s.StampIssuers() }

func (i stampIssuers) GetStampIssuer(batchID []byte) (*postage.StampIssuer, func() error, error) {
	return i.s.GetStampIssuer(batchID)
}

func (i stampIssuers) IssuerUsable(issuer *postage.StampIssuer) bool {
	return i.s.IssuerUsable(issuer)
}

func (i stampIssuers) UpdateIssuerLabel(batchID []byte, label string) error {
	return i.s.UpdateIssuerLabel(batchID, label)
}

type batchReader struct{ s postage.Storer }

func (b batchReader) Get(id []byte) (*postage.Batch, error) { return b.s.Get(id) }

func (b batchReader) Exists(id []byte) (bool, error) { return b.s.Exists(id) }

func (b batchReader) Iterate(fn func(*postage.Batch) (bool, error)) error {
	return b.s.Iterate(fn)
}

func (b batchReader) GetChainState() *postage.ChainState { return b.s.GetChainState() }

// PostageContract is the node's postage contract client, for programs that
// buy and change the node's batches.
//
// Client is the one bee's API uses. It sends with the node key through the
// node's transaction service, which keeps the node's nonce sequence; bee
// sends its own transactions (chequebook, staking, redistribution) through
// that service too, so a program must not build a second client with the
// node key: it would hand out the same nonces. A batch the client buys is
// added to the node's stamp issuers.
type PostageContract struct {
	Client postagecontract.Interface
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
