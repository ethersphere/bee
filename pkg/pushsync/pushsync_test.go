// Copyright 2020 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pushsync_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/accounting"
	accountingmock "github.com/ethersphere/bee/v2/pkg/accounting/mock"
	"github.com/ethersphere/bee/v2/pkg/cac"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	cryptomock "github.com/ethersphere/bee/v2/pkg/crypto/mock"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/p2p"
	"github.com/ethersphere/bee/v2/pkg/p2p/protobuf"
	"github.com/ethersphere/bee/v2/pkg/p2p/streamtest"
	postagetesting "github.com/ethersphere/bee/v2/pkg/postage/testing"
	pricermock "github.com/ethersphere/bee/v2/pkg/pricer/mock"
	"github.com/ethersphere/bee/v2/pkg/pushsync"
	"github.com/ethersphere/bee/v2/pkg/pushsync/pb"
	"github.com/ethersphere/bee/v2/pkg/soc"
	soctesting "github.com/ethersphere/bee/v2/pkg/soc/testing"
	"github.com/ethersphere/bee/v2/pkg/spinlock"
	stabilmock "github.com/ethersphere/bee/v2/pkg/stabilization/mock"
	"github.com/ethersphere/bee/v2/pkg/storage"
	testingc "github.com/ethersphere/bee/v2/pkg/storage/testing"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/topology"
	"github.com/ethersphere/bee/v2/pkg/topology/mock"
)

const (
	fixedPrice                  = uint64(10)
	pushNextClosestSpinlockWait = 5 * time.Second
	maxDoubling                 = 1 // highest reserve capacity doubling of a node
)

var blockHash = common.HexToHash("0x1")

type pricerParameters struct {
	price     uint64
	peerPrice uint64
}

var (
	defaultPrices = pricerParameters{price: fixedPrice, peerPrice: fixedPrice}
	defaultSigner = func(ch swarm.Chunk) crypto.Signer {
		return cryptomock.New(cryptomock.WithSignFunc(func([]byte) ([]byte, error) {
			key, _ := crypto.GenerateSecp256k1Key()
			signer := crypto.NewDefaultSigner(key)
			signature, _ := signer.Sign(ch.Address().Bytes())

			return signature, nil
		}))
	}
)

// TestPushClosest inserts a chunk as uploaded chunk in db. This triggers sending a chunk to the closest node
// and expects a receipt. The message are intercepted in the outgoing stream to check for correctness.
func TestPushClosest(t *testing.T) {
	t.Parallel()
	// chunk data to upload
	chunk := testingc.FixtureChunk("7000")

	// create a pivot node and a mocked closest node
	pivotNode := swarm.MustParseHexAddress("0000000000000000000000000000000000000000000000000000000000000000")   // base is 0000
	closestPeer := swarm.MustParseHexAddress("6000000000000000000000000000000000000000000000000000000000000000") // binary 0110 -> po 1

	// peer is the node responding to the chunk receipt message
	// mock should return ErrWantSelf since there's no one to forward to
	psPeer, _, peerAccounting := createPushSyncNode(t, closestPeer, defaultPrices, nil, nil, defaultSigner(chunk), mock.WithClosestPeerErr(topology.ErrWantSelf))

	recorder := streamtest.New(streamtest.WithProtocols(psPeer.Protocol()), streamtest.WithBaseAddr(pivotNode))

	// pivot node needs the streamer since the chunk is intercepted by
	// the chunk worker, then gets sent by opening a new stream
	psPivot, pivotStorer, pivotAccounting := createPushSyncNode(t, pivotNode, defaultPrices, recorder, nil, defaultSigner(chunk), mock.WithClosestPeer(closestPeer))

	// Trigger the sending of chunk to the closest node
	receipt, err := psPivot.PushChunkToClosest(context.Background(), chunk)
	if err != nil {
		t.Fatal(err)
	}

	if !chunk.Address().Equal(receipt.Address) {
		t.Fatal("invalid receipt")
	}

	// this intercepts the outgoing delivery message
	waitOnRecordAndTest(t, closestPeer, recorder, chunk.Address(), chunk.Data())

	// this intercepts the incoming receipt message
	waitOnRecordAndTest(t, closestPeer, recorder, chunk.Address(), nil)

	found, _ := pivotStorer.hasReported(t, chunk.Address())
	if found {
		t.Fatalf("chunk %s reported", chunk.Address())
	}

	balance, err := pivotAccounting.Balance(closestPeer)
	if err != nil {
		t.Fatal(err)
	}

	if balance.Int64() != -int64(fixedPrice) {
		t.Fatalf("unexpected balance on pivot. want %d got %d", -int64(fixedPrice), balance)
	}

	balance, err = peerAccounting.Balance(pivotNode)
	if err != nil {
		t.Fatal(err)
	}
	if balance.Int64() != int64(fixedPrice) {
		t.Fatalf("unexpected balance on peer. want %d got %d", int64(fixedPrice), balance)
	}
}

// TestSocListener listens all payload of a SOC. This triggers sending a chunk to the closest node
// and expects a receipt. The message is intercepted in the outgoing stream to check for correctness.
func TestSocListener(t *testing.T) {
	t.Parallel()
	defaultSigner := cryptomock.New(cryptomock.WithSignFunc(func(addr []byte) ([]byte, error) {
		key, _ := crypto.GenerateSecp256k1Key()
		signer := crypto.NewDefaultSigner(key)
		signature, _ := signer.Sign(addr)

		return signature, nil
	}))

	// chunk data to upload
	privKey, err := crypto.DecodeSecp256k1PrivateKey(swarm.MustParseHexAddress("b0baf37700000000000000000000000000000000000000000000000000000000").Bytes())
	if err != nil {
		t.Fatal(err)
	}
	signer := crypto.NewDefaultSigner(privKey)
	chunk1 := testingc.FixtureChunk("7000")
	chunk2 := testingc.FixtureChunk("0033")
	id := make([]byte, swarm.HashSize)
	s1 := soc.New(id, chunk1)
	s2 := soc.New(id, chunk2)
	sch1, err := s1.Sign(signer)
	if err != nil {
		t.Fatal(err)
	}
	sch1 = sch1.WithStamp(chunk1.Stamp())
	sch2, err := s2.Sign(signer)
	if err != nil {
		t.Fatal(err)
	}
	sch2 = sch2.WithStamp(chunk2.Stamp())
	expectedPayload := chunk1.Data()
	gsocListener := func(soc *soc.SOC) {
		if !bytes.Equal(soc.WrappedChunk().Data(), expectedPayload) {
			t.Fatalf("unexpected SOC payload on GSOC listener. got %s, want %s", soc.WrappedChunk().Data(), expectedPayload)
		}
	}

	// create a pivot node and a mocked closest node
	pivotNode := swarm.MustParseHexAddress("0000000000000000000000000000000000000000000000000000000000000000")   // base is 0000
	closestPeer := swarm.MustParseHexAddress("8000000000000000000000000000000000000000000000000000000000000000") // binary 1000 -> po 1

	// peer is the node responding to the chunk receipt message
	// mock should return ErrWantSelf since there's no one to forward to
	psPeer, _, _ := createGsocPushSyncNode(t, closestPeer, defaultPrices, nil, nil, defaultSigner, mock.WithClosestPeerErr(topology.ErrWantSelf))

	recorder := streamtest.New(streamtest.WithProtocols(psPeer.Protocol()), streamtest.WithBaseAddr(pivotNode))

	// pivot node needs the streamer since the chunk is intercepted by
	// the chunk worker, then gets sent by opening a new stream
	psPivot, _, _ := createGsocPushSyncNode(t, pivotNode, defaultPrices, recorder, gsocListener, defaultSigner, mock.WithClosestPeer(closestPeer))

	// Trigger the sending of chunk to the closest node
	receipt, err := psPivot.PushChunkToClosest(context.Background(), sch1)
	if err != nil {
		t.Fatal(err)
	}

	if !sch1.Address().Equal(receipt.Address) {
		t.Fatal("invalid receipt")
	}

	// this intercepts the outgoing delivery message
	waitOnRecordAndTest(t, closestPeer, recorder, sch1.Address(), sch1.Data())

	// this intercepts the incoming receipt message
	waitOnRecordAndTest(t, closestPeer, recorder, sch1.Address(), nil)

	recorder.Reset()
	expectedPayload = chunk2.Data()

	// Trigger the sending of chunk to the closest node
	receipt, err = psPivot.PushChunkToClosest(context.Background(), sch2)
	if err != nil {
		t.Fatal(err)
	}

	if !sch2.Address().Equal(receipt.Address) {
		t.Fatal("invalid receipt")
	}

	// this intercepts the outgoing delivery message
	waitOnRecordAndTest(t, closestPeer, recorder, sch2.Address(), sch2.Data())

	// this intercepts the incoming receipt message
	waitOnRecordAndTest(t, closestPeer, recorder, sch2.Address(), nil)
}

// TestShallowReceipt verifies that when a storer node stores a chunk legitimately
// within its own AOR but the origin node has a stricter radius, the origin
// correctly identifies and returns ErrShallowReceipt together with the receipt.
func TestShallowReceipt(t *testing.T) {
	t.Parallel()

	key, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}

	signer := crypto.NewDefaultSigner(key)

	pubKey, err := signer.PublicKey()
	if err != nil {
		t.Fatal(err)
	}

	closestPeer, err := crypto.NewOverlayAddress(*pubKey, 1, blockHash.Bytes())
	if err != nil {
		t.Fatal(err)
	}

	// Storer stores within its own AOR (proximity > storerRadius → qualifies).
	// The origin has a much higher radius, so it always considers the receipt shallow.
	storerRadius := 1
	chunkProximity := 0
	pivotRadius := 31

	pivotNode := swarm.MustParseHexAddress("0000000000000000000000000000000000000000000000000000000000000000")

	chunk := testingc.GenerateValidRandomChunkAt(t, closestPeer, chunkProximity)

	// storer: proximity > storerRadius → within AOR → stores and sends receipt
	psPeer, _ := createPushSyncNodeWithRadius(t, closestPeer, defaultPrices, nil, nil, signer, uint8(storerRadius), mock.WithClosestPeerErr(topology.ErrWantSelf))

	recorder := streamtest.New(streamtest.WithProtocols(psPeer.Protocol()), streamtest.WithBaseAddr(pivotNode))

	// pivot: stricter radius → origin considers the receipt shallow
	psPivot, _ := createPushSyncNodeWithRadius(t, pivotNode, defaultPrices, recorder, nil, nil, uint8(pivotRadius), mock.WithClosestPeer(closestPeer))

	receipt, err := psPivot.PushChunkToClosest(context.Background(), chunk)
	if !errors.Is(err, pushsync.ErrShallowReceipt) {
		t.Fatalf("got %v, want %v", err, pushsync.ErrShallowReceipt)
	}

	if !chunk.Address().Equal(receipt.Address) {
		t.Fatal("invalid receipt")
	}

	// this intercepts the outgoing delivery message
	waitOnRecordAndTest(t, closestPeer, recorder, chunk.Address(), chunk.Data())

	// this intercepts the incoming receipt message
	waitOnRecordAndTest(t, closestPeer, recorder, chunk.Address(), nil)
}

// TestToleratedReceipt verifies the result for each kind of receipt: valid for
// the receipt check, shallow and tolerated as a last resort, or shallow.
func TestToleratedReceipt(t *testing.T) {
	t.Parallel()

	key, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}
	signer := crypto.NewDefaultSigner(key)

	pubKey, err := signer.PublicKey()
	if err != nil {
		t.Fatal(err)
	}

	storer, err := crypto.NewOverlayAddress(*pubKey, 1, blockHash.Bytes())
	if err != nil {
		t.Fatal(err)
	}

	origin := swarm.RandAddress(t)

	type result int
	const (
		valid     result = iota + 1 // passes the receipt check
		tolerated                   // shallow, accepted as a last resort
		shallow                     // shallow, not accepted
	)

	for _, tc := range []struct {
		name         string
		originRadius uint8
		doubling     uint8  // reserve capacity doubling of the origin
		po           uint8  // proximity of the storer to the chunk
		storerRadius uint32 // storage radius in the receipt
		want         result
	}{
		// origin without doubling at radius 3
		{name: "storer on the radius", originRadius: 3, doubling: 0, po: 3, storerRadius: 3, want: valid},
		{name: "storer with doubling one below the radius", originRadius: 3, doubling: 0, po: 2, storerRadius: 2, want: tolerated},
		{name: "storer two below the radius", originRadius: 3, doubling: 0, po: 1, storerRadius: 1, want: shallow},
		{name: "storer outside of its own radius", originRadius: 3, doubling: 0, po: 2, storerRadius: 3, want: shallow},
		{name: "storer reports radius zero, one below the radius", originRadius: 3, doubling: 0, po: 2, storerRadius: 0, want: tolerated},
		{name: "storer reports radius zero, two below the radius", originRadius: 3, doubling: 0, po: 1, storerRadius: 0, want: shallow},

		// origin with doubling at radius 2, the same committed depth
		{name: "origin with doubling, storer on the radius", originRadius: 2, doubling: 1, po: 2, storerRadius: 2, want: valid},
		{name: "origin with doubling, storer one below the radius", originRadius: 2, doubling: 1, po: 1, storerRadius: 1, want: shallow},

		// origin with doubling at radius 3: known limitation, its radius did not go down yet
		{name: "origin with doubling at radius 3, storer on the radius", originRadius: 3, doubling: 1, po: 3, storerRadius: 3, want: valid},
		{name: "origin with doubling at radius 3, storer one below the radius", originRadius: 3, doubling: 1, po: 2, storerRadius: 2, want: shallow},

		// radius zero and one
		{name: "radius zero", originRadius: 0, doubling: 0, po: 0, storerRadius: 0, want: valid},
		{name: "radius zero, storer outside of its own radius", originRadius: 0, doubling: 0, po: 0, storerRadius: 1, want: shallow},
		{name: "radius one, storer with doubling at radius zero", originRadius: 1, doubling: 0, po: 0, storerRadius: 0, want: tolerated},

		// limits: the proximity is at most swarm.MaxPO, the radius in the receipt is a uint32 from the peer
		{name: "highest proximity", originRadius: swarm.MaxPO, doubling: 0, po: swarm.MaxPO, storerRadius: uint32(swarm.MaxPO), want: valid},
		{name: "storer radius one above the highest proximity", originRadius: 0, doubling: 0, po: swarm.MaxPO, storerRadius: uint32(swarm.MaxPO) + 1, want: shallow},
		{name: "storer radius 256, zero as uint8", originRadius: 0, doubling: 0, po: 0, storerRadius: 256, want: shallow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			addr := swarm.RandAddressAt(t, storer, int(tc.po))
			signature, err := signer.Sign(addr.Bytes())
			if err != nil {
				t.Fatal(err)
			}
			receipt := &pb.Receipt{
				Address:       addr.Bytes(),
				Signature:     signature,
				Nonce:         blockHash.Bytes(),
				StorageRadius: tc.storerRadius,
			}

			ps, _ := createPushSyncNodeWithDoubling(t, origin, defaultPrices, nil, nil, nil, tc.originRadius, tc.doubling, maxDoubling)

			var wantErr error
			if tc.want != valid {
				wantErr = pushsync.ErrShallowReceipt
			}
			if err := ps.CheckReceipt(receipt); !errors.Is(err, wantErr) {
				t.Fatalf("receipt check: got %v, want %v", err, wantErr)
			}

			// a valid receipt is inside the tolerated range as well
			wantTolerated := tc.want != shallow
			if got := ps.Tolerated(receipt, tc.po, tc.originRadius); got != wantTolerated {
				t.Fatalf("tolerated: got %v, want %v", got, wantTolerated)
			}
		})
	}
}

// TestToleratedReceiptCommittedDepth verifies that origins at the same
// committed depth, with and without doubling, tolerate the same proximities.
func TestToleratedReceiptCommittedDepth(t *testing.T) {
	t.Parallel()

	const (
		committedDepth  = 3
		lowestProximity = committedDepth - maxDoubling
	)

	for _, tc := range []struct {
		name     string
		doubling uint8
	}{
		{name: "origin without doubling", doubling: 0},
		{name: "origin with doubling", doubling: maxDoubling},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			radius := committedDepth - tc.doubling

			ps, _ := createPushSyncNodeWithDoubling(t, swarm.RandAddress(t), defaultPrices, nil, nil, nil, radius, tc.doubling, maxDoubling)

			// the storer reports radius 0, so only the committed depth limits the proximity
			receipt := &pb.Receipt{StorageRadius: 0}

			for po := uint8(0); po <= swarm.MaxPO; po++ {
				want := po >= lowestProximity
				if got := ps.Tolerated(receipt, po, radius); got != want {
					t.Fatalf("proximity %d: got %v, want %v", po, got, want)
				}
			}
		})
	}
}

// TestDoublingStorerReceipt verifies a push to a doubling storer when no other
// peer stores the chunk: an origin without doubling accepts the receipt, an
// origin with doubling accepts it only at the radius of the storer.
func TestDoublingStorerReceipt(t *testing.T) {
	t.Parallel()

	const storerRadius = 2 // one doubling

	for _, tc := range []struct {
		name         string
		originRadius uint8
		doubling     uint8 // reserve capacity doubling of the origin
		originPO     int   // proximity of the origin to the chunk
		wantErr      error
	}{
		{name: "origin without doubling", originRadius: 3, doubling: 0},
		{name: "origin with doubling at radius 2", originRadius: 2, doubling: 1},
		// known limitation: the radius of the origin did not go down yet
		{name: "origin with doubling at radius 3", originRadius: 3, doubling: 1, wantErr: pushsync.ErrShallowReceipt},
		// an origin inside the neighborhood does not store the chunk itself
		{name: "origin without doubling inside the neighborhood", originRadius: 3, doubling: 0, originPO: 3},
		{name: "origin with doubling at radius 3 inside the neighborhood", originRadius: 3, doubling: 1, originPO: 3, wantErr: pushsync.ErrShallowReceipt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			key, err := crypto.GenerateSecp256k1Key()
			if err != nil {
				t.Fatal(err)
			}
			signer := crypto.NewDefaultSigner(key)

			pubKey, err := signer.PublicKey()
			if err != nil {
				t.Fatal(err)
			}

			storer, err := crypto.NewOverlayAddress(*pubKey, 1, blockHash.Bytes())
			if err != nil {
				t.Fatal(err)
			}

			// a chunk of the sister neighborhood of the storer
			chunk := validChunkAtPO(t, storer, storerRadius)

			origin := swarm.RandAddressAt(t, chunk.Address(), tc.originPO)

			psStorer, _ := createPushSyncNodeWithRadius(t, storer, defaultPrices, nil, nil, signer, storerRadius, mock.WithClosestPeerErr(topology.ErrWantSelf))

			recorder := streamtest.New(streamtest.WithProtocols(psStorer.Protocol()), streamtest.WithBaseAddr(origin))

			psOrigin, _ := createPushSyncNodeWithDoubling(t, origin, defaultPrices, recorder, nil, nil, tc.originRadius, tc.doubling, maxDoubling, mock.WithClosestPeer(storer))

			receipt, err := psOrigin.PushChunkToClosest(context.Background(), chunk)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("got %v, want %v", err, tc.wantErr)
			}

			if !chunk.Address().Equal(receipt.Address) {
				t.Fatal("invalid receipt")
			}
		})
	}
}

// TestToleratedReceiptLastResort verifies that a valid receipt wins over a
// tolerated one that arrived first.
func TestToleratedReceiptLastResort(t *testing.T) {
	t.Parallel()

	synctest.Test(t, testToleratedReceiptLastResort)
}

func testToleratedReceiptLastResort(t *testing.T) {
	const (
		originRadius   = 3
		doublingRadius = 2 // one doubling
	)

	key, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}
	signer := crypto.NewDefaultSigner(key)
	pubKey, err := signer.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	storer, err := crypto.NewOverlayAddress(*pubKey, 1, blockHash.Bytes())
	if err != nil {
		t.Fatal(err)
	}

	chunk := testingc.GenerateValidRandomChunkAt(t, storer, originRadius)

	// The doubling peer is the closest by address, so it is pushed to first.
	// Its receipts are signed one proximity order below the origin's radius.
	doublingBytes := chunk.Address().Clone().Bytes()
	doublingBytes[3] ^= 0x01 // po 31
	doublingPeer := swarm.NewAddress(doublingBytes)
	originBytes := chunk.Address().Clone().Bytes()
	originBytes[0] ^= 0x80 // po 0
	origin := swarm.NewAddress(originBytes)

	psDoubling, _ := createPushSyncNodeWithRadius(t, doublingPeer, defaultPrices, nil, nil, signerAtPO(t, chunk.Address(), doublingRadius), doublingRadius, mock.WithClosestPeerErr(topology.ErrWantSelf))
	psStorer, _ := createPushSyncNodeWithRadius(t, storer, defaultPrices, nil, nil, signer, originRadius, mock.WithClosestPeerErr(topology.ErrWantSelf))

	// the storer answers after the origin has handled the tolerated receipt
	recorder := streamtest.New(
		streamtest.WithPeerProtocols(map[string]p2p.ProtocolSpec{
			doublingPeer.String(): psDoubling.Protocol(),
			storer.String():       delayedProtocol(psStorer.Protocol(), time.Second),
		}),
		streamtest.WithBaseAddr(origin),
	)
	psOrigin, _ := createPushSyncNodeWithDoubling(t, origin, defaultPrices, recorder, nil, nil, originRadius, 0, maxDoubling, mock.WithPeers(doublingPeer, storer))

	receipt, err := psOrigin.PushChunkToClosest(context.Background(), chunk)
	if err != nil {
		t.Fatalf("got %v, want a valid receipt", err)
	}

	pub, err := crypto.Recover(receipt.Signature, receipt.Address.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	signedBy, err := crypto.NewOverlayAddress(*pub, 1, receipt.Nonce)
	if err != nil {
		t.Fatal(err)
	}
	if !signedBy.Equal(storer) {
		t.Fatalf("receipt signed by %s, want the storer %s inside the neighborhood", signedBy, storer)
	}

	// both peers were pushed to
	waitOnRecordAndTest(t, doublingPeer, recorder, chunk.Address(), chunk.Data())
	waitOnRecordAndTest(t, storer, recorder, chunk.Address(), chunk.Data())
}

// TestToleratedReceiptInStorerRadius verifies that the tolerated receipt ends
// the push when another shallow receipt has a higher proximity but is outside
// the radius of its storer.
func TestToleratedReceiptInStorerRadius(t *testing.T) {
	t.Parallel()

	const (
		originRadius   = 3
		doublingRadius = 2 // one doubling
		outsideRadius  = 4 // above the proximity of the receipt
	)

	chunk := testingc.GenerateTestRandomChunk()
	origin := swarm.RandAddressAt(t, chunk.Address(), 0)

	// Each peer is near the chunk by address, so it stores the chunk. The
	// proximity of a receipt is the proximity of its signer.
	doublingPeer := swarm.RandAddressAt(t, chunk.Address(), 10)
	outsidePeer := swarm.RandAddressAt(t, chunk.Address(), 11)

	// proximity 2, storage radius 2: shallow, tolerated
	psDoubling, _ := createPushSyncNodeWithRadius(t, doublingPeer, defaultPrices, nil, nil, signerAtPO(t, chunk.Address(), doublingRadius), doublingRadius, mock.WithClosestPeerErr(topology.ErrWantSelf))
	// proximity 3, storage radius 4: shallow, outside the radius of its storer
	psOutside, _ := createPushSyncNodeWithRadius(t, outsidePeer, defaultPrices, nil, nil, signerAtPO(t, chunk.Address(), originRadius), outsideRadius, mock.WithClosestPeerErr(topology.ErrWantSelf))

	recorder := streamtest.New(
		streamtest.WithPeerProtocols(map[string]p2p.ProtocolSpec{
			doublingPeer.String(): psDoubling.Protocol(),
			outsidePeer.String():  psOutside.Protocol(),
		}),
		streamtest.WithBaseAddr(origin),
	)
	psOrigin, _ := createPushSyncNodeWithDoubling(t, origin, defaultPrices, recorder, nil, nil, originRadius, 0, maxDoubling, mock.WithPeers(doublingPeer, outsidePeer))

	receipt, err := psOrigin.PushChunkToClosest(context.Background(), chunk)
	if err != nil {
		t.Fatalf("got %v, want the tolerated receipt", err)
	}
	if po := receiptPO(t, receipt); po != doublingRadius {
		t.Fatalf("got the receipt at proximity %d, want %d", po, doublingRadius)
	}
}

// TestShallowReceiptThenValid verifies that a shallow receipt from one peer
// does not end the push: the origin keeps the other multiplexed branch and
// returns the valid receipt from it.
func TestShallowReceiptThenValid(t *testing.T) {
	t.Parallel()

	synctest.Test(t, testShallowReceiptThenValid)
}

func testShallowReceiptThenValid(t *testing.T) {
	const radius = 2

	key, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}
	signer := crypto.NewDefaultSigner(key)
	pubKey, err := signer.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	storer, err := crypto.NewOverlayAddress(*pubKey, 1, blockHash.Bytes())
	if err != nil {
		t.Fatal(err)
	}

	chunk := testingc.GenerateValidRandomChunkAt(t, storer, radius)

	// the shallow peer is the closest to the chunk by address, so the origin
	// pushes to it first, but it signs receipts with a key whose overlay is
	// far from the chunk, so its receipts are shallow
	shallowBytes := chunk.Address().Clone().Bytes()
	shallowBytes[3] ^= 0x01 // po 31
	shallowPeer := swarm.NewAddress(shallowBytes)
	originBytes := chunk.Address().Clone().Bytes()
	originBytes[0] ^= 0x80 // po 0
	origin := swarm.NewAddress(originBytes)

	psShallow, _ := createPushSyncNodeWithRadius(t, shallowPeer, defaultPrices, nil, nil, shallowSigner(t, chunk.Address(), radius), radius, mock.WithClosestPeerErr(topology.ErrWantSelf))
	psStorer, _ := createPushSyncNodeWithRadius(t, storer, defaultPrices, nil, nil, signer, radius, mock.WithClosestPeerErr(topology.ErrWantSelf))

	// Each peer answers with its own handler. The storer answers after the
	// origin has handled the shallow receipt: the time of the test moves on
	// only when the origin waits.
	recorder := streamtest.New(
		streamtest.WithPeerProtocols(map[string]p2p.ProtocolSpec{
			shallowPeer.String(): psShallow.Protocol(),
			storer.String():      delayedProtocol(psStorer.Protocol(), time.Second),
		}),
		streamtest.WithBaseAddr(origin),
	)
	psOrigin, _ := createPushSyncNodeWithRadius(t, origin, defaultPrices, recorder, nil, nil, radius, mock.WithPeers(shallowPeer, storer))

	receipt, err := psOrigin.PushChunkToClosest(context.Background(), chunk)
	if err != nil {
		t.Fatalf("got %v, want a valid receipt", err)
	}

	pub, err := crypto.Recover(receipt.Signature, receipt.Address.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	signedBy, err := crypto.NewOverlayAddress(*pub, 1, receipt.Nonce)
	if err != nil {
		t.Fatal(err)
	}
	if !signedBy.Equal(storer) {
		t.Fatalf("receipt signed by %s, want the storer %s", signedBy, storer)
	}

	// both peers were pushed to: the shallow one first, the storer in parallel
	waitOnRecordAndTest(t, shallowPeer, recorder, chunk.Address(), chunk.Data())
	waitOnRecordAndTest(t, storer, recorder, chunk.Address(), chunk.Data())
}

// TestOutOfDepthStoring verifies that when a storer is forced (ErrWantSelf) but
// the chunk is outside its AOR, it refuses to store and returns an error rather
// than storing a chunk it will immediately evict.
func TestOutOfDepthStoring(t *testing.T) {
	t.Parallel()

	chunk := testingc.FixtureChunk("7000")

	var highPO uint8 = 31

	// Storer address has very low proximity to the chunk; its radius is highPO.
	// It has no closer peers (ErrWantSelf) but MUST refuse to store because
	// the chunk is far outside its AOR.
	pivotNode := swarm.MustParseHexAddress("0000000000000000000000000000000000000000000000000000000000000000")
	closestPeer := swarm.MustParseHexAddress("6000000000000000000000000000000000000000000000000000000000000000")

	psPeer, _ := createPushSyncNodeWithRadius(t, closestPeer, defaultPrices, nil, nil, defaultSigner(chunk), highPO, mock.WithClosestPeerErr(topology.ErrWantSelf))

	recorder := streamtest.New(streamtest.WithProtocols(psPeer.Protocol()), streamtest.WithBaseAddr(pivotNode))

	psPivot, _ := createPushSyncNodeWithRadius(t, pivotNode, defaultPrices, recorder, nil, defaultSigner(chunk), highPO, mock.WithClosestPeer(closestPeer))

	_, err := psPivot.PushChunkToClosest(context.Background(), chunk)

	// The storer correctly refused to store, so the origin exhausted its peers.
	// The chunk is outside the origin's AOR as well, so it must not fall back
	// to storing the chunk itself, and since its peers were tried the failure
	// must not look like a node without peers.
	if !errors.Is(err, pushsync.ErrOutOfDepthStoring) {
		t.Fatalf("got %v, want %v", err, pushsync.ErrOutOfDepthStoring)
	}
}

// TestForwarderOutOfDepthNoUnwrap verifies that a forwarder left without peers
// does not unwrap a chunk that it refuses to store.
func TestForwarderOutOfDepthNoUnwrap(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const radius = 31

		chunk := testingc.FixtureChunk("7000")

		// the forwarder is outside the chunk's AOR and has no peers
		origin := swarm.MustParseHexAddress("0000000000000000000000000000000000000000000000000000000000000000")
		forwarder := swarm.MustParseHexAddress("6000000000000000000000000000000000000000000000000000000000000000")

		var unwrapped atomic.Int32
		unwrap := func(swarm.Chunk) { unwrapped.Add(1) }

		psForwarder, _ := createPushSyncNodeWithRadius(t, forwarder, defaultPrices, nil, unwrap, defaultSigner(chunk), radius, mock.WithClosestPeerErr(topology.ErrNotFound))
		recorder := streamtest.New(streamtest.WithProtocols(psForwarder.Protocol()), streamtest.WithBaseAddr(origin))
		psOrigin, _ := createPushSyncNodeWithRadius(t, origin, defaultPrices, recorder, nil, defaultSigner(chunk), radius, mock.WithClosestPeer(forwarder))

		if _, err := psOrigin.PushChunkToClosest(context.Background(), chunk); err == nil {
			t.Fatal("got a receipt, want the forwarder to refuse the chunk")
		}
		synctest.Wait()

		if got := unwrapped.Load(); got != 0 {
			t.Fatalf("got %d unwraps, want 0", got)
		}
	})
}

// TestOriginNoUnwrap verifies that an origin without a peer that takes the
// chunk does not unwrap the chunk, whether it keeps the chunk or not.
func TestOriginNoUnwrap(t *testing.T) {
	t.Parallel()

	var (
		chunk  = testingc.FixtureChunk("7000")
		origin = swarm.MustParseHexAddress("0000000000000000000000000000000000000000000000000000000000000000")
		peer   = swarm.MustParseHexAddress("6000000000000000000000000000000000000000000000000000000000000000")
	)

	for _, tc := range []struct {
		name     string
		radius   uint8
		topology mock.Option
		wantErr  error
	}{
		{
			name:     "within AOR",
			radius:   0,
			topology: mock.WithClosestPeerErr(topology.ErrNotFound),
			wantErr:  topology.ErrWantSelf,
		},
		{
			// the only peer gives an error
			name:     "outside of AOR",
			radius:   31,
			topology: mock.WithPeers(peer),
			wantErr:  pushsync.ErrOutOfDepthStoring,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				var unwrapped atomic.Int32
				unwrap := func(swarm.Chunk) { unwrapped.Add(1) }

				recorder := streamtest.New(
					streamtest.WithStreamError(func(swarm.Address, string, string, string) error {
						return errors.New("peer unreachable")
					}),
					streamtest.WithBaseAddr(origin),
				)
				psOrigin, _ := createPushSyncNodeWithRadius(t, origin, defaultPrices, recorder, unwrap, nil, tc.radius, tc.topology)

				if _, err := psOrigin.PushChunkToClosest(context.Background(), chunk); !errors.Is(err, tc.wantErr) {
					t.Fatalf("got %v, want %v", err, tc.wantErr)
				}
				synctest.Wait()

				if got := unwrapped.Load(); got != 0 {
					t.Fatalf("got %d unwraps, want 0", got)
				}
			})
		})
	}
}

// TestForwardToUnhealthyCloserPeer verifies that a forwarder outside of the
// chunk's AOR does not claim to be the closest node only because the closer
// peer is unhealthy: it forwards the chunk to that peer.
func TestForwardToUnhealthyCloserPeer(t *testing.T) {
	t.Parallel()

	const radius = 3

	key, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}
	signer := crypto.NewDefaultSigner(key)
	pubKey, err := signer.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	storer, err := crypto.NewOverlayAddress(*pubKey, 1, blockHash.Bytes())
	if err != nil {
		t.Fatal(err)
	}

	// the chunk is within the storer's AOR; the forwarder and the origin
	// share fewer bits with it than the radius
	chunk := testingc.GenerateValidRandomChunkAt(t, storer, radius)
	flipBit := func(a swarm.Address, bit int) swarm.Address {
		b := a.Clone().Bytes()
		b[0] ^= 0x80 >> bit
		return swarm.NewAddress(b)
	}
	forwarder := flipBit(chunk.Address(), radius-1)
	origin := flipBit(chunk.Address(), 0)

	psStorer, storerStore := createPushSyncNodeWithRadius(t, storer, defaultPrices, nil, nil, signer, radius, mock.WithClosestPeerErr(topology.ErrWantSelf))

	// the forwarder's only closer peer is the storer, which is not healthy
	forwarderRecorder := streamtest.New(streamtest.WithProtocols(psStorer.Protocol()), streamtest.WithBaseAddr(forwarder))
	psForwarder, _ := createPushSyncNodeWithRadius(t, forwarder, defaultPrices, forwarderRecorder, nil, nil, radius,
		mock.WithClosestPeerFunc(func(_ swarm.Address, _ bool, filter topology.Select, skipPeers ...swarm.Address) (swarm.Address, error) {
			if filter.Healthy || swarm.ContainsAddress(skipPeers, storer) {
				return swarm.ZeroAddress, topology.ErrWantSelf
			}
			return storer, nil
		}),
	)

	originRecorder := streamtest.New(streamtest.WithProtocols(psForwarder.Protocol()), streamtest.WithBaseAddr(origin))
	psOrigin, _ := createPushSyncNodeWithRadius(t, origin, defaultPrices, originRecorder, nil, nil, radius, mock.WithPeers(forwarder))

	receipt, err := psOrigin.PushChunkToClosest(context.Background(), chunk)
	if err != nil {
		t.Fatal(err)
	}
	if !chunk.Address().Equal(receipt.Address) {
		t.Fatal("invalid receipt")
	}

	storerStore.chunksMu.Lock()
	_, has := storerStore.chunksPut[chunk.Address().ByteString()]
	storerStore.chunksMu.Unlock()
	if !has {
		t.Fatal("chunk not stored by the node within AOR")
	}
}

// TestOriginSelfStore verifies that an origin without peers falls back to
// storing the chunk itself only when the chunk is within its AOR.
func TestOriginSelfStore(t *testing.T) {
	t.Parallel()

	const radius = 4

	// the chunk shares more than radius bits with the near origin and no bits
	// with the far one
	near := swarm.MustParseHexAddress("0000000000000000000000000000000000000000000000000000000000000000")
	far := swarm.MustParseHexAddress("8000000000000000000000000000000000000000000000000000000000000000")
	chunk := testingc.GenerateValidRandomChunkAt(t, near, radius)

	for _, tc := range []struct {
		name    string
		origin  swarm.Address
		wantErr error
	}{
		{name: "within AOR", origin: near, wantErr: topology.ErrWantSelf},
		{name: "outside AOR", origin: far, wantErr: topology.ErrNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			psOrigin, _ := createPushSyncNodeWithRadius(t, tc.origin, defaultPrices, nil, nil, defaultSigner(chunk), radius, mock.WithClosestPeerErr(topology.ErrNotFound))

			_, err := psOrigin.PushChunkToClosest(context.Background(), chunk)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("got %v, want %v", err, tc.wantErr)
			}
		})
	}
}

// TestPushChunkToClosest tests the sending of chunk to closest peer from the origination source perspective.
// it also checks whether the tags are incremented properly if they are present
func TestPushChunkToClosest(t *testing.T) {
	t.Parallel()
	// chunk data to upload
	chunk := testingc.FixtureChunk("7000").WithTagID(1)

	// create a pivot node and a mocked closest node
	pivotNode := swarm.MustParseHexAddress("0000000000000000000000000000000000000000000000000000000000000000")   // base is 0000
	closestPeer := swarm.MustParseHexAddress("6000000000000000000000000000000000000000000000000000000000000000") // binary 0110 -> po 1
	callbackC := make(chan struct{}, 1)
	// peer is the node responding to the chunk receipt message
	// mock should return ErrWantSelf since there's no one to forward to

	psPeer, _, peerAccounting := createPushSyncNode(t, closestPeer, defaultPrices, nil, chanFunc(callbackC), defaultSigner(chunk), mock.WithClosestPeerErr(topology.ErrWantSelf))

	recorder := streamtest.New(streamtest.WithProtocols(psPeer.Protocol()), streamtest.WithBaseAddr(pivotNode))

	// pivot node needs the streamer since the chunk is intercepted by
	// the chunk worker, then gets sent by opening a new stream
	psPivot, pivotStorer, pivotAccounting := createPushSyncNode(t, pivotNode, defaultPrices, recorder, nil, defaultSigner(chunk), mock.WithClosestPeer(closestPeer))

	// Trigger the sending of chunk to the closest node
	receipt, err := psPivot.PushChunkToClosest(context.Background(), chunk)
	if err != nil {
		t.Fatal(err)
	}

	if !chunk.Address().Equal(receipt.Address) {
		t.Fatal("invalid receipt")
	}

	// this intercepts the outgoing delivery message
	waitOnRecordAndTest(t, closestPeer, recorder, chunk.Address(), chunk.Data())

	// this intercepts the incoming receipt message
	waitOnRecordAndTest(t, closestPeer, recorder, chunk.Address(), nil)

	found, count := pivotStorer.hasReported(t, chunk.Address())
	if !found {
		t.Fatalf("chunk %s not reported", chunk.Address())
	}

	if count != 1 {
		t.Fatalf("tags error")
	}

	balance, err := pivotAccounting.Balance(closestPeer)
	if err != nil {
		t.Fatal(err)
	}

	if balance.Int64() != -int64(fixedPrice) {
		t.Fatalf("unexpected balance on pivot. want %d got %d", -int64(fixedPrice), balance)
	}

	balance, err = peerAccounting.Balance(pivotNode)
	if err != nil {
		t.Fatal(err)
	}

	if balance.Int64() != int64(fixedPrice) {
		t.Fatalf("unexpected balance on peer. want %d got %d", int64(fixedPrice), balance)
	}

	// check if the pss delivery hook is called
	select {
	case <-callbackC:
	case <-time.After(100 * time.Millisecond):
		t.Fatalf("delivery hook was not called")
	}
}

func TestPushChunkToNextClosest(t *testing.T) {
	t.Parallel()

	// chunk data to upload
	chunk := testingc.FixtureChunk("7000").WithTagID(1)

	// create a pivot node and a mocked closest node
	pivotNode := swarm.MustParseHexAddress("0000000000000000000000000000000000000000000000000000000000000000") // base is 0000

	peer1 := swarm.MustParseHexAddress("6000000000000000000000000000000000000000000000000000000000000000")
	peer2 := swarm.MustParseHexAddress("5000000000000000000000000000000000000000000000000000000000000000")

	// peer is the node responding to the chunk receipt message
	// mock should return ErrWantSelf since there's no one to forward to
	psPeer1, _, peerAccounting1 := createPushSyncNode(t, peer1, defaultPrices, nil, nil, defaultSigner(chunk), mock.WithClosestPeerErr(topology.ErrWantSelf))

	psPeer2, _, peerAccounting2 := createPushSyncNode(t, peer2, defaultPrices, nil, nil, defaultSigner(chunk), mock.WithClosestPeerErr(topology.ErrWantSelf))

	fail := true
	var lock sync.Mutex

	recorder := streamtest.New(
		streamtest.WithProtocols(
			psPeer1.Protocol(),
			psPeer2.Protocol(),
		),
		streamtest.WithMiddlewares(
			func(h p2p.HandlerFunc) p2p.HandlerFunc {
				return func(ctx context.Context, peer p2p.Peer, stream p2p.Stream) error {
					// this hack is required to simulate first storer node failing
					lock.Lock()
					defer lock.Unlock()
					if fail {
						fail = false
						stream.Close()
						return errors.New("peer not reachable")
					}

					if err := h(ctx, peer, stream); err != nil {
						return err
					}
					// close stream after all previous middlewares wrote to it
					// so that the receiving peer can get all the post messages
					return stream.Close()
				}
			},
		),
		streamtest.WithBaseAddr(pivotNode),
	)

	// pivot node needs the streamer since the chunk is intercepted by
	// the chunk worker, then gets sent by opening a new stream
	psPivot, pivotStorer, pivotAccounting := createPushSyncNode(t, pivotNode, defaultPrices, recorder, nil, defaultSigner(chunk), mock.WithPeers(peer1, peer2))

	// Trigger the sending of chunk to the closest node
	receipt, err := psPivot.PushChunkToClosest(context.Background(), chunk)
	if err != nil {
		t.Fatal(err)
	}

	if !chunk.Address().Equal(receipt.Address) {
		t.Fatal("invalid receipt")
	}

	found, count := pivotStorer.hasReported(t, chunk.Address())
	if !found {
		t.Fatalf("chunk %s not reported", chunk.Address())
	}

	// the write to the first peer might succeed or
	// fail, so it is not guaranteed that two increments
	// are made to Sent. expect >= 1
	if count == 0 {
		t.Fatalf("tags error got %d want >= 1", count)
	}

	waitPushStreamsToBothClosestPeers(t, recorder, peer1, peer2)

	// The storer that applied PrepareDebit books +price toward the pivot.
	peerThatEarnedFromPush(t, peer1, peerAccounting1, peer2, peerAccounting2, pivotNode)
	if !anyPeerHasValidPushStream(t, recorder, []swarm.Address{peer1, peer2}, chunk) {
		t.Fatal("expected at least one closest peer with a full delivery+receipt stream record")
	}
	b1, err := pivotAccounting.Balance(peer1)
	if err != nil {
		t.Fatal(err)
	}
	b2, err := pivotAccounting.Balance(peer2)
	if err != nil {
		t.Fatal(err)
	}
	sum := b1.Int64() + b2.Int64()
	if sum != -int64(fixedPrice) {
		t.Fatalf("pivot combined balance toward closest peers: want %d got %d (%s=%d %s=%d)",
			-int64(fixedPrice), sum, peer1, b1.Int64(), peer2, b2.Int64())
	}
}

// peerThatEarnedFromPush asserts exactly one closest peer has balance +fixedPrice toward the pivot (successful storer debit).
func peerThatEarnedFromPush(
	t *testing.T,
	peer1 swarm.Address, peerAcct1 accounting.Interface,
	peer2 swarm.Address, peerAcct2 accounting.Interface,
	pivot swarm.Address,
) {
	t.Helper()
	want := int64(fixedPrice)
	n := 0
	for _, p := range []struct {
		addr swarm.Address
		acct accounting.Interface
	}{{peer1, peerAcct1}, {peer2, peerAcct2}} {
		b, err := p.acct.Balance(pivot)
		if err != nil {
			t.Fatal(err)
		}
		if b.Int64() == want {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("want exactly one peer with balance +%d toward pivot, got %d", fixedPrice, n)
	}
}

func anyPeerHasValidPushStream(t *testing.T, recorder *streamtest.Recorder, peers []swarm.Address, chunk swarm.Chunk) bool {
	t.Helper()
	for _, p := range peers {
		recs, err := recorder.Records(p, pushsync.ProtocolName, pushsync.ProtocolVersion, pushsync.StreamName)
		if err != nil {
			continue
		}
		for _, rec := range recs {
			if pushStreamRecordValid(rec, chunk) {
				return true
			}
		}
	}
	return false
}

// waitPushStreamsToBothClosestPeers waits until the recorder shows at least one push stream
// opened to each peer, i.e. the pivot attempted another closest after the first path.
func waitPushStreamsToBothClosestPeers(t *testing.T, recorder *streamtest.Recorder, peer1, peer2 swarm.Address) {
	t.Helper()

	timeout := time.After(pushNextClosestSpinlockWait)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()

	for {
		r1, e1 := recorder.Records(peer1, pushsync.ProtocolName, pushsync.ProtocolVersion, pushsync.StreamName)
		r2, e2 := recorder.Records(peer2, pushsync.ProtocolName, pushsync.ProtocolVersion, pushsync.StreamName)
		if e1 == nil && len(r1) > 0 && e2 == nil && len(r2) > 0 {
			return
		}
		select {
		case <-ticker.C:
		case <-timeout:
			t.Fatal("timed out waiting for push streams to both closest peers")
			return
		}
	}
}

func pushStreamRecordValid(rec *streamtest.Record, ch swarm.Chunk) bool {
	in := rec.In()
	if len(in) == 0 {
		return false
	}
	dmsgs, err := protobuf.ReadMessages(
		bytes.NewReader(in),
		func() protobuf.Message { return new(pb.Delivery) },
	)
	if err != nil || len(dmsgs) != 1 {
		return false
	}
	d := dmsgs[0].(*pb.Delivery)
	if !bytes.Equal(d.Address, ch.Address().Bytes()) || !bytes.Equal(d.Data, ch.Data()) {
		return false
	}
	out := rec.Out()
	if len(out) == 0 {
		return false
	}
	rmsgs, err := protobuf.ReadMessages(
		bytes.NewReader(out),
		func() protobuf.Message { return new(pb.Receipt) },
	)
	if err != nil || len(rmsgs) != 1 {
		return false
	}
	rcpt := rmsgs[0].(*pb.Receipt)
	return swarm.NewAddress(rcpt.Address).Equal(ch.Address())
}

func TestPushChunkToClosestErrorAttemptRetry(t *testing.T) {
	t.Parallel()

	// chunk data to upload
	chunk := testingc.FixtureChunk("7000").WithTagID(1)

	// create a pivot node and a mocked closest node
	pivotNode := swarm.MustParseHexAddress("0000000000000000000000000000000000000000000000000000000000000000") // base is 0000

	peer1 := swarm.MustParseHexAddress("6000000000000000000000000000000000000000000000000000000000000000")
	peer2 := swarm.MustParseHexAddress("5000000000000000000000000000000000000000000000000000000000000000")
	peer3 := swarm.MustParseHexAddress("9000000000000000000000000000000000000000000000000000000000000000")
	peer4 := swarm.MustParseHexAddress("4000000000000000000000000000000000000000000000000000000000000000")

	// peer is the node responding to the chunk receipt message
	// mock should return ErrWantSelf since there's no one to forward to
	psPeer1, _, peerAccounting1 := createPushSyncNode(t, peer1, defaultPrices, nil, nil, defaultSigner(chunk), mock.WithClosestPeerErr(topology.ErrWantSelf))

	psPeer2, _, peerAccounting2 := createPushSyncNode(t, peer2, defaultPrices, nil, nil, defaultSigner(chunk), mock.WithClosestPeerErr(topology.ErrWantSelf))

	psPeer3, _, peerAccounting3 := createPushSyncNode(t, peer3, defaultPrices, nil, nil, defaultSigner(chunk), mock.WithClosestPeerErr(topology.ErrWantSelf))

	psPeer4, _, peerAccounting4 := createPushSyncNode(t, peer4, defaultPrices, nil, nil, defaultSigner(chunk), mock.WithClosestPeerErr(topology.ErrWantSelf))

	recorder := streamtest.New(
		streamtest.WithProtocols(
			psPeer1.Protocol(),
			psPeer2.Protocol(),
			psPeer3.Protocol(),
			psPeer4.Protocol(),
		),
		streamtest.WithBaseAddr(pivotNode),
	)

	var pivotAccounting *accountingmock.Service
	pivotAccounting = accountingmock.NewAccounting(
		accountingmock.WithPrepareCreditFunc(func(peer swarm.Address, price uint64, originated bool) (accounting.Action, error) {
			if peer.String() == peer4.String() {
				return pivotAccounting.MakeCreditAction(peer, price), nil
			}
			return nil, errors.New("unable to reserve")
		}),
	)

	psPivot, pivotStorer := createPushSyncNodeWithAccounting(t, pivotNode, defaultPrices, recorder, nil, defaultSigner(chunk), pivotAccounting, log.Noop, func(*soc.SOC) {}, mock.WithPeers(peer1, peer2, peer3, peer4))

	// Trigger the sending of chunk to the closest node
	receipt, err := psPivot.PushChunkToClosest(context.Background(), chunk)
	if err != nil {
		t.Fatal(err)
	}

	if !chunk.Address().Equal(receipt.Address) {
		t.Fatal("invalid receipt")
	}

	// this intercepts the outgoing delivery message
	waitOnRecordAndTest(t, peer4, recorder, chunk.Address(), chunk.Data())

	// this intercepts the incoming receipt message
	waitOnRecordAndTest(t, peer4, recorder, chunk.Address(), nil)

	// out of 4, 3 peers should return accounting error. So we should have effectively
	// sent only 1 msg
	found, count := pivotStorer.hasReported(t, chunk.Address())
	if !found {
		t.Fatalf("chunk %s not reported", chunk.Address())
	}
	if count != 1 {
		t.Fatalf("tags error")
	}

	balance, err := pivotAccounting.Balance(peer4)
	if err != nil {
		t.Fatal(err)
	}

	if balance.Int64() != -int64(fixedPrice) {
		t.Fatalf("unexpected balance on pivot. want %d got %d", -int64(fixedPrice), balance)
	}

	balance4, err := peerAccounting4.Balance(pivotNode)
	if err != nil {
		t.Fatal(err)
	}

	if balance4.Int64() != int64(fixedPrice) {
		t.Fatalf("unexpected balance on peer4. want %d got %d", int64(fixedPrice), balance4)
	}

	for _, p := range []struct {
		addr swarm.Address
		acct accounting.Interface
	}{
		{peer1, peerAccounting1},
		{peer2, peerAccounting2},
		{peer3, peerAccounting3},
	} {
		bal, err := p.acct.Balance(p.addr)
		if err != nil {
			t.Fatal(err)
		}

		if bal.Int64() != 0 {
			t.Fatalf("unexpected balance on %s. want %d got %d", p.addr, 0, bal)
		}
	}
}

// TestHandler expect a chunk from a node on a stream. It then stores the chunk in the local store and
// sends back a receipt. This is tested by intercepting the incoming stream for proper messages.
// It also sends the chunk to the closest peer and receives a receipt.
//
// Chunk moves from   TriggerPeer -> PivotPeer -> ClosestPeer
func TestHandler(t *testing.T) {
	t.Parallel()
	// chunk data to upload
	chunk := testingc.FixtureChunk("7000")

	// create a pivot node and a mocked closest node
	triggerPeer := swarm.MustParseHexAddress("0000000000000000000000000000000000000000000000000000000000000000")
	pivotPeer := swarm.MustParseHexAddress("5000000000000000000000000000000000000000000000000000000000000000")
	closestPeer := swarm.MustParseHexAddress("6000000000000000000000000000000000000000000000000000000000000000")

	// Create the closest peer
	psClosestPeer, _, closestAccounting := createPushSyncNode(t, closestPeer, defaultPrices, nil, nil, defaultSigner(chunk), mock.WithClosestPeerErr(topology.ErrWantSelf))

	// creating the pivot peer
	psPivot, _, pivotAccounting := createPushSyncNode(t, pivotPeer, defaultPrices, nil, nil, defaultSigner(chunk), mock.WithPeers(closestPeer))

	combinedRecorder := streamtest.New(streamtest.WithProtocols(psPivot.Protocol(), psClosestPeer.Protocol()), streamtest.WithBaseAddr(triggerPeer))

	// Creating the trigger peer
	psTriggerPeer, _, triggerAccounting := createPushSyncNode(t, triggerPeer, defaultPrices, combinedRecorder, nil, defaultSigner(chunk), mock.WithPeers(pivotPeer, closestPeer))

	receipt, err := psTriggerPeer.PushChunkToClosest(context.Background(), chunk)
	if err != nil {
		t.Fatal(err)
	}

	if !chunk.Address().Equal(receipt.Address) {
		t.Fatal("invalid receipt")
	}

	// Pivot peer will forward the chunk to its closest peer. Intercept the incoming stream from pivot node and check
	// for the correctness of the chunk
	waitOnRecordAndTest(t, closestPeer, combinedRecorder, chunk.Address(), chunk.Data())

	// Similarly intercept the same incoming stream to see if the closest peer is sending a proper receipt
	waitOnRecordAndTest(t, closestPeer, combinedRecorder, chunk.Address(), nil)

	// In the received stream, check if a receipt is sent from pivot peer and check for its correctness.
	waitOnRecordAndTest(t, pivotPeer, combinedRecorder, chunk.Address(), nil)

	// In pivot peer,  intercept the incoming delivery chunk from the trigger peer and check for correctness
	waitOnRecordAndTest(t, pivotPeer, combinedRecorder, chunk.Address(), chunk.Data())

	balance, err := triggerAccounting.Balance(pivotPeer)
	if err != nil {
		t.Fatal(err)
	}

	if balance.Int64() != -int64(fixedPrice) {
		t.Fatalf("unexpected balance on trigger. want %d got %d", -int64(fixedPrice), balance)
	}

	balance, err = triggerAccounting.Balance(closestPeer)
	if err != nil {
		t.Fatal(err)
	}

	if balance.Int64() != -int64(fixedPrice) {
		t.Fatalf("unexpected balance on trigger. want %d got %d", -int64(fixedPrice), balance)
	}

	balance, err = pivotAccounting.Balance(triggerPeer)
	if err != nil {
		t.Fatal(err)
	}

	if balance.Int64() != 0 {
		t.Fatalf("unexpected balance on pivot. want %d got %d", int64(fixedPrice), balance)
	}

	balance, err = pivotAccounting.Balance(closestPeer)
	if err != nil {
		t.Fatal(err)
	}

	if balance.Int64() != 0 {
		t.Fatalf("unexpected balance on pivot. want %d got %d", -int64(fixedPrice), balance)
	}

	balance, err = closestAccounting.Balance(pivotPeer)
	if err != nil {
		t.Fatal(err)
	}

	if balance.Int64() != 0 {
		t.Fatalf("unexpected balance on closest. want %d got %d", int64(fixedPrice), balance)
	}
}

// TestHandlerRejectsInvalidSOC checks that a chunk carrying a well-formed and
// correctly signed SOC payload, which nevertheless does not pass soc.Valid, is
// rejected by the handler and is neither stored nor handed to the gsoc listener.
func TestHandlerRejectsInvalidSOC(t *testing.T) {
	t.Parallel()

	for _, tc := range invalidSOCs(t) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if soc.Valid(tc.chunk) {
				t.Fatal("test chunk must not be a valid soc")
			}
			if _, err := soc.FromChunk(tc.chunk); err != nil {
				t.Fatalf("test chunk must parse as soc: %v", err)
			}

			pivotNode := swarm.MustParseHexAddress("0000000000000000000000000000000000000000000000000000000000000000")
			closestPeer := swarm.MustParseHexAddress("8000000000000000000000000000000000000000000000000000000000000000")

			var gsocCalls atomic.Int32
			gsocListener := func(*soc.SOC) { gsocCalls.Add(1) }

			psPeer, peerStorer, _ := createGsocPushSyncNode(t, closestPeer, defaultPrices, nil, gsocListener, defaultSigner(tc.chunk), mock.WithClosestPeerErr(topology.ErrWantSelf))
			recorder := streamtest.New(streamtest.WithProtocols(psPeer.Protocol()), streamtest.WithBaseAddr(pivotNode))
			psPivot, _, _ := createPushSyncNode(t, pivotNode, defaultPrices, recorder, nil, defaultSigner(tc.chunk), mock.WithClosestPeer(closestPeer))

			if _, err := psPivot.PushChunkToClosest(context.Background(), tc.chunk); err == nil {
				t.Error("expected push of invalid soc to be rejected")
			}

			if peerStorer.hasChunk(t, tc.chunk.Address()) {
				t.Error("invalid soc stored in reserve")
			}
			if n := gsocCalls.Load(); n != 0 {
				t.Errorf("gsoc listener called %d times for invalid soc", n)
			}
		})
	}
}

type invalidSOC struct {
	name  string
	chunk swarm.Chunk
}

// invalidSOCs returns chunks whose data is a correctly signed SOC that
// soc.FromChunk accepts but soc.Valid rejects.
func invalidSOCs(t *testing.T) []invalidSOC {
	t.Helper()

	cac := testingc.GenerateTestRandomChunk()

	// a regular SOC sent under an address other than keccak(id, owner)
	key, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}
	id := make([]byte, swarm.HashSize)
	sch, err := soc.New(id, cac).Sign(crypto.NewDefaultSigner(key))
	if err != nil {
		t.Fatal(err)
	}
	wrongAddress := swarm.NewChunk(cac.Address(), sch.Data()).WithStamp(postagetesting.MustNewStamp())

	// a replica SOC with the correct address, but whose id does not match the
	// wrapped chunk address
	replicasKey, err := crypto.DecodeSecp256k1PrivateKey(append([]byte{1}, make([]byte, 31)...))
	if err != nil {
		t.Fatal(err)
	}
	replicaID := bytes.Repeat([]byte{0xff}, swarm.HashSize)
	rch, err := soc.New(replicaID, cac).Sign(crypto.NewDefaultSigner(replicasKey))
	if err != nil {
		t.Fatal(err)
	}
	badReplica := rch.WithStamp(postagetesting.MustNewStamp())

	return []invalidSOC{
		{name: "mismatched address", chunk: wrongAddress},
		{name: "replica with mismatched id", chunk: badReplica},
	}
}

func TestPropagateErrMsg(t *testing.T) {
	t.Parallel()
	// chunk data to upload
	chunk := testingc.FixtureChunk("7000")

	// create a pivot node and a mocked closest node
	triggerPeer := swarm.MustParseHexAddress("0000000000000000000000000000000000000000000000000000000000000000")
	pivotPeer := swarm.MustParseHexAddress("5000000000000000000000000000000000000000000000000000000000000000")
	closestPeer := swarm.MustParseHexAddress("7000000000000000000000000000000000000000000000000000000000000000")

	faultySigner := cryptomock.New(cryptomock.WithSignFunc(func([]byte) ([]byte, error) {
		return nil, errors.New("simulated error")
	}))

	buf := new(bytes.Buffer)
	captureLogger := log.NewLogger("test", log.WithSink(buf))

	// Create the closest peer
	psClosestPeer, _ := createPushSyncNodeWithAccounting(t, closestPeer, defaultPrices, nil, nil, faultySigner, accountingmock.NewAccounting(), log.Noop, func(*soc.SOC) {}, mock.WithClosestPeerErr(topology.ErrWantSelf))

	// creating the pivot peer
	psPivot, _ := createPushSyncNodeWithAccounting(t, pivotPeer, defaultPrices, nil, nil, defaultSigner(chunk), accountingmock.NewAccounting(), log.Noop, func(*soc.SOC) {}, mock.WithPeers(closestPeer))

	combinedRecorder := streamtest.New(streamtest.WithProtocols(psPivot.Protocol(), psClosestPeer.Protocol()), streamtest.WithBaseAddr(triggerPeer))

	// Creating the trigger peer
	psTriggerPeer, _ := createPushSyncNodeWithAccounting(t, triggerPeer, defaultPrices, combinedRecorder, nil, defaultSigner(chunk), accountingmock.NewAccounting(), captureLogger, func(*soc.SOC) {}, mock.WithPeers(pivotPeer))

	_, err := psTriggerPeer.PushChunkToClosest(context.Background(), chunk)
	if err == nil {
		t.Fatal("should received error")
	}

	want := p2p.NewChunkDeliveryError("receipt signature: simulated error")
	if got := buf.String(); !strings.Contains(got, want.Error()) {
		t.Fatalf("got log %s, want %s", got, want)
	}
}

func TestSignsReceipt(t *testing.T) {
	t.Parallel()

	// chunk data to upload
	chunk := testingc.FixtureChunk("7000")

	invalidSigner := cryptomock.New(cryptomock.WithSignFunc(func([]byte) ([]byte, error) {
		return []byte{1}, nil
	}))

	// create a pivot node and a mocked closest node
	pivotPeer := swarm.MustParseHexAddress("0000000000000000000000000000000000000000000000000000000000000000")
	closestPeer := swarm.MustParseHexAddress("6000000000000000000000000000000000000000000000000000000000000000")

	// Create the closest peer
	psClosestPeer, _, _ := createPushSyncNode(t, closestPeer, defaultPrices, nil, nil, invalidSigner, mock.WithClosestPeerErr(topology.ErrWantSelf))

	closestRecorder := streamtest.New(streamtest.WithProtocols(psClosestPeer.Protocol()), streamtest.WithBaseAddr(pivotPeer))

	// creating the pivot peer who will act as a forwarder node with a higher price (17)
	psPivot, _, _ := createPushSyncNode(t, pivotPeer, defaultPrices, closestRecorder, nil, invalidSigner, mock.WithPeers(closestPeer))

	_, err := psPivot.PushChunkToClosest(context.Background(), chunk)
	if !errors.Is(err, topology.ErrWantSelf) { // because the receipt are invalid, the node will eventually return it self
		t.Fatal(err)
	}
}

func TestMultiplePushesAsForwarder(t *testing.T) {
	t.Parallel()

	// chunk data to upload
	chunk := testingc.FixtureChunk("7000")

	// create a pivot node and a mocked closest node
	pivotNode := swarm.MustParseHexAddress("0000000000000000000000000000000000000000000000000000000000000000") // base is 0000

	peer1 := swarm.MustParseHexAddress("5000000000000000000000000000000000000000000000000000000000000000")
	peer2 := swarm.MustParseHexAddress("4000000000000000000000000000000000000000000000000000000000000000")
	peer3 := swarm.MustParseHexAddress("3000000000000000000000000000000000000000000000000000000000000000")

	// peer is the node responding to the chunk receipt message
	// mock should return ErrWantSelf since there's no one to forward to
	psPeer1, storerPeer1, _ := createPushSyncNode(t, peer1, defaultPrices, nil, nil, defaultSigner(chunk), mock.WithClosestPeerErr(topology.ErrWantSelf))
	psPeer2, storerPeer2, _ := createPushSyncNode(t, peer2, defaultPrices, nil, nil, defaultSigner(chunk), mock.WithClosestPeerErr(topology.ErrWantSelf))
	psPeer3, storerPeer3, _ := createPushSyncNode(t, peer3, defaultPrices, nil, nil, defaultSigner(chunk), mock.WithClosestPeerErr(topology.ErrWantSelf))

	recorder := streamtest.New(
		streamtest.WithPeerProtocols(
			map[string]p2p.ProtocolSpec{
				peer1.String(): psPeer1.Protocol(),
				peer2.String(): psPeer2.Protocol(),
				peer3.String(): psPeer3.Protocol(),
			},
		),
		streamtest.WithBaseAddr(pivotNode),
	)

	psPivot, _, _ := createPushSyncNode(t, pivotNode, defaultPrices, recorder, nil, defaultSigner(chunk), mock.WithPeers(peer1, peer2, peer3))

	receipt, err := psPivot.PushChunkToClosest(context.Background(), chunk)
	if err != nil {
		t.Fatal(err)
	}

	if !chunk.Address().Equal(receipt.Address) {
		t.Fatal("invalid receipt")
	}

	waitOnRecordAndTest(t, peer1, recorder, chunk.Address(), chunk.Data())
	waitOnRecordAndTest(t, peer1, recorder, chunk.Address(), nil)
	waitOnRecordAndTest(t, peer2, recorder, chunk.Address(), chunk.Data())
	waitOnRecordAndTest(t, peer2, recorder, chunk.Address(), nil)
	waitOnRecordAndTest(t, peer3, recorder, chunk.Address(), chunk.Data())
	waitOnRecordAndTest(t, peer3, recorder, chunk.Address(), nil)

	want := true

	if got := storerPeer1.hasChunk(t, chunk.Address()); got != want {
		t.Fatalf("got %v, want %v", got, want)
	}

	if got := storerPeer2.hasChunk(t, chunk.Address()); got != want {
		t.Fatalf("got %v, want %v", got, want)
	}

	if got := storerPeer3.hasChunk(t, chunk.Address()); got != want {
		t.Fatalf("got %v, want %v", got, want)
	}
}

type testStorer struct {
	chunksMu       sync.Mutex
	chunksPut      map[string]swarm.Chunk
	chunksReported map[string]int
	putErr         error
}

func (ts *testStorer) ReservePutter() storage.Putter {
	return storage.PutterFunc(
		func(ctx context.Context, chunk swarm.Chunk) error {
			ts.chunksMu.Lock()
			defer ts.chunksMu.Unlock()
			if ts.putErr != nil {
				return ts.putErr
			}
			ts.chunksPut[chunk.Address().ByteString()] = chunk
			return nil
		},
	)
}

func (ts *testStorer) Report(ctx context.Context, chunk swarm.Chunk, state storage.ChunkState) error {
	if state != storage.ChunkSent {
		return errors.New("incorrect state")
	}

	ts.chunksMu.Lock()
	defer ts.chunksMu.Unlock()

	count, exists := ts.chunksReported[chunk.Address().ByteString()]
	if exists {
		count++
		ts.chunksReported[chunk.Address().ByteString()] = count
		return nil
	}

	ts.chunksReported[chunk.Address().ByteString()] = 1

	return nil
}

func (ts *testStorer) IsWithinStorageRadius(address swarm.Address) bool { return true }

func (ts *testStorer) StorageRadius() uint8 { return 0 }

func (ts *testStorer) hasChunk(t *testing.T, address swarm.Address) bool {
	t.Helper()

	ts.chunksMu.Lock()
	defer ts.chunksMu.Unlock()

	_, found := ts.chunksPut[address.ByteString()]
	return found
}

func (ts *testStorer) hasReported(t *testing.T, address swarm.Address) (bool, int) {
	t.Helper()

	ts.chunksMu.Lock()
	defer ts.chunksMu.Unlock()

	count, found := ts.chunksReported[address.ByteString()]
	return found, count
}

func createPushSyncNode(
	t *testing.T,
	addr swarm.Address,
	prices pricerParameters,
	recorder *streamtest.Recorder,
	unwrap func(swarm.Chunk),
	signer crypto.Signer,
	mockOpts ...mock.Option,
) (*pushsync.PushSync, *testStorer, accounting.Interface) {
	t.Helper()
	mockAccounting := accountingmock.NewAccounting()
	ps, mstorer := createPushSyncNodeWithAccounting(t, addr, prices, recorder, unwrap, signer, mockAccounting, log.Noop, func(*soc.SOC) {}, mockOpts...)
	return ps, mstorer, mockAccounting
}

func createGsocPushSyncNode(
	t *testing.T,
	addr swarm.Address,
	prices pricerParameters,
	recorder *streamtest.Recorder,
	gsocListener func(*soc.SOC),
	signer crypto.Signer,
	mockOpts ...mock.Option,
) (*pushsync.PushSync, *testStorer, accounting.Interface) {
	t.Helper()
	mockAccounting := accountingmock.NewAccounting()
	ps, mstorer := createPushSyncNodeWithAccounting(t, addr, prices, recorder, nil, signer, mockAccounting, log.Noop, gsocListener, mockOpts...)
	return ps, mstorer, mockAccounting
}

func createPushSyncNodeWithRadius(
	t *testing.T,
	addr swarm.Address,
	prices pricerParameters,
	recorder *streamtest.Recorder,
	unwrap func(swarm.Chunk),
	signer crypto.Signer,
	radius uint8,
	mockOpts ...mock.Option,
) (*pushsync.PushSync, *testStorer) {
	t.Helper()
	return createPushSyncNodeWithDoubling(t, addr, prices, recorder, unwrap, signer, radius, 0, 0, mockOpts...)
}

func createPushSyncNodeWithDoubling(
	t *testing.T,
	addr swarm.Address,
	prices pricerParameters,
	recorder *streamtest.Recorder,
	unwrap func(swarm.Chunk),
	signer crypto.Signer,
	radius uint8,
	doubling uint8,
	maxDoubling uint8,
	mockOpts ...mock.Option,
) (*pushsync.PushSync, *testStorer) {
	t.Helper()
	storer := &testStorer{
		chunksPut:      make(map[string]swarm.Chunk),
		chunksReported: make(map[string]int),
	}

	mockTopology := mock.NewTopologyDriver(mockOpts...)
	mockPricer := pricermock.NewMockService(prices.price, prices.peerPrice)

	recorderDisconnecter := streamtest.NewRecorderDisconnecter(recorder)
	if unwrap == nil {
		unwrap = func(swarm.Chunk) {}
	}

	validStamp := func(ch swarm.Chunk) (swarm.Chunk, error) {
		return ch, nil
	}

	radiusFunc := func() (uint8, error) { return radius, nil }

	ps := pushsync.New(addr, 1, blockHash.Bytes(), recorderDisconnecter, storer, radiusFunc, mockTopology, true, unwrap, func(*soc.SOC) {}, validStamp, log.Noop, accountingmock.NewAccounting(), mockPricer, signer, nil, stabilmock.NewSubscriber(true), doubling, maxDoubling)
	t.Cleanup(func() { ps.Close() })

	return ps, storer
}

func createPushSyncNodeWithAccounting(
	t *testing.T,
	addr swarm.Address,
	prices pricerParameters,
	recorder *streamtest.Recorder,
	unwrap func(swarm.Chunk),
	signer crypto.Signer,
	acct accounting.Interface,
	logger log.Logger,
	gsocListener func(*soc.SOC),
	mockOpts ...mock.Option,
) (*pushsync.PushSync, *testStorer) {
	t.Helper()
	storer := &testStorer{
		chunksPut:      make(map[string]swarm.Chunk),
		chunksReported: make(map[string]int),
	}

	mockTopology := mock.NewTopologyDriver(mockOpts...)
	mockPricer := pricermock.NewMockService(prices.price, prices.peerPrice)

	recorderDisconnecter := streamtest.NewRecorderDisconnecter(recorder)
	if unwrap == nil {
		unwrap = func(swarm.Chunk) {}
	}
	if gsocListener == nil {
		gsocListener = func(*soc.SOC) {}
	}

	validStamp := func(ch swarm.Chunk) (swarm.Chunk, error) {
		return ch, nil
	}

	radiusFunc := func() (uint8, error) { return 0, nil }

	ps := pushsync.New(addr, 1, blockHash.Bytes(), recorderDisconnecter, storer, radiusFunc, mockTopology, true, unwrap, gsocListener, validStamp, logger, acct, mockPricer, signer, nil, stabilmock.NewSubscriber(true), 0, 0)
	t.Cleanup(func() { ps.Close() })

	return ps, storer
}

func waitOnRecordAndTest(t *testing.T, peer swarm.Address, recorder *streamtest.Recorder, add swarm.Address, data []byte) {
	t.Helper()
	records := recorder.WaitRecords(t, peer, pushsync.ProtocolName, pushsync.ProtocolVersion, pushsync.StreamName, 1, 5)

	if data != nil {
		messages, err := protobuf.ReadMessages(
			bytes.NewReader(records[0].In()),
			func() protobuf.Message { return new(pb.Delivery) },
		)
		if err != nil {
			t.Fatal(err)
		}
		if messages == nil {
			t.Fatal("nil rcvd. for message")
		}
		if len(messages) > 1 {
			t.Fatal("too many messages")
		}
		delivery := messages[0].(*pb.Delivery)

		if !bytes.Equal(delivery.Address, add.Bytes()) {
			t.Fatalf("chunk address mismatch")
		}

		if !bytes.Equal(delivery.Data, data) {
			t.Fatalf("chunk data mismatch")
		}
	} else {
		messages, err := protobuf.ReadMessages(
			bytes.NewReader(records[0].In()),
			func() protobuf.Message { return new(pb.Receipt) },
		)
		if err != nil {
			t.Fatal(err)
		}
		if messages == nil {
			t.Fatal("nil rcvd. for message")
		}
		if len(messages) > 1 {
			t.Fatal("too many messages")
		}
		receipt := messages[0].(*pb.Receipt)
		receiptAddress := swarm.NewAddress(receipt.Address)

		if !receiptAddress.Equal(add) {
			t.Fatalf("receipt address mismatch")
		}
	}
}

func chanFunc(c chan<- struct{}) func(swarm.Chunk) {
	return func(_ swarm.Chunk) {
		c <- struct{}{}
	}
}

// validChunkAtPO returns a valid chunk at exactly proximity order po (at
// least 1) to the address.
func validChunkAtPO(t *testing.T, addr swarm.Address, po uint8) swarm.Chunk {
	t.Helper()

	for {
		// GenerateValidRandomChunkAt returns a chunk above the given order
		chunk := testingc.GenerateValidRandomChunkAt(t, addr, int(po)-1)
		if swarm.Proximity(chunk.Address().Bytes(), addr.Bytes()) == po {
			return chunk
		}
	}
}

// signerAtPO returns a signer whose overlay is at exactly proximity order po
// to the address.
func signerAtPO(t *testing.T, addr swarm.Address, po uint8) crypto.Signer {
	t.Helper()

	for {
		key, err := crypto.GenerateSecp256k1Key()
		if err != nil {
			t.Fatal(err)
		}
		signer := crypto.NewDefaultSigner(key)
		pubKey, err := signer.PublicKey()
		if err != nil {
			t.Fatal(err)
		}
		overlay, err := crypto.NewOverlayAddress(*pubKey, 1, blockHash.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		if swarm.Proximity(overlay.Bytes(), addr.Bytes()) == po {
			return signer
		}
	}
}

// receiptPO returns the proximity order to the chunk of the storer that signed
// the receipt.
func receiptPO(t *testing.T, receipt *pushsync.Receipt) uint8 {
	t.Helper()

	pubKey, err := crypto.Recover(receipt.Signature, receipt.Address.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	storer, err := crypto.NewOverlayAddress(*pubKey, 1, receipt.Nonce)
	if err != nil {
		t.Fatal(err)
	}
	return swarm.Proximity(storer.Bytes(), receipt.Address.Bytes())
}

// shallowSigner returns a signer whose overlay is outside the neighborhood of
// the address at the radius, so that its receipts are shallow.
func shallowSigner(t *testing.T, addr swarm.Address, radius uint8) crypto.Signer {
	t.Helper()

	for {
		key, err := crypto.GenerateSecp256k1Key()
		if err != nil {
			t.Fatal(err)
		}
		signer := crypto.NewDefaultSigner(key)
		pubKey, err := signer.PublicKey()
		if err != nil {
			t.Fatal(err)
		}
		overlay, err := crypto.NewOverlayAddress(*pubKey, 1, blockHash.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		if swarm.Proximity(overlay.Bytes(), addr.Bytes()) < radius {
			return signer
		}
	}
}

// delayedProtocol returns the protocol with handlers that wait for delay
// before they handle a stream.
func delayedProtocol(spec p2p.ProtocolSpec, delay time.Duration) p2p.ProtocolSpec {
	streams := slices.Clone(spec.StreamSpecs)
	for i := range streams {
		handler := streams[i].Handler
		streams[i].Handler = func(ctx context.Context, p p2p.Peer, s p2p.Stream) error {
			time.Sleep(delay)
			return handler(ctx, p, s)
		}
	}
	spec.StreamSpecs = streams
	return spec
}

// slowStorerSetup builds an origin whose closest peer stores the chunk and
// answers with a valid receipt only after delay, while enough other peers fail
// at once to spend the origin's whole push budget before that.
func slowStorerSetup(t *testing.T, delay time.Duration) (*pushsync.PushSync, swarm.Chunk, swarm.Address) {
	t.Helper()

	const radius = 2

	key, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}
	signer := crypto.NewDefaultSigner(key)
	pubKey, err := signer.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	storer, err := crypto.NewOverlayAddress(*pubKey, 1, blockHash.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	chunk := testingc.GenerateValidRandomChunkAt(t, storer, radius)

	psStorer, _ := createPushSyncNodeWithRadius(t, storer, defaultPrices, nil, nil, signer, radius, mock.WithClosestPeerErr(topology.ErrWantSelf))
	spec := delayedProtocol(psStorer.Protocol(), delay)

	// the storer is in the chunk's AOR, so the origin multiplexes and its
	// budget grows by the extra forwards
	const failingPeers = 34
	failing := make(map[string]bool, failingPeers)
	peers := make([]swarm.Address, 0, failingPeers+1)
	peers = append(peers, storer)
	for range failingPeers {
		b := swarm.RandAddress(t).Bytes()
		b[0] = chunk.Address().Bytes()[0] ^ 0x80 // po 0: farther than the storer
		addr := swarm.NewAddress(b)
		failing[addr.ByteString()] = true
		peers = append(peers, addr)
	}

	originBytes := chunk.Address().Clone().Bytes()
	originBytes[0] ^= 0x80
	origin := swarm.NewAddress(originBytes)

	recorder := streamtest.New(
		streamtest.WithPeerProtocols(map[string]p2p.ProtocolSpec{storer.String(): spec}),
		streamtest.WithStreamError(func(addr swarm.Address, _, _, _ string) error {
			if failing[addr.ByteString()] {
				return errors.New("peer unreachable")
			}
			return nil
		}),
		streamtest.WithBaseAddr(origin),
	)
	psOrigin, _ := createPushSyncNodeWithRadius(t, origin, defaultPrices, recorder, nil, nil, radius, mock.WithPeers(peers...))

	return psOrigin, chunk, storer
}

// TestOriginWaitsForInflightPush verifies that an origin whose push budget is
// spent still waits for a push in flight, which it pays for anyway.
func TestOriginWaitsForInflightPush(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		psOrigin, chunk, storer := slowStorerSetup(t, 10*time.Second)

		receipt, err := psOrigin.PushChunkToClosest(context.Background(), chunk)
		if err != nil {
			t.Fatalf("got %v, want the storer's receipt", err)
		}
		pub, err := crypto.Recover(receipt.Signature, receipt.Address.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		signedBy, err := crypto.NewOverlayAddress(*pub, 1, receipt.Nonce)
		if err != nil {
			t.Fatal(err)
		}
		if !signedBy.Equal(storer) {
			t.Fatalf("receipt signed by %s, want the storer %s", signedBy, storer)
		}
	})
}

// TestOriginInflightWaitCancelled verifies that an origin waiting for a push in
// flight still returns as soon as its context is cancelled.
func TestOriginInflightWaitCancelled(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const delay = 25 * time.Second
		psOrigin, chunk, _ := slowStorerSetup(t, delay)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		time.AfterFunc(6*time.Second, cancel)

		start := time.Now()
		if _, err := psOrigin.PushChunkToClosest(ctx, chunk); err == nil {
			t.Fatal("got nil error, want the push to end")
		}
		// the budget is spent at once, so an origin that does not wait for
		// the push in flight returns before the cancel
		if elapsed := time.Since(start); elapsed < 6*time.Second || elapsed >= delay {
			t.Fatalf("returned after %v, want at the cancel after 6s and before the storer answers at %v", elapsed, delay)
		}

		// let the storer answer, so the push still in flight can end
		time.Sleep(delay)
		synctest.Wait()
	})
}

type dispatchNode struct {
	ps      *pushsync.PushSync
	storer  *testStorer
	unwraps chan swarm.Chunk
	gsocs   chan *soc.SOC
}

func newDispatchNode(t *testing.T, addr swarm.Address, radius uint8, stampErr error, recorder *streamtest.Recorder, mockOpts ...mock.Option) *dispatchNode {
	t.Helper()

	n := &dispatchNode{
		storer: &testStorer{
			chunksPut:      make(map[string]swarm.Chunk),
			chunksReported: make(map[string]int),
		},
		unwraps: make(chan swarm.Chunk, 8),
		gsocs:   make(chan *soc.SOC, 8),
	}

	validStamp := func(ch swarm.Chunk) (swarm.Chunk, error) {
		if stampErr != nil {
			return nil, stampErr
		}
		return ch, nil
	}

	key, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}

	n.ps = pushsync.New(
		addr, 1, blockHash.Bytes(),
		streamtest.NewRecorderDisconnecter(recorder),
		n.storer,
		func() (uint8, error) { return radius, nil },
		mock.NewTopologyDriver(mockOpts...),
		true,
		func(ch swarm.Chunk) { n.unwraps <- ch },
		func(s *soc.SOC) { n.gsocs <- s },
		validStamp,
		log.Noop,
		accountingmock.NewAccounting(),
		pricermock.NewMockService(fixedPrice, fixedPrice),
		crypto.NewDefaultSigner(key),
		nil,
		stabilmock.NewSubscriber(true),
		0, 0,
	)
	t.Cleanup(func() { n.ps.Close() })

	return n
}

func (n *dispatchNode) deliver(t *testing.T, addr swarm.Address, ch swarm.Chunk) *pb.Receipt {
	t.Helper()

	// the sender is the bitwise complement of the chunk address, the farthest
	// possible address from the chunk, so the receiving node never sees the
	// delivery as forwarded away from the chunk
	sender := ch.Address().Clone().Bytes()
	for i := range sender {
		sender[i] = ^sender[i]
	}
	return n.deliverFrom(t, addr, ch, streamtest.WithBaseAddr(swarm.NewAddress(sender)))
}

// deliverFrom delivers the chunk to the node at addr from the peer that the
// recorder options describe, and returns the receipt.
func (n *dispatchNode) deliverFrom(t *testing.T, addr swarm.Address, ch swarm.Chunk, opts ...streamtest.Option) *pb.Receipt {
	t.Helper()

	recorder := streamtest.New(append([]streamtest.Option{streamtest.WithProtocols(n.ps.Protocol())}, opts...)...)

	stream, err := recorder.NewStream(context.Background(), addr, nil, pushsync.ProtocolName, pushsync.ProtocolVersion, pushsync.StreamName)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()

	stamp, err := ch.Stamp().MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	w, r := protobuf.NewWriterAndReader(stream)
	if err := w.WriteMsg(&pb.Delivery{Address: ch.Address().Bytes(), Data: ch.Data(), Stamp: stamp}); err != nil {
		t.Fatal(err)
	}

	var receipt pb.Receipt
	if err := r.ReadMsg(&receipt); err != nil {
		t.Fatal(err)
	}

	return &receipt
}

func wantDispatches[T any](t *testing.T, c <-chan T, want int) {
	t.Helper()

	for i := range want {
		select {
		case <-c:
		case <-time.After(5 * time.Second):
			t.Fatalf("got %d dispatches, want %d", i, want)
		}
	}

	select {
	case <-c:
		t.Fatalf("got more than %d dispatches", want)
	case <-time.After(100 * time.Millisecond):
	}
}

func dispatchSOC(t *testing.T) swarm.Chunk {
	t.Helper()

	key, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}

	wrapped := testingc.FixtureChunk("7000")
	sch, err := soc.New(make([]byte, swarm.HashSize), wrapped).Sign(crypto.NewDefaultSigner(key))
	if err != nil {
		t.Fatal(err)
	}

	return sch.WithStamp(wrapped.Stamp())
}

// TestHandlerDispatchAfterStamp checks that the handler passes a chunk to the
// PSS and GSOC subscribers only after its stamp is validated and the chunk is
// stored, and only once.
func TestHandlerDispatchAfterStamp(t *testing.T) {
	t.Parallel()

	var (
		errStamp = errors.New("batch not found")
		addr     = swarm.MustParseHexAddress("8000000000000000000000000000000000000000000000000000000000000000")
	)

	t.Run("invalid stamp cac", func(t *testing.T) {
		t.Parallel()

		n := newDispatchNode(t, addr, 0, errStamp, nil)
		receipt := n.deliver(t, addr, testingc.FixtureChunk("7000"))
		if receipt.Err == "" {
			t.Fatal("want receipt error")
		}
		wantDispatches(t, n.unwraps, 0)
		if len(n.storer.chunksPut) != 0 {
			t.Fatal("chunk stored")
		}
	})

	t.Run("invalid stamp soc", func(t *testing.T) {
		t.Parallel()

		n := newDispatchNode(t, addr, 0, errStamp, nil)
		receipt := n.deliver(t, addr, dispatchSOC(t))
		if receipt.Err == "" {
			t.Fatal("want receipt error")
		}
		wantDispatches(t, n.gsocs, 0)
		if len(n.storer.chunksPut) != 0 {
			t.Fatal("chunk stored")
		}
	})

	t.Run("valid stamp cac", func(t *testing.T) {
		t.Parallel()

		n := newDispatchNode(t, addr, 0, nil, nil)
		receipt := n.deliver(t, addr, testingc.FixtureChunk("7000"))
		if receipt.Err != "" {
			t.Fatal(receipt.Err)
		}
		wantDispatches(t, n.unwraps, 1)
		wantDispatches(t, n.gsocs, 0)
	})

	t.Run("valid stamp soc", func(t *testing.T) {
		t.Parallel()

		n := newDispatchNode(t, addr, 0, nil, nil)
		receipt := n.deliver(t, addr, dispatchSOC(t))
		if receipt.Err != "" {
			t.Fatal(receipt.Err)
		}
		wantDispatches(t, n.gsocs, 1)
		wantDispatches(t, n.unwraps, 0)
	})

	t.Run("reserve rejects cac", func(t *testing.T) {
		t.Parallel()

		n := newDispatchNode(t, addr, 0, nil, nil)
		n.storer.putErr = storage.ErrOverwriteNewerChunk
		receipt := n.deliver(t, addr, testingc.FixtureChunk("7000"))
		if receipt.Err == "" {
			t.Fatal("want receipt error")
		}
		wantDispatches(t, n.unwraps, 0)
	})

	t.Run("reserve rejects soc", func(t *testing.T) {
		t.Parallel()

		n := newDispatchNode(t, addr, 0, nil, nil)
		n.storer.putErr = storage.ErrOverwriteNewerChunk
		receipt := n.deliver(t, addr, dispatchSOC(t))
		if receipt.Err == "" {
			t.Fatal("want receipt error")
		}
		wantDispatches(t, n.gsocs, 0)
	})

	forwarderAddr := swarm.MustParseHexAddress("4000000000000000000000000000000000000000000000000000000000000000")

	for _, tc := range []struct {
		name           string
		chunk          func(*testing.T) swarm.Chunk
		storerStampErr error
	}{
		{name: "forwarder cac", chunk: func(*testing.T) swarm.Chunk { return testingc.FixtureChunk("7000") }},
		{name: "forwarder soc", chunk: dispatchSOC},
		{name: "forwarder cac storer rejects", chunk: func(*testing.T) swarm.Chunk { return testingc.FixtureChunk("7000") }, storerStampErr: errStamp},
		{name: "forwarder soc storer rejects", chunk: dispatchSOC, storerStampErr: errStamp},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			storer := newDispatchNode(t, addr, 0, tc.storerStampErr, nil)
			recorder := streamtest.New(streamtest.WithProtocols(storer.ps.Protocol()), streamtest.WithBaseAddr(forwarderAddr))
			forwarder := newDispatchNode(t, forwarderAddr, swarm.MaxPO, nil, recorder, mock.WithClosestPeer(addr))

			ch := tc.chunk(t)
			receipt := forwarder.deliver(t, forwarderAddr, ch)

			wantStorer := 1
			if tc.storerStampErr != nil {
				wantStorer = 0
				if receipt.Err == "" {
					t.Fatal("want receipt error")
				}
			} else if receipt.Err != "" {
				t.Fatal(receipt.Err)
			}

			wantDispatches(t, forwarder.unwraps, 0)
			wantDispatches(t, forwarder.gsocs, 0)
			if len(forwarder.storer.chunksPut) != 0 {
				t.Fatal("chunk stored on forwarder")
			}

			if cac.Valid(ch) {
				wantDispatches(t, storer.unwraps, wantStorer)
			} else {
				wantDispatches(t, storer.gsocs, wantStorer)
			}
		})
	}
}

// TestHandlerRejectsForwardAway checks that a node out of the chunk's AOR
// rejects a delivery from a full node that is closer to the chunk than itself,
// as the peer forwarded the chunk away from it, and that it still forwards
// such a delivery from a light node.
func TestHandlerRejectsForwardAway(t *testing.T) {
	t.Parallel()

	var (
		storerAddr    = swarm.MustParseHexAddress("8000000000000000000000000000000000000000000000000000000000000000")
		forwarderAddr = swarm.MustParseHexAddress("4000000000000000000000000000000000000000000000000000000000000000")
		// closer to the chunk 0x7000… than the forwarder
		senderAddr = swarm.MustParseHexAddress("7100000000000000000000000000000000000000000000000000000000000000")
	)

	for _, tc := range []struct {
		name    string
		light   bool
		wantErr string
		wantFwd float64
	}{
		{name: "full node", wantErr: pushsync.ErrFwdOut.Error(), wantFwd: 1},
		{name: "light node", light: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			storer := newDispatchNode(t, storerAddr, 0, nil, nil)
			recorder := streamtest.New(streamtest.WithProtocols(storer.ps.Protocol()), streamtest.WithBaseAddr(forwarderAddr))
			forwarder := newDispatchNode(t, forwarderAddr, swarm.MaxPO, nil, recorder, mock.WithClosestPeer(storerAddr))

			opts := []streamtest.Option{streamtest.WithBaseAddr(senderAddr)}
			if tc.light {
				opts = append(opts, streamtest.WithLightNode())
			}
			ch := testingc.FixtureChunk("7000")
			receipt := forwarder.deliverFrom(t, forwarderAddr, ch, opts...)

			if receipt.Err != tc.wantErr {
				t.Fatalf("got receipt error %q, want %q", receipt.Err, tc.wantErr)
			}
			if got := forwarder.ps.FwdOutCount(); got != tc.wantFwd {
				t.Fatalf("got %v forward out count, want %v", got, tc.wantFwd)
			}

			_, err := recorder.Records(storerAddr, pushsync.ProtocolName, pushsync.ProtocolVersion, pushsync.StreamName)
			if tc.wantErr != "" {
				if !errors.Is(err, streamtest.ErrRecordsNotFound) {
					t.Fatalf("got %v, want the chunk not forwarded", err)
				}
				if len(storer.storer.chunksPut) != 0 {
					t.Fatal("chunk stored")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			wantDispatches(t, storer.unwraps, 1)
		})
	}
}

// TestForwardLoopRejected builds a forwarding loop, as older nodes create when
// they forward a chunk away from it:
//
//	origin -> A -> B -> C -> A
//
// B forwards away to C, and C, like an older node, does not reject the
// delivery as forwarded away (B is seen as a light node, which skips that
// check). C forwards towards the chunk to A, so A sees a valid hop and must
// reject the copy because it is already forwarding it. The error travels
// back to the origin, and every key is released once the forwards are done.
func TestForwardLoopRejected(t *testing.T) {
	t.Parallel()

	chunk := testingc.FixtureChunk("7000")

	var (
		// distances to the chunk 0x70…: origin 0x70, A 0x20, B 0x10, C 0x30
		origin   = swarm.MustParseHexAddress("0000000000000000000000000000000000000000000000000000000000000000")
		peerA    = swarm.MustParseHexAddress("5000000000000000000000000000000000000000000000000000000000000000")
		peerB    = swarm.MustParseHexAddress("6000000000000000000000000000000000000000000000000000000000000000")
		peerC    = swarm.MustParseHexAddress("4000000000000000000000000000000000000000000000000000000000000000")
		radius   = uint8(8) // keeps the chunk outside every node's neighborhood
		recordA  = streamtest.New(streamtest.WithBaseAddr(peerA))
		recordB  = streamtest.New(streamtest.WithBaseAddr(peerB), streamtest.WithLightNode())
		recordC  = streamtest.New(streamtest.WithBaseAddr(peerC))
		psA, _   = createPushSyncNodeWithRadius(t, peerA, defaultPrices, recordA, nil, defaultSigner(chunk), radius, mock.WithPeers(peerB))
		psB, _   = createPushSyncNodeWithRadius(t, peerB, defaultPrices, recordB, nil, defaultSigner(chunk), radius, mock.WithPeers(peerC))
		psC, _   = createPushSyncNodeWithRadius(t, peerC, defaultPrices, recordC, nil, defaultSigner(chunk), radius, mock.WithPeers(peerA))
		recordO  = streamtest.New(streamtest.WithProtocols(psA.Protocol()), streamtest.WithBaseAddr(origin))
		psOri, _ = createPushSyncNodeWithRadius(t, origin, defaultPrices, recordO, nil, defaultSigner(chunk), radius, mock.WithPeers(peerA))
	)
	recordA.SetProtocols(psB.Protocol())
	recordB.SetProtocols(psC.Protocol())
	recordC.SetProtocols(psA.Protocol())

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, err := psOri.PushChunkToClosest(ctx, chunk); err == nil {
		t.Fatal("expected the push to end with an error")
	}
	if ctx.Err() != nil {
		t.Fatal("the loop was not broken before the timeout")
	}

	// C forwarded the chunk back to A, and A refused it.
	records := recordC.WaitRecords(t, peerA, pushsync.ProtocolName, pushsync.ProtocolVersion, pushsync.StreamName, 1, 5)
	if err := records[0].Err(); !errors.Is(err, pushsync.ErrChunkInflight) {
		t.Fatalf("got error %v, want %v", err, pushsync.ErrChunkInflight)
	}

	for _, n := range []struct {
		name string
		ps   *pushsync.PushSync
		want float64
	}{{"A", psA, 1}, {"B", psB, 0}, {"C", psC, 0}} {
		if got := n.ps.InflightRejectedCount(); got != n.want {
			t.Fatalf("rejections on %s: got %v, want %v", n.name, got, n.want)
		}
		if got := n.ps.FwdOutCount(); got != 0 {
			t.Fatalf("forward out rejections on %s: got %v, want 0", n.name, got)
		}
	}

	// the keys are released once the handlers and their forwards are done
	err := spinlock.Wait(5*time.Second, func() bool {
		return psA.InflightLen() == 0 && psB.InflightLen() == 0 && psC.InflightLen() == 0
	})
	if err != nil {
		t.Fatalf("inflight keys not released: A %d, B %d, C %d", psA.InflightLen(), psB.InflightLen(), psC.InflightLen())
	}
}

// TestForwardInflightKey pushes two copies of a chunk through one forwarder at
// the same time. The forwarder refuses the second copy only when it is the
// same chunk with the same stamp; another stamp or another payload of the same
// SOC must be forwarded too.
//
//	origin -> forwarder -> storer
func TestForwardInflightKey(t *testing.T) {
	t.Parallel()

	key, err := crypto.DecodeSecp256k1PrivateKey(append([]byte{2}, make([]byte, 31)...))
	if err != nil {
		t.Fatal(err)
	}
	stamp := postagetesting.MustNewStamp()
	socA := soctesting.GenerateMockSOCWithKey(t, []byte("first payload"), key).Chunk().WithStamp(stamp)
	socB := soctesting.GenerateMockSOCWithKey(t, []byte("second payload"), key).Chunk().WithStamp(stamp)
	if !socA.Address().Equal(socB.Address()) {
		t.Fatal("want both SOCs at the same address")
	}

	cac := testingc.FixtureChunk("7000")
	cacOtherStamp := swarm.NewChunk(cac.Address(), cac.Data()).WithStamp(postagetesting.MustNewStamp())

	for _, tc := range []struct {
		name           string
		first, second  swarm.Chunk
		wantRejected   float64
		wantDeliveries int32
	}{
		{name: "same chunk and stamp", first: cac, second: cac, wantRejected: 1, wantDeliveries: 1},
		{name: "same chunk with another stamp", first: cac, second: cacOtherStamp, wantRejected: 0, wantDeliveries: 2},
		{name: "same soc address with another payload", first: socA, second: socB, wantRejected: 0, wantDeliveries: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var (
				origin    = swarm.MustParseHexAddress("0000000000000000000000000000000000000000000000000000000000000000")
				forwarder = swarm.MustParseHexAddress("5000000000000000000000000000000000000000000000000000000000000000")
				storer    = swarm.MustParseHexAddress("6000000000000000000000000000000000000000000000000000000000000000")
			)

			// the storer's radius of 0 puts every chunk in its neighborhood; the
			// forwarder's radius keeps every chunk out of its own.
			psStorer, _ := createPushSyncNodeWithRadius(t, storer, defaultPrices, nil, nil, defaultSigner(tc.first), 0, mock.WithClosestPeerErr(topology.ErrWantSelf))
			arrivals, release, storerProtocol := gateProtocol(psStorer.Protocol(), 2)
			t.Cleanup(release)

			forwarderRecorder := streamtest.New(streamtest.WithProtocols(storerProtocol), streamtest.WithBaseAddr(forwarder))
			psForwarder, _ := createPushSyncNodeWithRadius(t, forwarder, defaultPrices, forwarderRecorder, nil, defaultSigner(tc.first), swarm.MaxPO, mock.WithPeers(storer))

			originRecorder := streamtest.New(streamtest.WithProtocols(psForwarder.Protocol()), streamtest.WithBaseAddr(origin))
			psOrigin, _ := createPushSyncNodeWithRadius(t, origin, defaultPrices, originRecorder, nil, defaultSigner(tc.first), 0, mock.WithPeers(forwarder))

			var wg sync.WaitGroup
			errs := make([]error, 2)
			for i, ch := range []swarm.Chunk{tc.first, tc.second} {
				wg.Go(func() {
					_, errs[i] = psOrigin.PushChunkToClosest(context.Background(), ch)
				})
			}

			// the gate opens by itself once both copies reach the storer; when
			// one is refused, open it after the refusal has been counted.
			err := spinlock.Wait(5*time.Second, func() bool {
				return arrivals.Load() >= tc.wantDeliveries && psForwarder.InflightRejectedCount() >= tc.wantRejected
			})
			release()
			wg.Wait()
			if err != nil {
				t.Fatalf("timed out: %d deliveries, %v rejections", arrivals.Load(), psForwarder.InflightRejectedCount())
			}

			if got := psForwarder.InflightRejectedCount(); got != tc.wantRejected {
				t.Fatalf("rejections: got %v, want %v", got, tc.wantRejected)
			}
			if got := arrivals.Load(); got != tc.wantDeliveries {
				t.Fatalf("deliveries to the storer: got %d, want %d", got, tc.wantDeliveries)
			}
			if tc.wantRejected == 0 {
				for i, err := range errs {
					if err != nil {
						t.Fatalf("push %d: %v", i, err)
					}
				}
			}
		})
	}
}

// gateProtocol holds every incoming stream of spec until n streams have
// arrived or release is called, so that the pushes upstream stay in flight
// together. It returns the number of streams that arrived.
func gateProtocol(spec p2p.ProtocolSpec, n int32) (*atomic.Int32, func(), p2p.ProtocolSpec) {
	var (
		arrivals atomic.Int32
		once     sync.Once
		open     = make(chan struct{})
		release  = func() { once.Do(func() { close(open) }) }
		streams  = make([]p2p.StreamSpec, len(spec.StreamSpecs))
	)
	for i, s := range spec.StreamSpecs {
		handler := s.Handler
		s.Handler = func(ctx context.Context, p p2p.Peer, stream p2p.Stream) error {
			if arrivals.Add(1) == n {
				release()
			}
			<-open
			return handler(ctx, p, stream)
		}
		streams[i] = s
	}
	spec.StreamSpecs = streams
	return &arrivals, release, spec
}
