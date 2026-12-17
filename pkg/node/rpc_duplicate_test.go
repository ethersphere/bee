// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/node"
	"github.com/ethersphere/bee/v2/pkg/postage"
	batchstoremock "github.com/ethersphere/bee/v2/pkg/postage/batchstore/mock"
	testingpostage "github.com/ethersphere/bee/v2/pkg/postage/testing"
	"github.com/ethersphere/bee/v2/pkg/pusher"
	"github.com/ethersphere/bee/v2/pkg/pushsync"
	pushsyncmock "github.com/ethersphere/bee/v2/pkg/pushsync/mock"
	"github.com/ethersphere/bee/v2/pkg/spinlock"
	stabilmock "github.com/ethersphere/bee/v2/pkg/stabilization/mock"
	testingc "github.com/ethersphere/bee/v2/pkg/storage/testing"
	"github.com/ethersphere/bee/v2/pkg/storer"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	topologymock "github.com/ethersphere/bee/v2/pkg/topology/mock"
)

// TestRPCServicePutSameChunk puts the same chunk with the same batch while a
// push of it is running, as an upload with repeated content does: every Put
// must get the storer's receipt. The chunk goes through bee's real storer and
// pusher, which push a chunk and batch only once at a time; pushsync is slow,
// so the pushes overlap.
func TestRPCServicePutSameChunk(t *testing.T) {
	t.Parallel()

	owner := newTestSigner(t)
	batch := testingpostage.MustNewBatch(testingpostage.WithOwner(ethAddress(t, owner)))
	other := testingpostage.MustNewBatch(testingpostage.WithOwner(ethAddress(t, owner)))
	batches := batchMap{string(batch.ID): batch, string(other.ID): other}
	storerSigner := newTestSigner(t)
	storerNonce := make([]byte, 32)
	storerOverlay := overlayOf(t, storerSigner, storerNonce)

	// newNode returns the node's storer, its RPC service, and a count of the
	// chunks pushsync has sent.
	newNode := func(t *testing.T) (*storer.DB, node.RPCService, *atomic.Int32) {
		t.Helper()

		db, err := storer.New(t.Context(), "", &storer.Options{
			Logger:                log.Noop,
			Address:               swarm.RandAddress(t),
			RadiusSetter:          topologymock.NewTopologyDriver(),
			Batchstore:            batchstoremock.New(),
			StartupStabilizer:     stabilmock.NewSubscriber(true),
			CacheCapacity:         100,
			ReserveWakeUpDuration: time.Hour,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })

		var pushes atomic.Int32
		ps := pushsyncmock.New(func(_ context.Context, ch swarm.Chunk) (*pushsync.Receipt, error) {
			pushes.Add(1)
			time.Sleep(300 * time.Millisecond)
			sig, err := storerSigner.Sign(ch.Address().Bytes())
			if err != nil {
				return nil, err
			}
			return &pushsync.Receipt{Address: ch.Address(), Signature: sig, Nonce: storerNonce, StorageRadius: 1}, nil
		})
		exists := batchstoremock.New(batchstoremock.WithAcceptAllExistsFunc())
		p := pusher.New(rpcTestNetworkID, db, ps, exists, log.Noop, stabilmock.NewSubscriber(true), pusher.DefaultRetryCount)
		p.AddFeed(db.PusherFeed())
		t.Cleanup(func() { _ = p.Close() })

		svc := node.NewTestRPCService(node.RPCTestDeps{
			Batches:   batches,
			Push:      db.DirectUploadChunk,
			NetworkID: rpcTestNetworkID,
		})
		return db, svc, &pushes
	}

	put := func(svc node.RPCService, ch swarm.Chunk, stamp []byte, errs chan<- error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		receipt, err := svc.Put(ctx, ch.Address(), ch.Data(), stamp)
		if err == nil && !receipt.Storer.Equal(storerOverlay) {
			t.Errorf("receipt from %s, want the storer %s", receipt.Storer, storerOverlay)
		}
		errs <- err
	}

	t.Run("concurrent puts share one push", func(t *testing.T) {
		t.Parallel()

		_, svc, pushes := newNode(t)
		ch := testingc.GenerateTestRandomChunk()

		// Each copy is stamped on its own, as the envelope's stamper does:
		// the same index, a new timestamp.
		const n = 8
		errs := make(chan error, n)
		for range n {
			go put(svc, ch, presignedStamp(t, owner, batch, ch.Address(), 0), errs)
		}
		for range n {
			if err := <-errs; err != nil {
				t.Errorf("Put: %v", err)
			}
		}
		if got := pushes.Load(); got != 1 {
			t.Fatalf("pushsync calls: got %d, want 1", got)
		}
	})

	t.Run("concurrent puts with another batch push on their own", func(t *testing.T) {
		t.Parallel()

		_, svc, pushes := newNode(t)
		ch := testingc.GenerateTestRandomChunk()
		errs := make(chan error, 2)
		go put(svc, ch, presignedStamp(t, owner, batch, ch.Address(), 0), errs)
		go put(svc, ch, presignedStamp(t, owner, other, ch.Address(), 0), errs)
		for range 2 {
			if err := <-errs; err != nil {
				t.Errorf("Put: %v", err)
			}
		}
		if got := pushes.Load(); got != 2 {
			t.Fatalf("pushsync calls: got %d, want 2, one for each stamp", got)
		}
	})

	t.Run("put while another push of the chunk runs", func(t *testing.T) {
		t.Parallel()

		db, svc, pushes := newNode(t)
		ch := testingc.GenerateTestRandomChunk()
		stamp := presignedStamp(t, owner, batch, ch.Address(), 0)
		stamped := ch.WithStamp(mustStamp(t, stamp))

		// Another push of the same chunk and batch, outside the RPC
		// service, as the pusher's deferred uploads make.
		other := make(chan error, 1)
		go func() {
			_, err := db.DirectUploadChunk(context.Background(), stamped)
			other <- err
		}()
		if err := spinlock.Wait(5*time.Second, func() bool { return pushes.Load() == 1 }); err != nil {
			t.Fatal("the other push did not start")
		}

		errs := make(chan error, 1)
		put(svc, ch, stamp, errs)
		if err := <-errs; err != nil {
			t.Fatalf("Put: %v", err)
		}
		if err := <-other; err != nil {
			t.Fatalf("other push: %v", err)
		}
		// Put pushed the chunk itself once the other push was over.
		if got := pushes.Load(); got != 2 {
			t.Fatalf("pushsync calls: got %d, want 2", got)
		}
	})
}

// mustStamp unmarshals a serialized stamp.
func mustStamp(t *testing.T, b []byte) *postage.Stamp {
	t.Helper()
	s := new(postage.Stamp)
	if err := s.UnmarshalBinary(b); err != nil {
		t.Fatal(err)
	}
	return s
}
