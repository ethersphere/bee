// Copyright 2025 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"context"
	"io"

	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/postage"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/storer"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

var (
	ValidatePublicAddress = validatePublicAddress
	UseEmbeddedSnapshot   = useEmbeddedSnapshot
	IsChainEnabled        = isChainEnabled
	SnapshotSkipReason    = snapshotSkipReason
	ChooseSnapshotSource  = chooseSnapshotSource
)

// RPCTestDeps are the dependencies of the RPC service in tests.
type RPCTestDeps struct {
	Download func(cache bool) storage.Getter
	Push     func(ctx context.Context, ch swarm.Chunk) (storer.DirectUploadResult, error)
	Batches  interface {
		Get(id []byte) (*postage.Batch, error)
		GetChainState() *postage.ChainState
	}
	Signer    crypto.Signer
	Nonce     []byte
	NetworkID uint64
	Radius    uint8
	// Synced is the postage sync status; nil means the sync is over.
	Synced func() (bool, error)
}

type rpcPushFunc func(ctx context.Context, ch swarm.Chunk) (storer.DirectUploadResult, error)

func (f rpcPushFunc) DirectUploadChunk(ctx context.Context, ch swarm.Chunk) (storer.DirectUploadResult, error) {
	return f(ctx, ch)
}

// NewTestRPCService builds the RPC service from test dependencies.
func NewTestRPCService(d RPCTestDeps) RPCService {
	return newRPCService(d.Download, rpcPushFunc(d.Push), d.Batches, rpcSelf{
		signer:    d.Signer,
		nonce:     d.Nonce,
		networkID: d.NetworkID,
		radius:    func() uint8 { return d.Radius },
	}, d.Synced)
}

// NewTestBeeWithClosers builds a Bee with only the push-sync and retrieval
// closer fields set, for exercising the Shutdown closer registration.
func NewTestBeeWithClosers(pushSync, retrieval io.Closer) *Bee {
	return &Bee{
		pushSyncCloser:  pushSync,
		retrievalCloser: retrieval,
	}
}

// ShutdownClosersByName returns the Shutdown fan-out closers keyed by name.
func (b *Bee) ShutdownClosersByName() map[string]io.Closer {
	m := make(map[string]io.Closer)
	for _, nc := range b.shutdownClosers() {
		m[nc.name] = nc.closer
	}
	return m
}

// NewTestBeeWithAPI builds a Bee with only what Shutdown needs and the API
// server and service closers set, for exercising how Shutdown closes the API.
func NewTestBeeWithAPI(apiServer, apiService io.Closer) *Bee {
	return &Bee{
		logger:           log.Noop,
		ctxCancel:        func() {},
		apiCloser:        apiServer,
		apiServiceCloser: apiService,
	}
}

var (
	ApplyAddressOverride = applyAddressOverride
	FromBlock            = fromBlock
)

// CheckRPCSelf checks, as NewBee does, that receipts the node signs for
// itself name overlay.
func CheckRPCSelf(signer crypto.Signer, nonce []byte, networkID uint64, overlay swarm.Address) error {
	return rpcSelf{signer: signer, nonce: nonce, networkID: networkID}.check(overlay)
}

var SharePostageWrites = sharePostageWrites
