// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"maps"
	"math"
	"math/big"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/node"
	"github.com/ethersphere/bee/v2/pkg/postage"
	batchstoremock "github.com/ethersphere/bee/v2/pkg/postage/batchstore/mock"
	testingpostage "github.com/ethersphere/bee/v2/pkg/postage/testing"
	"github.com/ethersphere/bee/v2/pkg/pusher"
	"github.com/ethersphere/bee/v2/pkg/pushsync"
	pushsyncmock "github.com/ethersphere/bee/v2/pkg/pushsync/mock"
	stabilmock "github.com/ethersphere/bee/v2/pkg/stabilization/mock"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/storage/inmemchunkstore"
	testingc "github.com/ethersphere/bee/v2/pkg/storage/testing"
	"github.com/ethersphere/bee/v2/pkg/storer"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/topology"
	topologymock "github.com/ethersphere/bee/v2/pkg/topology/mock"
)

const rpcTestNetworkID = 10

func TestRPCServiceGet(t *testing.T) {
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

	got, err := svc.Get(t.Context(), ch.Address())
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if !got.Equal(ch) {
		t.Fatal("got a different chunk")
	}
	if cache := <-caches; !cache {
		t.Fatal("get read without the cache, want it cached as bee does by default")
	}

	missing := testingc.GenerateTestRandomChunk().Address()
	_, err = svc.Get(t.Context(), missing)
	<-caches
	assertChunkError(t, err, missing, node.ChunkErrorNotFound)
	if !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("missing chunk: got %v, want it to wrap %v", err, storage.ErrNotFound)
	}

	_, err = svc.Get(t.Context(), swarm.ZeroAddress)
	assertChunkError(t, err, swarm.ZeroAddress, node.ChunkErrorInvalid)
}

func TestRPCServiceGetNoPeer(t *testing.T) {
	t.Parallel()

	svc := node.NewTestRPCService(node.RPCTestDeps{
		Download: func(bool) storage.Getter {
			return storage.GetterFunc(func(context.Context, swarm.Address) (swarm.Chunk, error) {
				return nil, topology.ErrNotFound
			})
		},
	})
	addr := testingc.GenerateTestRandomChunk().Address()
	_, err := svc.Get(t.Context(), addr)
	assertChunkError(t, err, addr, node.ChunkErrorUnavailable)
}

func TestRPCServicePut(t *testing.T) {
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

			receipt, err := svc.Put(t.Context(), addr, tc.chunk.Data(), stamp)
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

func TestRPCServicePutInvalid(t *testing.T) {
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
			_, err := svc.Put(t.Context(), tc.addr, tc.data, tc.stamp)
			assertChunkError(t, err, tc.addr, node.ChunkErrorInvalid)
		})
	}
}

func TestRPCServicePutPushErrors(t *testing.T) {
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
		// No waiting for peers: the caller may retry later.
		{name: "no peers", err: topology.ErrNotFound, wantCode: node.ChunkErrorUnavailable, wantErr: []error{topology.ErrNotFound}},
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
			_, err := svc.Put(t.Context(), ch.Address(), ch.Data(), stamp)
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

// GetChainState is a chain far past every test batch's start, with nothing
// paid out yet: every batch in the map is usable.
func (batchMap) GetChainState() *postage.ChainState {
	return &postage.ChainState{Block: math.MaxUint64, TotalAmount: big.NewInt(0)}
}

// chainBatches are batches checked against a given chain state.
type chainBatches struct {
	batchMap
	cs *postage.ChainState
}

func (b chainBatches) GetChainState() *postage.ChainState { return b.cs }

func newTestSigner(tb testing.TB) crypto.Signer {
	tb.Helper()

	key, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		tb.Fatal(err)
	}
	return crypto.NewDefaultSigner(key)
}

func ethAddress(tb testing.TB, s crypto.Signer) []byte {
	tb.Helper()

	addr, err := s.EthereumAddress()
	if err != nil {
		tb.Fatal(err)
	}
	return addr.Bytes()
}

func overlayOf(tb testing.TB, s crypto.Signer, nonce []byte) swarm.Address {
	tb.Helper()

	pub, err := s.PublicKey()
	if err != nil {
		tb.Fatal(err)
	}
	addr, err := crypto.NewOverlayAddress(*pub, rpcTestNetworkID, nonce)
	if err != nil {
		tb.Fatal(err)
	}
	return addr
}

// presignedStamp returns a serialized stamp for addr, signed by signer, in the
// bucket the address belongs to in batch, shifted by bucketOffset.
func presignedStamp(tb testing.TB, signer crypto.Signer, batch *postage.Batch, addr swarm.Address, bucketOffset uint32) []byte {
	tb.Helper()

	bucket := binary.BigEndian.Uint32(addr.Bytes()[:4])>>(32-batch.BucketDepth) + bucketOffset
	index := make([]byte, postage.IndexSize)
	binary.BigEndian.PutUint32(index[:4], bucket)
	timestamp := make([]byte, 8)
	binary.BigEndian.PutUint64(timestamp, uint64(time.Now().UnixNano()))
	sig := testingpostage.MustNewValidSignature(signer, addr, batch.ID, index, timestamp)

	stamp, err := postage.NewStamp(batch.ID, index, timestamp, sig).MarshalBinary()
	if err != nil {
		tb.Fatal(err)
	}
	return stamp
}

// TestRPCServicePutReceiptOutsideRadius checks the SWIP's third test
// case through the node's own storer and pusher, with only push sync faked:
// a put whose receipts come from outside the storage radius fails with
// UNAVAILABLE once the pusher's retries are spent, and so does one that no
// node in the neighborhood takes. A put that gets one shallow receipt and
// then one from the neighborhood succeeds.
func TestRPCServicePutReceiptOutsideRadius(t *testing.T) {
	t.Parallel()

	const retries = 3

	owner := newTestSigner(t)
	batch := testingpostage.MustNewBatch(testingpostage.WithOwner(ethAddress(t, owner)))
	batches := batchMap{string(batch.ID): batch}

	storerSigner := newTestSigner(t)
	storerNonce := make([]byte, 32)
	storerOverlay := overlayOf(t, storerSigner, storerNonce)

	shallow := func(ch swarm.Chunk) (*pushsync.Receipt, error) {
		return &pushsync.Receipt{Address: ch.Address()}, pushsync.ErrShallowReceipt
	}
	inRadius := func(ch swarm.Chunk) (*pushsync.Receipt, error) {
		sig, err := storerSigner.Sign(ch.Address().Bytes())
		if err != nil {
			return nil, err
		}
		return &pushsync.Receipt{Address: ch.Address(), Signature: sig, Nonce: storerNonce, StorageRadius: 9}, nil
	}

	tests := []struct {
		name      string
		push      func(attempt int32, ch swarm.Chunk) (*pushsync.Receipt, error)
		wantErr   error // nil: the put succeeds
		wantPushs int32
	}{
		{
			name:      "shallow receipts only",
			push:      func(_ int32, ch swarm.Chunk) (*pushsync.Receipt, error) { return shallow(ch) },
			wantErr:   pusher.ErrCouldNotSync,
			wantPushs: retries,
		},
		{
			name:      "no node in the neighborhood",
			push:      func(int32, swarm.Chunk) (*pushsync.Receipt, error) { return nil, pushsync.ErrOutOfDepthStoring },
			wantErr:   pusher.ErrCouldNotSync,
			wantPushs: 1,
		},
		{
			name: "shallow receipt, then one from the neighborhood",
			push: func(attempt int32, ch swarm.Chunk) (*pushsync.Receipt, error) {
				if attempt == 1 {
					return shallow(ch)
				}
				return inRadius(ch)
			},
			wantPushs: 2,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// In memory, with no reserve.
			db, err := storer.New(t.Context(), "", &storer.Options{
				Logger:                log.Noop,
				Address:               swarm.RandAddress(t),
				RadiusSetter:          topologymock.NewTopologyDriver(),
				Batchstore:            batchstoremock.New(),
				StartupStabilizer:     stabilmock.NewSubscriber(true),
				CacheCapacity:         100,
				ReserveWakeUpDuration: time.Minute,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })

			var pushes atomic.Int32
			pushSync := pushsyncmock.New(func(_ context.Context, ch swarm.Chunk) (*pushsync.Receipt, error) {
				return tc.push(pushes.Add(1), ch)
			})
			batchExists := batchstoremock.New(batchstoremock.WithExistsFunc(func([]byte) (bool, error) { return true, nil }))
			p := pusher.New(rpcTestNetworkID, db, pushSync, batchExists, log.Noop, stabilmock.NewSubscriber(true), retries)
			p.AddFeed(db.PusherFeed())
			t.Cleanup(func() { _ = p.Close() })

			svc := node.NewTestRPCService(node.RPCTestDeps{
				Batches:   batches,
				Push:      db.DirectUploadChunk,
				NetworkID: rpcTestNetworkID,
			})
			ch := testingc.GenerateTestRandomChunk()
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			receipt, err := svc.Put(ctx, ch.Address(), ch.Data(), presignedStamp(t, owner, batch, ch.Address(), 0))

			if got := pushes.Load(); got != tc.wantPushs {
				t.Errorf("pushed %d times, want %d", got, tc.wantPushs)
			}
			if tc.wantErr != nil {
				assertChunkError(t, err, ch.Address(), node.ChunkErrorUnavailable)
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("got %v, want it to wrap %v", err, tc.wantErr)
				}
				if receipt != nil {
					t.Fatalf("got a receipt %+v with the error", receipt)
				}
				return
			}
			if err != nil {
				t.Fatalf("Put: %v", err)
			}
			if !receipt.Storer.Equal(storerOverlay) || receipt.StorageRadius != 9 {
				t.Fatalf("receipt from %s, radius %d: want %s, 9", receipt.Storer, receipt.StorageRadius, storerOverlay)
			}
		})
	}
}

// TestRPCServicePutBatchUsable checks that Put pushes only with a
// batch bee would stamp with itself: one at least 10 blocks old, so the
// network has seen it, and not expired. Any other is INVALID and nothing is
// pushed.
func TestRPCServicePutBatchUsable(t *testing.T) {
	t.Parallel()

	const head = 1000
	cs := &postage.ChainState{Block: head, TotalAmount: big.NewInt(500)}
	owner := newTestSigner(t)
	ch := testingc.GenerateTestRandomChunk()
	errPushed := errors.New("pushed")

	tests := []struct {
		name   string
		start  uint64
		value  int64
		usable bool
	}{
		{name: "10 blocks old", start: head - 10, value: 501, usable: true},
		{name: "9 blocks old", start: head - 9, value: 501},
		{name: "created after the chain head", start: head + 1, value: 501},
		{name: "expired", start: head - 10, value: 500},
		{name: "spent past expiry", start: head - 10, value: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			batch := testingpostage.MustNewBatch(
				testingpostage.WithOwner(ethAddress(t, owner)),
				testingpostage.WithStart(tc.start),
				testingpostage.WithValue(tc.value),
			)
			svc := node.NewTestRPCService(node.RPCTestDeps{
				Batches: chainBatches{batchMap{string(batch.ID): batch}, cs},
				Push: func(context.Context, swarm.Chunk) (storer.DirectUploadResult, error) {
					if !tc.usable {
						t.Error("chunk with an unusable batch was pushed")
					}
					return storer.DirectUploadResult{}, errPushed
				},
				NetworkID: rpcTestNetworkID,
			})
			_, err := svc.Put(t.Context(), ch.Address(), ch.Data(), presignedStamp(t, owner, batch, ch.Address(), 0))
			if tc.usable {
				if !errors.Is(err, errPushed) {
					t.Fatalf("got %v, want the chunk pushed", err)
				}
				return
			}
			assertChunkError(t, err, ch.Address(), node.ChunkErrorInvalid)
			if !errors.Is(err, postage.ErrNotUsable) {
				t.Fatalf("got %v, want it to wrap %v", err, postage.ErrNotUsable)
			}
		})
	}
}

// TestChunkErrorCodes checks that the codes are the SWIP's proto numbers.
func TestChunkErrorCodes(t *testing.T) {
	t.Parallel()

	for code, want := range map[node.ChunkErrorCode]int{
		node.ChunkErrorNotFound:    1,
		node.ChunkErrorUnavailable: 2,
		node.ChunkErrorInvalid:     3,
		node.ChunkErrorBusy:        4,
		node.ChunkErrorInternal:    5,
	} {
		if int(code) != want {
			t.Errorf("%s is %d, want %d", code, int(code), want)
		}
	}
}

// chainDisabled is the batch store of a node without a chain backend.
type chainDisabled struct{ batchMap }

func (chainDisabled) Get([]byte) (*postage.Batch, error) { return nil, postage.ErrChainDisabled }

// TestRPCServicePutPostageSync checks that while the node's postage sync is
// still running, or failed, a batch the node doesn't know or thinks too new
// is UNAVAILABLE (it may be real once the sync is over), as the SWIP says,
// and nothing is pushed. Once synced it is INVALID, and so is an expired
// batch, or any batch on a node without a chain backend, synced or not.
func TestRPCServicePutPostageSync(t *testing.T) {
	t.Parallel()

	const head = 1000
	cs := &postage.ChainState{Block: head, TotalAmount: big.NewInt(500)}
	owner := newTestSigner(t)
	ch := testingc.GenerateTestRandomChunk()
	tooNew := testingpostage.MustNewBatch(testingpostage.WithOwner(ethAddress(t, owner)), testingpostage.WithStart(head-9), testingpostage.WithValue(501))
	expired := testingpostage.MustNewBatch(testingpostage.WithOwner(ethAddress(t, owner)), testingpostage.WithStart(head-10), testingpostage.WithValue(500))
	unknown := testingpostage.MustNewBatch(testingpostage.WithOwner(ethAddress(t, owner)))
	known := chainBatches{batchMap{string(tooNew.ID): tooNew, string(expired.ID): expired}, cs}

	syncing := func() (bool, error) { return false, nil }
	failed := func() (bool, error) { return true, errors.New("sync failed") }
	synced := func() (bool, error) { return true, nil }

	tests := []struct {
		name    string
		batches node.RPCTestDeps
		batch   *postage.Batch
		synced  func() (bool, error)
		want    node.ChunkErrorCode
	}{
		{name: "unknown batch, syncing", batch: unknown, synced: syncing, want: node.ChunkErrorUnavailable},
		{name: "unknown batch, sync failed", batch: unknown, synced: failed, want: node.ChunkErrorUnavailable},
		{name: "unknown batch, synced", batch: unknown, synced: synced, want: node.ChunkErrorInvalid},
		{name: "too new, syncing", batch: tooNew, synced: syncing, want: node.ChunkErrorUnavailable},
		{name: "too new, synced", batch: tooNew, synced: synced, want: node.ChunkErrorInvalid},
		{name: "expired, syncing", batch: expired, synced: syncing, want: node.ChunkErrorInvalid},
		{name: "no chain backend, syncing", batches: node.RPCTestDeps{Batches: chainDisabled{}}, batch: unknown, synced: syncing, want: node.ChunkErrorInvalid},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			deps := tc.batches
			if deps.Batches == nil {
				deps.Batches = known
			}
			deps.Synced = tc.synced
			deps.NetworkID = rpcTestNetworkID
			deps.Push = func(context.Context, swarm.Chunk) (storer.DirectUploadResult, error) {
				t.Error("chunk was pushed")
				return storer.DirectUploadResult{}, nil
			}
			_, err := node.NewTestRPCService(deps).Put(t.Context(), ch.Address(), ch.Data(), presignedStamp(t, owner, tc.batch, ch.Address(), 0))
			assertChunkError(t, err, ch.Address(), tc.want)
			if notSynced := errors.Is(err, node.ErrPostageNotSynced); notSynced != (tc.want == node.ChunkErrorUnavailable) {
				t.Fatalf("got %v; want ErrPostageNotSynced only with UNAVAILABLE", err)
			}
		})
	}
}

// TestRPCSelfCheck checks the check NewBee makes before it builds the RPC
// service: the node's signer, network ID and nonce must give its overlay,
// or receipts it signs for itself name another storer.
func TestRPCSelfCheck(t *testing.T) {
	t.Parallel()

	signer := newTestSigner(t)
	nonce := bytes.Repeat([]byte{0x01}, 32)
	overlay := overlayOf(t, signer, nonce)

	if err := node.CheckRPCSelf(signer, nonce, rpcTestNetworkID, overlay); err != nil {
		t.Fatalf("the node's own overlay: %v", err)
	}
	for name, check := range map[string]func() error{
		"another nonce": func() error {
			return node.CheckRPCSelf(signer, bytes.Repeat([]byte{0x02}, 32), rpcTestNetworkID, overlay)
		},
		"no nonce":        func() error { return node.CheckRPCSelf(signer, nil, rpcTestNetworkID, overlay) },
		"another network": func() error { return node.CheckRPCSelf(signer, nonce, rpcTestNetworkID+1, overlay) },
		"another signer":  func() error { return node.CheckRPCSelf(newTestSigner(t), nonce, rpcTestNetworkID, overlay) },
	} {
		if check() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestSharePostageWrites checks that bee's API and the postage contract
// given to embedding programs take the same batch-write lock: while one
// holds it, the other can't take it.
func TestSharePostageWrites(t *testing.T) {
	t.Parallel()

	st := &node.Stamping{Contract: &node.PostageContract{}}
	api := node.SharePostageWrites(st)
	if api == nil || st.Contract.Writes != api {
		t.Fatalf("API lock %p, contract lock %p; want one lock", api, st.Contract.Writes)
	}
	if !api.TryAcquire(1) {
		t.Fatal("lock held from the start")
	}
	if st.Contract.Writes.TryAcquire(1) {
		t.Fatal("contract took the lock while the API held it")
	}

	if node.SharePostageWrites(&node.Stamping{}) == nil {
		t.Fatal("no API lock without a contract")
	}
}
