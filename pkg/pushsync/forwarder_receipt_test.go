// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pushsync_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	accountingmock "github.com/ethersphere/bee/v2/pkg/accounting/mock"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/p2p"
	"github.com/ethersphere/bee/v2/pkg/p2p/protobuf"
	"github.com/ethersphere/bee/v2/pkg/p2p/streamtest"
	pricermock "github.com/ethersphere/bee/v2/pkg/pricer/mock"
	"github.com/ethersphere/bee/v2/pkg/pushsync"
	"github.com/ethersphere/bee/v2/pkg/pushsync/pb"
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
// storage radius is lower.
type forwardNet struct {
	t          *testing.T
	chunk      swarm.Chunk
	origin     *pushsync.PushSync
	originAddr swarm.Address
	forwarder  swarm.Address
	inside     swarm.Address // storer inside the neighborhood of the chunk
	outside    swarm.Address // storer outside of it, with a lower radius
	handlers   map[string]p2p.ProtocolSpec
	recorder   *streamtest.Recorder    // streams of the origin
	accounting *accountingmock.Service // accounting of the forwarder
	names      map[string]string       // storer names for messages
	fwdNode    *pushsync.PushSync      // the forwarder, for its metrics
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

	n := &forwardNet{
		t:          t,
		handlers:   make(map[string]p2p.ProtocolSpec),
		accounting: accountingmock.NewAccounting(),
	}

	// the storer inside shares more than forwardRadius bits with the chunk,
	// the storer outside forwardRadius-1 bits, which is its own radius
	insideSigner, inside := storerKey(t, func(swarm.Address) bool { return true })
	n.chunk = testingc.GenerateValidRandomChunkAt(t, inside, forwardRadius)
	outsideSigner, outside := storerKey(t, func(overlay swarm.Address) bool {
		return swarm.Proximity(overlay.Bytes(), n.chunk.Address().Bytes()) == forwardRadius-1
	})
	n.inside, n.outside = inside, outside
	n.names = map[string]string{
		inside.ByteString():  "the storer inside the neighborhood",
		outside.ByteString(): "the storer outside the neighborhood",
	}

	insideNode, _ := createPushSyncNodeWithRadius(t, inside, defaultPrices, nil, nil, insideSigner, forwardRadius, mock.WithClosestPeerErr(topology.ErrWantSelf))
	outsideNode, _ := createPushSyncNodeWithRadius(t, outside, defaultPrices, nil, nil, outsideSigner, forwardRadius-1, mock.WithClosestPeerErr(topology.ErrWantSelf))
	n.handlers[inside.String()] = insideNode.Protocol()
	n.handlers[outside.String()] = outsideNode.Protocol()

	// the forwarder and the origin are at PO 0 to the chunk
	n.forwarder = flipBits(n.chunk.Address(), 0)
	n.originAddr = flipBits(n.chunk.Address(), 0, 255)

	forwarderRecorder := streamtest.New(streamtest.WithPeerProtocols(n.handlers), streamtest.WithBaseAddr(n.forwarder))
	forwarderNode := pushsync.New(
		n.forwarder, 1, blockHash.Bytes(),
		streamtest.NewRecorderDisconnecter(forwarderRecorder),
		&testStorer{chunksPut: make(map[string]swarm.Chunk), chunksReported: make(map[string]int)},
		func() (uint8, error) { return forwarderRadius, nil },
		mock.NewTopologyDriver(mock.WithPeers(inside, outside)), true,
		func(swarm.Chunk) {}, func(*soc.SOC) {},
		func(ch swarm.Chunk) (swarm.Chunk, error) { return ch, nil },
		log.Noop, n.accounting,
		pricermock.NewMockService(defaultPrices.price, defaultPrices.peerPrice),
		nil, nil, stabilmock.NewSubscriber(true),
	)
	t.Cleanup(func() { forwarderNode.Close() })

	n.recorder = streamtest.New(streamtest.WithProtocols(forwarderNode.Protocol()), streamtest.WithBaseAddr(n.originAddr))
	n.origin, _ = createPushSyncNodeWithRadius(t, n.originAddr, defaultPrices, n.recorder, nil, nil, forwardRadius, mock.WithPeers(n.forwarder))
	n.fwdNode = forwarderNode

	return n
}

// before makes the storer run f before it handles the push.
func (n *forwardNet) before(storer swarm.Address, f func()) {
	spec := n.handlers[storer.String()]
	handler := spec.StreamSpecs[0].Handler
	spec.StreamSpecs = []p2p.StreamSpec{spec.StreamSpecs[0]}
	spec.StreamSpecs[0].Handler = func(ctx context.Context, p p2p.Peer, s p2p.Stream) error {
		f()
		return handler(ctx, p, s)
	}
	n.handlers[storer.String()] = spec
}

// outsideForwards replaces the storer outside the neighborhood by a node with
// the radius of the origin. That node does not store the chunk: it forwards
// it to the storer inside, which answers it at once, and passes that receipt
// back.
func (n *forwardNet) outsideForwards() {
	n.t.Helper()

	recorder := streamtest.New(streamtest.WithProtocols(n.handlers[n.inside.String()]), streamtest.WithBaseAddr(n.outside))
	node, _ := createPushSyncNodeWithRadius(n.t, n.outside, defaultPrices, recorder, nil, nil, forwardRadius, mock.WithPeers(n.inside))
	n.handlers[n.outside.String()] = node.Protocol()
}

// failsAfter makes the push to the storer end with an error after d.
func (n *forwardNet) failsAfter(storer swarm.Address, d time.Duration) {
	spec := n.handlers[storer.String()]
	spec.StreamSpecs = []p2p.StreamSpec{spec.StreamSpecs[0]}
	spec.StreamSpecs[0].Handler = func(_ context.Context, _ p2p.Peer, s p2p.Stream) error {
		time.Sleep(d)
		return s.Reset()
	}
	n.handlers[storer.String()] = spec
}

// push pushes the chunk from the origin and returns the time the push took
// and the error of the origin.
func (n *forwardNet) push() (time.Duration, error) {
	start := time.Now()
	_, err := n.origin.PushChunkToClosest(context.Background(), n.chunk)
	return time.Since(start), err
}

// wantPassedOn checks which storer signed the receipt that the forwarder
// wrote back to the origin.
func (n *forwardNet) wantPassedOn(want swarm.Address) {
	n.t.Helper()

	recs, err := n.recorder.Records(n.forwarder, pushsync.ProtocolName, pushsync.ProtocolVersion, pushsync.StreamName)
	if err != nil {
		n.t.Fatal(err)
	}
	if len(recs) != 1 {
		n.t.Fatalf("got %d pushes to the forwarder, want 1", len(recs))
	}
	messages, err := protobuf.ReadMessages(bytes.NewReader(recs[0].Out()), func() protobuf.Message { return new(pb.Receipt) })
	if err != nil {
		n.t.Fatal(err)
	}
	if len(messages) != 1 {
		n.t.Fatalf("forwarder wrote %d messages back, want 1 receipt", len(messages))
	}
	receipt := messages[0].(*pb.Receipt)

	pub, err := crypto.Recover(receipt.Signature, receipt.Address)
	if err != nil {
		n.t.Fatal(err)
	}
	signedBy, err := crypto.NewOverlayAddress(*pub, 1, receipt.Nonce)
	if err != nil {
		n.t.Fatal(err)
	}
	if !signedBy.Equal(want) {
		n.t.Errorf("forwarder passed on the receipt of %s (PO %d to the chunk, storage radius %d), want the receipt of %s",
			n.names[signedBy.ByteString()], swarm.Proximity(signedBy.Bytes(), receipt.Address), receipt.StorageRadius, n.names[want.ByteString()])
	}
}

// wantFirstHop checks what the first-hop memory of the origin holds about
// the forwarder: a valid record and one valid result, or a pause and one
// shallow result.
func (n *forwardNet) wantFirstHop(valid bool) {
	n.t.Helper()

	view := n.origin.FirstHops().View(forwardRadius, n.chunk.Address())
	isValid, isPaused := swarm.ContainsAddress(view.Valid, n.forwarder), swarm.ContainsAddress(view.Paused, n.forwarder)
	if isValid != valid || isPaused == valid {
		n.t.Errorf("first-hop memory of the origin: forwarder valid %v, in a pause %v; want valid %v, in a pause %v", isValid, isPaused, valid, !valid)
	}

	wantValid, wantShallow := 1.0, 0.0
	if !valid {
		wantValid, wantShallow = 0, 1
	}
	gotValid, gotShallow := n.origin.FirstHopCount("unknown", "valid"), n.origin.FirstHopCount("unknown", "shallow")
	if gotValid != wantValid || gotShallow != wantShallow {
		n.t.Errorf("first-hop results of the origin: valid %v, shallow %v; want valid %v, shallow %v", gotValid, gotShallow, wantValid, wantShallow)
	}
}

// wantHeld checks the metric of the receipts that the forwarder held back:
// one receipt with the given result, held for the given time, or none when
// the result is empty.
func (n *forwardNet) wantHeld(result string, held time.Duration) {
	n.t.Helper()

	for _, r := range []string{"deeper", "same", "timeout"} {
		wantCount, wantSeconds := uint64(0), float64(0)
		if r == result {
			wantCount, wantSeconds = 1, held.Seconds()
		}
		if count, seconds := n.fwdNode.HeldReceipts(r); count != wantCount || seconds != wantSeconds {
			n.t.Errorf("forwarder held %d receipts back with the result %q for %v s, want %d for %v s", count, r, seconds, wantCount, wantSeconds)
		}
	}
}

// wantBalances checks the accounting of the forwarder: it is paid once by the
// origin, and it pays each storer whose receipt arrived, also the one whose
// receipt it did not pass on. insidePaid is false when the push to the storer
// inside ended with an error.
func (n *forwardNet) wantBalances(insidePaid bool) {
	n.t.Helper()

	want := map[string]int64{
		n.originAddr.ByteString(): int64(fixedPrice),
		n.inside.ByteString():     -int64(fixedPrice),
		n.outside.ByteString():    -int64(fixedPrice),
	}
	if !insidePaid {
		want[n.inside.ByteString()] = 0
	}
	for _, peer := range []swarm.Address{n.originAddr, n.inside, n.outside} {
		balance, err := n.accounting.Balance(peer)
		if err != nil {
			n.t.Fatal(err)
		}
		if got := balance.Int64(); got != want[peer.ByteString()] {
			name := n.names[peer.ByteString()]
			if name == "" {
				name = "the origin"
			}
			n.t.Errorf("balance of the forwarder with %s: got %d, want %d", name, got, want[peer.ByteString()])
		}
	}
}

// TestForwarderPassesOnDeepestReceipt checks which receipt a forwarder passes
// back after parallel pushes. It pushes the chunk to a storer inside the
// neighborhood of the chunk and to a node outside of it that stores the chunk
// because of its lower storage radius, and the node outside answers first.
// The forwarder must pass on the receipt of the storer inside, so that the
// origin does not get a shallow receipt for a chunk that is stored inside its
// neighborhood.
func TestForwarderPassesOnDeepestReceipt(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		n := newForwardNet(t, forwardRadius)

		release := make(chan struct{})
		n.before(n.inside, func() { <-release })

		var (
			err  error
			done = make(chan struct{})
		)
		go func() {
			defer close(done)
			_, err = n.push()
		}()

		// the storer outside has answered, the storer inside has not
		synctest.Wait()
		close(release)
		<-done
		synctest.Wait()

		n.wantPassedOn(n.inside)
		if err != nil {
			t.Errorf("origin: got %v, want a valid receipt", err)
		}
		n.wantFirstHop(true)
		n.wantBalances(true)
		// the storer inside answered at the time of the first receipt
		n.wantHeld("deeper", 0)
	})
}

// TestForwarderValidReceiptNoHold checks that a forwarder does not hold a
// receipt back when the storer of that receipt is not below the storage
// radius of the forwarder itself, also while a push to a deeper peer is in
// flight. The forwarder has a lower radius than the origin: by its own radius
// it sees both storers inside the neighborhood of the chunk. The storer
// outside answers first and the forwarder passes its receipt on at once, so
// the origin gets a shallow receipt for a chunk that is also stored inside its
// neighborhood.
func TestForwarderValidReceiptNoHold(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		n := newForwardNet(t, forwardRadius-1)
		n.before(n.inside, func() { time.Sleep(2 * pushsync.DeeperReceiptWait) })

		elapsed, err := n.push()
		if !errors.Is(err, pushsync.ErrShallowReceipt) {
			t.Errorf("origin: got %v, want %v", err, pushsync.ErrShallowReceipt)
		}
		if elapsed != 0 {
			t.Errorf("origin got the receipt after %v, want at once", elapsed)
		}
		n.wantPassedOn(n.outside)
		n.wantFirstHop(false)
		n.wantHeld("", 0)

		// the push to the storer inside ends after the forwarder has
		// answered; the forwarder still pays for it
		time.Sleep(2 * pushsync.DeeperReceiptWait)
		synctest.Wait()
		n.wantBalances(true)
	})
}

// TestForwarderDeeperReceiptWait checks that a forwarder does not hold a
// receipt back for longer than DeeperReceiptWait: when the push to the deeper
// peer has no result by then, it passes on the receipt it has.
func TestForwarderDeeperReceiptWait(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		n := newForwardNet(t, forwardRadius)
		n.before(n.inside, func() { time.Sleep(2 * pushsync.DeeperReceiptWait) })

		elapsed, err := n.push()
		if !errors.Is(err, pushsync.ErrShallowReceipt) {
			t.Errorf("origin: got %v, want %v", err, pushsync.ErrShallowReceipt)
		}
		if elapsed != pushsync.DeeperReceiptWait {
			t.Errorf("origin got the receipt after %v, want after the wait of %v", elapsed, pushsync.DeeperReceiptWait)
		}
		n.wantPassedOn(n.outside)
		n.wantFirstHop(false)
		n.wantHeld("timeout", pushsync.DeeperReceiptWait)

		// the push to the storer inside ends after the forwarder has
		// answered; the forwarder still pays for it
		time.Sleep(2 * pushsync.DeeperReceiptWait)
		synctest.Wait()
		n.wantBalances(true)
	})
}

// TestForwarderDeeperPushError checks that a forwarder that holds a receipt
// back passes it on as soon as the push to the deeper peer ends with an
// error.
func TestForwarderDeeperPushError(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const errorAfter = 100 * time.Millisecond

		n := newForwardNet(t, forwardRadius)
		n.failsAfter(n.inside, errorAfter)

		elapsed, err := n.push()
		if !errors.Is(err, pushsync.ErrShallowReceipt) {
			t.Errorf("origin: got %v, want %v", err, pushsync.ErrShallowReceipt)
		}
		if elapsed != errorAfter {
			t.Errorf("origin got the receipt after %v, want at the error of the deeper push after %v", elapsed, errorAfter)
		}
		n.wantPassedOn(n.outside)
		n.wantFirstHop(false)
		n.wantHeld("same", errorAfter)

		// the push that ended with an error is not paid for
		time.Sleep(errorAfter)
		synctest.Wait()
		n.wantBalances(false)
	})
}

// TestForwarderDeepestReceiptFirst checks that a forwarder passes a receipt
// on at once when no push to a deeper peer is in flight: it does not wait
// for the push to the peer outside the neighborhood.
func TestForwarderDeepestReceiptFirst(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		n := newForwardNet(t, forwardRadius)

		release := make(chan struct{})
		n.before(n.outside, func() { <-release })

		elapsed, err := n.push()
		if err != nil {
			t.Errorf("origin: got %v, want a valid receipt", err)
		}
		if elapsed != 0 {
			t.Errorf("origin got the receipt after %v, want at once", elapsed)
		}
		n.wantPassedOn(n.inside)
		n.wantFirstHop(true)

		close(release)
		synctest.Wait()
		n.wantBalances(true)
		n.wantHeld("", 0)
	})
}

// TestForwarderRanksReceiptBySigner checks that a forwarder compares the
// storer that signed a receipt with the pushes in flight, not the peer that
// passed the receipt back. The peer outside the neighborhood forwards the
// chunk to the storer inside and answers first: no push in flight can bring
// a deeper receipt, so the forwarder passes the receipt on at once.
func TestForwarderRanksReceiptBySigner(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		n := newForwardNet(t, forwardRadius)
		n.outsideForwards()

		// the push of the forwarder itself to the storer inside gets no answer
		release := make(chan struct{})
		n.before(n.inside, func() { <-release })

		elapsed, err := n.push()
		if err != nil {
			t.Errorf("origin: got %v, want a valid receipt", err)
		}
		if elapsed != 0 {
			t.Errorf("origin got the receipt after %v, want at once", elapsed)
		}
		n.wantPassedOn(n.inside)
		n.wantFirstHop(true)

		close(release)
		synctest.Wait()
		n.wantBalances(true)
		n.wantHeld("", 0)
	})
}

// TestForwarderShallowReceiptNoHold checks that a forwarder does not hold a
// receipt below its radius back when no push to a deeper peer is in flight.
// The push to the storer inside has ended with an error before the storer
// outside answers, so the forwarder passes that receipt on at once.
func TestForwarderShallowReceiptNoHold(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		n := newForwardNet(t, forwardRadius)
		n.failsAfter(n.inside, 0)
		n.before(n.outside, func() { time.Sleep(100 * time.Millisecond) })

		if _, err := n.push(); !errors.Is(err, pushsync.ErrShallowReceipt) {
			t.Errorf("origin: got %v, want %v", err, pushsync.ErrShallowReceipt)
		}
		n.wantPassedOn(n.outside)
		n.wantHeld("", 0)
	})
}
