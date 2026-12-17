// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package libp2p_test

import (
	"bytes"
	"context"
	"net"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/addressbook"
	"github.com/ethersphere/bee/v2/pkg/bzz"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/p2p"
	"github.com/ethersphere/bee/v2/pkg/p2p/libp2p"
	"github.com/ethersphere/bee/v2/pkg/p2p/libp2p/internal/handshake"
	"github.com/ethersphere/bee/v2/pkg/p2p/libp2p/internal/handshake/mock"
	"github.com/ethersphere/bee/v2/pkg/p2p/libp2p/internal/handshake/pb"
	"github.com/ethersphere/bee/v2/pkg/p2p/protobuf"
	statestore "github.com/ethersphere/bee/v2/pkg/statestore/mock"
	libp2pm "github.com/libp2p/go-libp2p"
	libp2ppeer "github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/protocol"
	ma "github.com/multiformats/go-multiaddr"
)

// TestHandleObservedUnixUnderlayWithStaticResolver checks that an inbound
// handshake whose Syn carries "/unix//a/b/c" as the observed underlay does
// not panic when the node runs with a static NAT address resolver.
func TestHandleObservedUnixUnderlayWithStaticResolver(t *testing.T) {
	t.Parallel()

	const networkID = 1

	resolver, err := libp2p.NewStaticAddressResolver(":30123", net.LookupIP)
	if err != nil {
		t.Fatal(err)
	}

	key, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, 32)
	overlay, err := crypto.NewOverlayAddress(key.PublicKey, networkID, nonce)
	if err != nil {
		t.Fatal(err)
	}
	peerID, err := libp2ppeer.Decode("16Uiu2HAkx8ULY8cTXhdVAcMmLcH9AsTKz6uBQ7DPLKRjMLgBVYkA")
	if err != nil {
		t.Fatal(err)
	}

	svc, err := handshake.New(crypto.NewDefaultSigner(key), resolver, overlay, networkID, true, nonce, nil, "", addressbook.New(statestore.NewStateStore()), peerID, nil, log.Noop)
	if err != nil {
		t.Fatal(err)
	}

	observed, err := ma.NewMultiaddr("/unix//a/b/c")
	if err != nil {
		t.Fatal(err)
	}
	observedBinary, err := bzz.SerializeUnderlays([]ma.Multiaddr{observed})
	if err != nil {
		t.Fatal(err)
	}

	var buffer1, buffer2 bytes.Buffer
	stream := mock.NewStream(&buffer1, &buffer2)
	if err := protobuf.NewWriter(mock.NewStream(&buffer2, &buffer1)).WriteMsg(&pb.Syn{ObservedUnderlay: observedBinary}); err != nil {
		t.Fatal(err)
	}

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("handle panicked on observed underlay %s: %v", observed, r)
		}
	}()

	// The handshake is expected to fail (no Ack follows the Syn); only a
	// panic is a test failure.
	_, _ = svc.Handle(context.Background(), stream, []ma.Multiaddr{observed})
}

// TestHandshakeObservedUnixUnderlayFromRemotePeer sends a Syn carrying
// "/unix//a/b/c" as the observed underlay from a plain libp2p host to a node
// that runs with a static NAT address. libp2p does not recover panics in
// stream handlers, so a panic in the handshake crashes the test binary.
func TestHandshakeObservedUnixUnderlayFromRemotePeer(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	s, _ := newService(t, 1, libp2pServiceOpts{libp2pOpts: libp2p.Options{
		NATAddr: ":30123",
	}})

	// Dial the listen address directly: the advertised one carries the NAT port.
	info := libp2ppeer.AddrInfo{ID: s.Host().ID(), Addrs: s.Host().Addrs()}

	// Listen so identify fills the node's peerstore; without addresses the
	// node waits peerstoreWaitAddrsTimeout before handling the handshake.
	h, err := libp2pm.New(libp2pm.ListenAddrStrings("/ip4/127.0.0.1/tcp/0"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })

	if err := h.Connect(ctx, info); err != nil {
		t.Fatal(err)
	}

	id := protocol.ID(p2p.NewSwarmStreamName(handshake.ProtocolName, handshake.ProtocolVersion, handshake.StreamName))
	stream, err := h.NewStream(ctx, info.ID, id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stream.Reset() }()

	observed, err := ma.NewMultiaddr("/unix//a/b/c")
	if err != nil {
		t.Fatal(err)
	}
	observedBinary, err := bzz.SerializeUnderlays([]ma.Multiaddr{observed})
	if err != nil {
		t.Fatal(err)
	}
	if err := protobuf.NewWriter(stream).WriteMsg(&pb.Syn{ObservedUnderlay: observedBinary}); err != nil {
		t.Fatal(err)
	}

	// Wait for the node to answer or reset the stream, so the handshake
	// handler has processed the Syn before the test ends.
	deadline, _ := ctx.Deadline()
	if err := stream.SetReadDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	_, _ = stream.Read(make([]byte, 1))
}
