// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node_test

import (
	"bytes"
	"context"
	"testing"
	"time"

	accountingmock "github.com/ethersphere/bee/v2/pkg/accounting/mock"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/node"
	"github.com/ethersphere/bee/v2/pkg/p2p/streamtest"
	"github.com/ethersphere/bee/v2/pkg/postage"
	batchstoremock "github.com/ethersphere/bee/v2/pkg/postage/batchstore/mock"
	testingpostage "github.com/ethersphere/bee/v2/pkg/postage/testing"
	pricermock "github.com/ethersphere/bee/v2/pkg/pricer/mock"
	"github.com/ethersphere/bee/v2/pkg/pusher"
	"github.com/ethersphere/bee/v2/pkg/pushsync"
	"github.com/ethersphere/bee/v2/pkg/retrieval"
	"github.com/ethersphere/bee/v2/pkg/soc"
	stabilmock "github.com/ethersphere/bee/v2/pkg/stabilization/mock"
	testingc "github.com/ethersphere/bee/v2/pkg/storage/testing"
	"github.com/ethersphere/bee/v2/pkg/storer"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/topology"
	topologymock "github.com/ethersphere/bee/v2/pkg/topology/mock"
)

// e2eNode is a full node built from bee's own storer, pusher, pushsync and
// retrieval, as NewBee wires them, with a reserve and storage radius 0.
// Topology, accounting and pricing are bee's mocks.
type e2eNode struct {
	signer crypto.Signer
	nonce  []byte
	addr   swarm.Address
	db     *storer.DB
	push   *pushsync.PushSync
	ret    *retrieval.Service
}

// newE2ENode builds a node whose peers are reached through streamer. The
// topology decides where its pushes and retrievals go.
func newE2ENode(t *testing.T, batchStore *batchstoremock.BatchStore, topo topology.Driver, streamer *streamtest.Recorder) *e2eNode {
	t.Helper()

	n := &e2eNode{signer: newTestSigner(t), nonce: bytes.Repeat([]byte{0x01}, 32)}
	n.addr = overlayOf(t, n.signer, n.nonce)

	db, err := storer.New(t.Context(), "", &storer.Options{
		Logger:                log.Noop,
		Address:               n.addr,
		RadiusSetter:          topo,
		Batchstore:            batchStore,
		StartupStabilizer:     stabilmock.NewSubscriber(true),
		CacheCapacity:         100,
		ReserveCapacity:       1 << 10,
		ReserveWakeUpDuration: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	n.db = db

	radius := func() (uint8, error) { return db.StorageRadius(), nil }
	n.push = pushsync.New(n.addr, rpcTestNetworkID, n.nonce, streamtest.NewRecorderDisconnecter(streamer), db, radius, topo,
		true, func(swarm.Chunk) {}, func(*soc.SOC) {}, postage.ValidStamp(batchStore), log.Noop,
		accountingmock.NewAccounting(), pricermock.NewMockService(10, 10), n.signer, nil, stabilmock.NewSubscriber(true))
	t.Cleanup(func() { _ = n.push.Close() })

	n.ret = retrieval.New(n.addr, radius, db, streamer, topo, log.Noop, accountingmock.NewAccounting(), pricermock.NewMockService(10, 10), nil, false)
	t.Cleanup(func() { _ = n.ret.Close() })
	db.SetRetrievalService(n.ret)

	p := pusher.New(rpcTestNetworkID, db, n.push, batchStore, log.Noop, stabilmock.NewSubscriber(true), pusher.DefaultRetryCount)
	p.AddFeed(db.PusherFeed())
	t.Cleanup(func() { _ = p.Close() })
	return n
}

// rpc returns the node's RPC service over its storer, as NewBee builds it,
// checking stamps against batches.
func (n *e2eNode) rpc(batches batchMap) node.RPCService {
	return node.NewTestRPCService(node.RPCTestDeps{
		Download:  n.db.Download,
		Push:      n.db.DirectUploadChunk,
		Batches:   batches,
		Signer:    n.signer,
		Nonce:     n.nonce,
		NetworkID: rpcTestNetworkID,
		Radius:    n.db.StorageRadius(),
	})
}

// TestRPCServiceEndToEnd is the SWIP's first test case: a validly stamped
// CAC and SOC are put with a receipt, also when the node itself is the
// storer, and Get returns them unchanged. The chunk goes through bee's real
// upload path: the RPC service, the storer's direct upload, the pusher,
// pushsync to the storer and its reserve, and comes back through the
// netstore and retrieval.
func TestRPCServiceEndToEnd(t *testing.T) {
	t.Parallel()

	owner := newTestSigner(t)
	batch := testingpostage.MustNewBatch(testingpostage.WithOwner(ethAddress(t, owner)))
	batches := batchMap{string(batch.ID): batch}

	cac := testingc.GenerateTestRandomChunk()
	socChunk := testingc.GenerateTestRandomSoChunk(t, testingc.GenerateTestRandomChunk())

	for _, tc := range []struct {
		name  string
		chunk swarm.Chunk
		self  bool // the uploading node has no peers and stores the chunk itself
	}{
		{name: "cac, stored by a peer", chunk: cac},
		{name: "soc, stored by a peer", chunk: socChunk},
		{name: "cac, stored by the node itself", chunk: cac, self: true},
		{name: "soc, stored by the node itself", chunk: socChunk, self: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			batchStore := batchstoremock.New(batchstoremock.WithBatch(batch), batchstoremock.WithAcceptAllExistsFunc())

			// The storer: every chunk is in its neighborhood (radius 0), and it
			// has no closer peer.
			storerNode := newE2ENode(t, batchStore,
				topologymock.NewTopologyDriver(topologymock.WithClosestPeerErr(topology.ErrWantSelf)),
				streamtest.New())

			// The uploader: sends to the storer, or, without peers, keeps the
			// chunk itself.
			var uploaderTopo topology.Driver = topologymock.NewTopologyDriver(topologymock.WithClosestPeer(storerNode.addr))
			if tc.self {
				uploaderTopo = topologymock.NewTopologyDriver(topologymock.WithClosestPeerErr(topology.ErrNotFound))
			}
			uploader := newE2ENode(t, batchStore, uploaderTopo,
				streamtest.New(streamtest.WithProtocols(storerNode.push.Protocol(), storerNode.ret.Protocol())))
			svc := uploader.rpc(batches)

			ch := tc.chunk
			stamp := presignedStamp(t, owner, batch, ch.Address(), 0)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()

			receipt, err := svc.Put(ctx, ch.Address(), ch.Data(), stamp)
			if err != nil {
				t.Fatalf("Put: %v", err)
			}

			wantStorer := storerNode
			if tc.self {
				wantStorer = uploader
			}
			if !receipt.Address.Equal(ch.Address()) || !receipt.Storer.Equal(wantStorer.addr) {
				t.Fatalf("receipt for %s from %s, want %s from %s", receipt.Address, receipt.Storer, ch.Address(), wantStorer.addr)
			}
			if !bytes.Equal(receipt.Nonce, wantStorer.nonce) {
				t.Fatalf("receipt nonce %x, want the storer's %x", receipt.Nonce, wantStorer.nonce)
			}
			pub, err := crypto.Recover(receipt.Signature, ch.Address().Bytes())
			if err != nil {
				t.Fatalf("receipt signature: %v", err)
			}
			if signer, err := crypto.NewOverlayAddress(*pub, rpcTestNetworkID, receipt.Nonce); err != nil || !signer.Equal(wantStorer.addr) {
				t.Fatalf("receipt signed by %s (%v), want the storer %s", signer, err, wantStorer.addr)
			}

			// The storer's reserve holds the chunk with the caller's stamp.
			got, err := wantStorer.db.ReserveGet(ctx, ch.Address(), batch.ID, mustStampHash(t, stamp))
			if err != nil {
				t.Fatalf("storer's reserve: %v", err)
			}
			if !bytes.Equal(got.Data(), ch.Data()) {
				t.Fatal("storer's reserve holds other data")
			}
			if !tc.self {
				if has, _ := uploader.db.ChunkStore().Has(ctx, ch.Address()); has {
					t.Fatal("the uploader kept a chunk a peer stored")
				}
			}

			// Get returns it unchanged: from the peer through retrieval, or
			// from the node's own reserve.
			got, err = svc.Get(ctx, ch.Address())
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			if !got.Address().Equal(ch.Address()) || !bytes.Equal(got.Data(), ch.Data()) {
				t.Fatal("Get returned other data")
			}
			// A chunk Get fetched from a peer is kept in the local cache, as
			// bee does by default; the cache write is asynchronous.
			if !tc.self {
				deadline := time.Now().Add(5 * time.Second)
				for {
					has, err := uploader.db.ChunkStore().Has(ctx, ch.Address())
					if err != nil {
						t.Fatal(err)
					}
					if has {
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("the uploader did not cache the chunk Get fetched from a peer")
					}
					time.Sleep(10 * time.Millisecond)
				}
			}
		})
	}
}

// mustStampHash returns the hash the reserve indexes a stamp by.
func mustStampHash(t *testing.T, stamp []byte) []byte {
	t.Helper()
	s := new(postage.Stamp)
	if err := s.UnmarshalBinary(stamp); err != nil {
		t.Fatal(err)
	}
	h, err := s.Hash()
	if err != nil {
		t.Fatal(err)
	}
	return h
}
