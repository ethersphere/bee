// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pushsync_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	accountingmock "github.com/ethersphere/bee/v2/pkg/accounting/mock"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/p2p"
	"github.com/ethersphere/bee/v2/pkg/p2p/streamtest"
	pricermock "github.com/ethersphere/bee/v2/pkg/pricer/mock"
	"github.com/ethersphere/bee/v2/pkg/pushsync"
	"github.com/ethersphere/bee/v2/pkg/soc"
	stabilmock "github.com/ethersphere/bee/v2/pkg/stabilization/mock"
	testingc "github.com/ethersphere/bee/v2/pkg/storage/testing"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/topology"
	"github.com/ethersphere/bee/v2/pkg/topology/mock"
)

// forwardRadius is the storage radius of the origin of a forwardNet.
const forwardRadius = 2

// forwardNet is an origin whose only peer is a forwarder that pushes the
// chunk in parallel to two storers. One storer is inside the neighborhood of
// the chunk. The other is outside of it and stores the chunk because its own
// storage radius is lower, so its receipt is shallow for the origin.
type forwardNet struct {
	chunk         swarm.Chunk
	origin        *pushsync.PushSync
	forwarder     *pushsync.PushSync
	forwarderAddr swarm.Address
	inside        swarm.Address
	outside       swarm.Address
	handlers      map[string]p2p.ProtocolSpec // of the two storers
}

// storerKey returns a signer and its overlay, for an overlay that ok accepts.
func storerKey(t *testing.T, ok func(overlay swarm.Address) bool) (crypto.Signer, swarm.Address) {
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
		if ok(overlay) {
			return signer, overlay
		}
	}
}

// newForwardNet makes the nodes. The forwarder has the given storage radius.
func newForwardNet(t *testing.T, forwarderRadius uint8) *forwardNet {
	t.Helper()

	n := &forwardNet{handlers: make(map[string]p2p.ProtocolSpec)}

	insideSigner, inside := storerKey(t, func(swarm.Address) bool { return true })
	n.chunk = testingc.GenerateValidRandomChunkAt(t, inside, forwardRadius)
	outsideSigner, outside := storerKey(t, func(overlay swarm.Address) bool {
		return swarm.Proximity(overlay.Bytes(), n.chunk.Address().Bytes()) == forwardRadius-1
	})
	n.inside, n.outside = inside, outside

	insideNode, _ := createPushSyncNodeWithRadius(t, inside, defaultPrices, nil, nil, insideSigner, forwardRadius, mock.WithClosestPeerErr(topology.ErrWantSelf))
	outsideNode, _ := createPushSyncNodeWithRadius(t, outside, defaultPrices, nil, nil, outsideSigner, forwardRadius-1, mock.WithClosestPeerErr(topology.ErrWantSelf))
	n.handlers[inside.String()] = insideNode.Protocol()
	n.handlers[outside.String()] = outsideNode.Protocol()

	// the forwarder and the origin are at PO 0 to the chunk
	n.forwarderAddr = flipBits(n.chunk.Address(), 0)
	originAddr := flipBits(n.chunk.Address(), 0, 255)

	forwarderRecorder := streamtest.New(streamtest.WithPeerProtocols(n.handlers), streamtest.WithBaseAddr(n.forwarderAddr))
	n.forwarder = pushsync.New(
		n.forwarderAddr, 1, blockHash.Bytes(),
		streamtest.NewRecorderDisconnecter(forwarderRecorder),
		&testStorer{chunksPut: make(map[string]swarm.Chunk), chunksReported: make(map[string]int)},
		func() (uint8, error) { return forwarderRadius, nil },
		mock.NewTopologyDriver(mock.WithPeers(inside, outside)), true,
		func(swarm.Chunk) {}, func(*soc.SOC) {},
		func(ch swarm.Chunk) (swarm.Chunk, error) { return ch, nil },
		log.Noop, accountingmock.NewAccounting(),
		pricermock.NewMockService(defaultPrices.price, defaultPrices.peerPrice),
		nil, nil, stabilmock.NewSubscriber(true),
	)
	t.Cleanup(func() { n.forwarder.Close() })

	recorder := streamtest.New(streamtest.WithProtocols(n.forwarder.Protocol()), streamtest.WithBaseAddr(originAddr))
	n.origin, _ = createPushSyncNodeWithRadius(t, originAddr, defaultPrices, recorder, nil, nil, forwardRadius, mock.WithPeers(n.forwarderAddr))

	return n
}

// answer makes the storer handle a push after d. With reset it resets the
// stream after d instead.
func (n *forwardNet) answer(storer swarm.Address, d time.Duration, reset bool) {
	spec := n.handlers[storer.String()]
	handler := spec.StreamSpecs[0].Handler
	spec.StreamSpecs = []p2p.StreamSpec{spec.StreamSpecs[0]}
	spec.StreamSpecs[0].Handler = func(ctx context.Context, p p2p.Peer, s p2p.Stream) error {
		time.Sleep(d)
		if reset {
			return s.Reset()
		}
		return handler(ctx, p, s)
	}
	n.handlers[storer.String()] = spec
}

// relay replaces the storer outside the neighborhood by a node with the
// radius of the origin: it forwards the chunk to the storer inside and passes
// that receipt back.
func (n *forwardNet) relay(t *testing.T) {
	t.Helper()

	recorder := streamtest.New(streamtest.WithProtocols(n.handlers[n.inside.String()]), streamtest.WithBaseAddr(n.outside))
	node, _ := createPushSyncNodeWithRadius(t, n.outside, defaultPrices, recorder, nil, nil, forwardRadius, mock.WithPeers(n.inside))
	n.handlers[n.outside.String()] = node.Protocol()
}

// TestForwarderReceipt checks which receipt a forwarder passes back to the
// origin after parallel pushes, and when. The receipt of the storer inside
// the neighborhood is valid for the origin, the other one is shallow.
func TestForwarderReceipt(t *testing.T) {
	t.Parallel()

	const delay = 100 * time.Millisecond

	for _, tc := range []struct {
		name            string
		forwarderRadius uint8
		relay           bool          // the peer outside forwards to the storer inside
		insideAfter     time.Duration // the storer inside answers the forwarder after this time
		insideReset     bool          // or resets the stream
		outsideAfter    time.Duration
		wantErr         error         // of the origin
		wantAfter       time.Duration // the origin gets the receipt after this time
		wantHeld        string        // result in the metric of the held receipts
	}{
		{
			name:            "deeper receipt comes second",
			forwarderRadius: forwardRadius,
			insideAfter:     delay,
			wantAfter:       delay,
			wantHeld:        "deeper",
		},
		{
			name:            "deeper receipt comes first",
			forwarderRadius: forwardRadius,
			outsideAfter:    delay,
		},
		{
			name:            "deeper push ends with an error",
			forwarderRadius: forwardRadius,
			insideAfter:     delay,
			insideReset:     true,
			wantErr:         pushsync.ErrShallowReceipt,
			wantAfter:       delay,
			wantHeld:        "same",
		},
		{
			name:            "deeper push has no result in time",
			forwarderRadius: forwardRadius,
			insideAfter:     2 * pushsync.DeeperReceiptWait,
			wantErr:         pushsync.ErrShallowReceipt,
			wantAfter:       pushsync.DeeperReceiptWait,
			wantHeld:        "timeout",
		},
		{
			// by its own radius the forwarder sees both storers inside
			// the neighborhood
			name:            "receipt not below the radius of the forwarder",
			forwarderRadius: forwardRadius - 1,
			insideAfter:     delay,
			wantErr:         pushsync.ErrShallowReceipt,
		},
		{
			// the receipt is ranked by its signer, not by the peer that
			// passed it back
			name:            "receipt of the storer inside from the peer outside",
			forwarderRadius: forwardRadius,
			relay:           true,
			insideAfter:     delay,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				n := newForwardNet(t, tc.forwarderRadius)
				if tc.relay {
					// before the delay, which is for the push of the forwarder only
					n.relay(t)
				}
				n.answer(n.inside, tc.insideAfter, tc.insideReset)
				n.answer(n.outside, tc.outsideAfter, false)

				start := time.Now()
				_, err := n.origin.PushChunkToClosest(context.Background(), n.chunk)
				if !errors.Is(err, tc.wantErr) {
					t.Errorf("origin: got %v, want %v", err, tc.wantErr)
				}
				if elapsed := time.Since(start); elapsed != tc.wantAfter {
					t.Errorf("origin got the receipt after %v, want after %v", elapsed, tc.wantAfter)
				}

				// a shallow receipt starts a pause of the first hop
				view := n.origin.FirstHops().View(forwardRadius, n.chunk.Address())
				if paused := swarm.ContainsAddress(view.Paused, n.forwarderAddr); paused != (tc.wantErr != nil) {
					t.Errorf("forwarder in a pause as a first hop: got %v, want %v", paused, tc.wantErr != nil)
				}

				for _, result := range []string{"deeper", "same", "timeout"} {
					want := uint64(0)
					if result == tc.wantHeld {
						want = 1
					}
					if got := n.forwarder.HeldReceipts(result); got != want {
						t.Errorf("receipts held back with the result %q: got %d, want %d", result, got, want)
					}
				}

				// the bubble ends only after the pushes still in flight
				time.Sleep(2 * pushsync.DeeperReceiptWait)
				synctest.Wait()
			})
		})
	}
}
