// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"time"

	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/postage"
	"github.com/ethersphere/bee/v2/pkg/storage"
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
}
