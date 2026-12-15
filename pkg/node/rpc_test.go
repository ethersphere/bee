// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node_test

import (
	"context"
	"encoding/binary"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/node"
	"github.com/ethersphere/bee/v2/pkg/postage"
	testingpostage "github.com/ethersphere/bee/v2/pkg/postage/testing"
	"github.com/ethersphere/bee/v2/pkg/pusher"
	"github.com/ethersphere/bee/v2/pkg/pushsync"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/storage/inmemchunkstore"
	testingc "github.com/ethersphere/bee/v2/pkg/storage/testing"
	"github.com/ethersphere/bee/v2/pkg/storer"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/topology"
)

const rpcTestNetworkID = 10

func TestRPCServiceRetrieveChunk(t *testing.T) {
	t.Parallel()

	store := inmemchunkstore.New()
	ch := testingc.GenerateTestRandomChunk()
	if err := store.Put(t.Context(), ch); err != nil {
		t.Fatal(err)
	}

	caches := make(chan bool, 1)
	svc := node.NewTestRPCService(node.RPCTestDeps{
		Download: func(cache bool) storage.Getter {
			caches <- cache
			return store
		},
	})

	for _, noCache := range []bool{false, true} {
		got, err := svc.RetrieveChunk(t.Context(), ch.Address(), noCache)
		if err != nil {
			t.Fatalf("no_cache=%t: retrieve: %v", noCache, err)
		}
		if !got.Equal(ch) {
			t.Fatalf("no_cache=%t: got a different chunk", noCache)
		}
		if cache := <-caches; cache == noCache {
			t.Fatalf("no_cache=%t: download used cache=%t", noCache, cache)
		}
	}

	missing := testingc.GenerateTestRandomChunk().Address()
	_, err := svc.RetrieveChunk(t.Context(), missing, false)
	<-caches
	assertChunkError(t, err, missing, node.ChunkErrorNotFound)
	if !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("missing chunk: got %v, want it to wrap %v", err, storage.ErrNotFound)
	}

	_, err = svc.RetrieveChunk(t.Context(), swarm.ZeroAddress, false)
	assertChunkError(t, err, swarm.ZeroAddress, node.ChunkErrorInvalid)
}

func TestRPCServiceRetrieveChunkNoPeer(t *testing.T) {
	t.Parallel()

	svc := node.NewTestRPCService(node.RPCTestDeps{
		Download: func(bool) storage.Getter {
			return storage.GetterFunc(func(context.Context, swarm.Address) (swarm.Chunk, error) {
				return nil, topology.ErrNotFound
			})
		},
	})
	addr := testingc.GenerateTestRandomChunk().Address()
	_, err := svc.RetrieveChunk(t.Context(), addr, false)
	assertChunkError(t, err, addr, node.ChunkErrorUnavailable)
}

func TestRPCServiceUploadChunk(t *testing.T) {
	t.Parallel()

	owner := newTestSigner(t)
	batch := testingpostage.MustNewBatch(testingpostage.WithOwner(ethAddress(t, owner)))
	batches := batchMap{string(batch.ID): batch}

	storerSigner := newTestSigner(t)
	storerNonce := make([]byte, 32)
	storerNonce[0] = 7
	storerOverlay := overlayOf(t, storerSigner, storerNonce)

	self := newTestSigner(t)
	selfNonce := make([]byte, 32)
	selfOverlay := overlayOf(t, self, selfNonce)

	cacChunk := testingc.GenerateTestRandomChunk()
	socChunk := testingc.GenerateTestRandomSoChunk(t, testingc.GenerateTestRandomChunk())

	tests := []struct {
		name       string
		chunk      swarm.Chunk
		stored     bool
		wantStorer swarm.Address
		wantRadius uint8
	}{
		{name: "cac pushed", chunk: cacChunk, wantStorer: storerOverlay, wantRadius: 9},
		{name: "soc pushed", chunk: socChunk, wantStorer: storerOverlay, wantRadius: 9},
		{name: "cac stored by the node", chunk: cacChunk, stored: true, wantStorer: selfOverlay, wantRadius: 4},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			addr := tc.chunk.Address()
			stamp := presignedStamp(t, owner, batch, addr, 0)

			var pushed swarm.Chunk
			svc := node.NewTestRPCService(node.RPCTestDeps{
				Batches: batches,
				Push: func(_ context.Context, ch swarm.Chunk) (storer.DirectUploadResult, error) {
					pushed = ch
					if tc.stored {
						return storer.DirectUploadResult{Stored: true}, nil
					}
					sig, err := storerSigner.Sign(ch.Address().Bytes())
					if err != nil {
						t.Fatal(err)
					}
					return storer.DirectUploadResult{Receipt: &pushsync.Receipt{
						Address: ch.Address(), Signature: sig, Nonce: storerNonce, StorageRadius: 9,
					}}, nil
				},
				Signer:    self,
				Nonce:     selfNonce,
				NetworkID: rpcTestNetworkID,
				Radius:    4,
			})

			receipt, err := svc.UploadChunk(t.Context(), addr, tc.chunk.Data(), stamp)
			if err != nil {
				t.Fatalf("upload: %v", err)
			}
			if pushed == nil || !pushed.Address().Equal(addr) {
				t.Fatalf("pushed %v, want chunk %s", pushed, addr)
			}
			gotStamp, err := pushed.Stamp().MarshalBinary()
			if err != nil {
				t.Fatal(err)
			}
			if string(gotStamp) != string(stamp) {
				t.Fatal("pushed chunk does not carry the caller's stamp")
			}
			if !receipt.Address.Equal(addr) {
				t.Fatalf("receipt address %s, want %s", receipt.Address, addr)
			}
			if !receipt.Storer.Equal(tc.wantStorer) {
				t.Fatalf("receipt storer %s, want %s", receipt.Storer, tc.wantStorer)
			}
			if receipt.StorageRadius != tc.wantRadius {
				t.Fatalf("receipt radius %d, want %d", receipt.StorageRadius, tc.wantRadius)
			}
		})
	}
}

func TestRPCServiceUploadChunkInvalid(t *testing.T) {
	t.Parallel()

	owner := newTestSigner(t)
	batch := testingpostage.MustNewBatch(testingpostage.WithOwner(ethAddress(t, owner)))
	batches := batchMap{string(batch.ID): batch}

	ch := testingc.GenerateTestRandomChunk()
	addr := ch.Address()
	other := testingc.GenerateTestRandomChunk()
	unknownBatch := testingpostage.MustNewBatch(testingpostage.WithOwner(ethAddress(t, owner)))

	tests := []struct {
		name  string
		addr  swarm.Address
		data  []byte
		stamp []byte
	}{
		{name: "zero address", addr: swarm.ZeroAddress, data: ch.Data(), stamp: presignedStamp(t, owner, batch, addr, 0)},
		{name: "data for another address", addr: addr, data: other.Data(), stamp: presignedStamp(t, owner, batch, addr, 0)},
		{name: "data too short", addr: addr, data: ch.Data()[:swarm.SpanSize-1], stamp: presignedStamp(t, owner, batch, addr, 0)},
		{name: "malformed stamp", addr: addr, data: ch.Data(), stamp: []byte{1, 2, 3}},
		{name: "unknown batch", addr: addr, data: ch.Data(), stamp: presignedStamp(t, owner, unknownBatch, addr, 0)},
		{name: "wrong bucket", addr: addr, data: ch.Data(), stamp: presignedStamp(t, owner, batch, addr, 1)},
		{name: "stamp for another chunk", addr: addr, data: ch.Data(), stamp: presignedStamp(t, owner, batch, other.Address(), 0)},
		{name: "not the batch owner", addr: addr, data: ch.Data(), stamp: presignedStamp(t, newTestSigner(t), batch, addr, 0)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			svc := node.NewTestRPCService(node.RPCTestDeps{
				Batches: batches,
				Push: func(context.Context, swarm.Chunk) (storer.DirectUploadResult, error) {
					t.Error("invalid chunk was pushed")
					return storer.DirectUploadResult{}, nil
				},
				NetworkID: rpcTestNetworkID,
			})
			_, err := svc.UploadChunk(t.Context(), tc.addr, tc.data, tc.stamp)
			assertChunkError(t, err, tc.addr, node.ChunkErrorInvalid)
		})
	}
}

func TestRPCServiceUploadChunkPushErrors(t *testing.T) {
	t.Parallel()

	owner := newTestSigner(t)
	batch := testingpostage.MustNewBatch(testingpostage.WithOwner(ethAddress(t, owner)))
	batches := batchMap{string(batch.ID): batch}
	ch := testingc.GenerateTestRandomChunk()
	stamp := presignedStamp(t, owner, batch, ch.Address(), 0)

	tests := []struct {
		name      string
		result    storer.DirectUploadResult
		err       error
		batchGone bool // the batch is removed while the chunk is pushed
		wantCode  node.ChunkErrorCode
		wantErr   []error
	}{
		{name: "no node in the neighborhood took it", err: pusher.ErrCouldNotSync, wantCode: node.ChunkErrorUnavailable, wantErr: []error{pusher.ErrCouldNotSync}},
		{name: "timeout", err: context.DeadlineExceeded, wantCode: node.ChunkErrorInternal, wantErr: []error{context.DeadlineExceeded}},
		// The pusher skips a chunk whose batch is gone and reports no error.
		{name: "batch gone before the push", batchGone: true, wantCode: node.ChunkErrorInvalid, wantErr: []error{node.ErrChunkNotPushed, storage.ErrNotFound}},
		{name: "neither pushed nor stored, batch still there", wantCode: node.ChunkErrorInternal, wantErr: []error{node.ErrChunkNotPushed}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			batches := maps.Clone(batches)
			svc := node.NewTestRPCService(node.RPCTestDeps{
				Batches: batches,
				Push: func(context.Context, swarm.Chunk) (storer.DirectUploadResult, error) {
					if tc.batchGone {
						delete(batches, string(batch.ID))
					}
					return tc.result, tc.err
				},
				NetworkID: rpcTestNetworkID,
			})
			_, err := svc.UploadChunk(t.Context(), ch.Address(), ch.Data(), stamp)
			assertChunkError(t, err, ch.Address(), tc.wantCode)
			for _, want := range tc.wantErr {
				if !errors.Is(err, want) {
					t.Fatalf("got %v, want it to wrap %v", err, want)
				}
			}
		})
	}
}

func assertChunkError(t *testing.T, err error, addr swarm.Address, code node.ChunkErrorCode) {
	t.Helper()

	var chErr *node.ChunkError
	if !errors.As(err, &chErr) {
		t.Fatalf("got %v, want a *node.ChunkError", err)
	}
	if chErr.Code != code {
		t.Fatalf("got code %s (%v), want %s", chErr.Code, err, code)
	}
	if !chErr.Address.Equal(addr) {
		t.Fatalf("got address %s, want %s", chErr.Address, addr)
	}
}

// batchMap is a batch store that knows the batches in it.
type batchMap map[string]*postage.Batch

func (m batchMap) Get(id []byte) (*postage.Batch, error) {
	b, ok := m[string(id)]
	if !ok {
		return nil, storage.ErrNotFound
	}
	return b, nil
}

func newTestSigner(t *testing.T) crypto.Signer {
	t.Helper()

	key, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}
	return crypto.NewDefaultSigner(key)
}

func ethAddress(t *testing.T, s crypto.Signer) []byte {
	t.Helper()

	addr, err := s.EthereumAddress()
	if err != nil {
		t.Fatal(err)
	}
	return addr.Bytes()
}

func overlayOf(t *testing.T, s crypto.Signer, nonce []byte) swarm.Address {
	t.Helper()

	pub, err := s.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	addr, err := crypto.NewOverlayAddress(*pub, rpcTestNetworkID, nonce)
	if err != nil {
		t.Fatal(err)
	}
	return addr
}

// presignedStamp returns a serialized stamp for addr, signed by signer, in the
// bucket the address belongs to in batch, shifted by bucketOffset.
func presignedStamp(t *testing.T, signer crypto.Signer, batch *postage.Batch, addr swarm.Address, bucketOffset uint32) []byte {
	t.Helper()

	bucket := binary.BigEndian.Uint32(addr.Bytes()[:4])>>(32-batch.BucketDepth) + bucketOffset
	index := make([]byte, postage.IndexSize)
	binary.BigEndian.PutUint32(index[:4], bucket)
	timestamp := make([]byte, 8)
	binary.BigEndian.PutUint64(timestamp, uint64(time.Now().UnixNano()))
	sig := testingpostage.MustNewValidSignature(signer, addr, batch.ID, index, timestamp)

	stamp, err := postage.NewStamp(batch.ID, index, timestamp, sig).MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	return stamp
}
