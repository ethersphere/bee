// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package libp2p_test

import (
	"context"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/p2p"
	"github.com/ethersphere/bee/v2/pkg/p2p/libp2p"
)

// TestInboundStreamsPerPeerLimit guards against one peer holding open the
// whole node-wide inbound stream budget, starving every other peer.
func TestInboundStreamsPerPeerLimit(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	s1, overlay1 := newService(t, 1, libp2pServiceOpts{libp2pOpts: libp2p.Options{
		FullNode: true,
	}})
	s2, _ := newService(t, 1, libp2pServiceOpts{})

	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	if err := s1.AddProtocol(newTestProtocol(func(ctx context.Context, _ p2p.Peer, _ p2p.Stream) error {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil
	})); err != nil {
		t.Fatal(err)
	}

	if _, err := s2.Connect(ctx, serviceUnderlayAddress(t, s1)); err != nil {
		t.Fatal(err)
	}

	const attempts = libp2p.IncomingStreamCountPerPeerLimit + 100

	opened := 0
	for range attempts {
		stream, err := s2.NewStream(ctx, overlay1, nil, testProtocolName, testProtocolVersion, testStreamName)
		if err != nil {
			continue
		}
		opened++
		t.Cleanup(func() { _ = stream.Reset() })
	}

	t.Logf("opened %d of %d streams", opened, attempts)
	if opened != libp2p.IncomingStreamCountPerPeerLimit {
		t.Fatalf("peer held %d inbound streams open, want %d", opened, libp2p.IncomingStreamCountPerPeerLimit)
	}
}

// TestInboundStreamsSystemLimit checks that the node-wide inbound stream limit
// still holds across peers: once enough peers hold their per-peer share, no
// further stream is admitted.
func TestInboundStreamsSystemLimit(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	s1, overlay1 := newService(t, 1, libp2pServiceOpts{libp2pOpts: libp2p.Options{
		FullNode: true,
	}})

	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	if err := s1.AddProtocol(newTestProtocol(func(ctx context.Context, _ p2p.Peer, _ p2p.Stream) error {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil
	})); err != nil {
		t.Fatal(err)
	}

	peers := (libp2p.IncomingStreamCountLimit + libp2p.IncomingStreamCountPerPeerLimit - 1) / libp2p.IncomingStreamCountPerPeerLimit

	opened := 0
	for range peers {
		s2, _ := newService(t, 1, libp2pServiceOpts{})
		if _, err := s2.Connect(ctx, serviceUnderlayAddress(t, s1)); err != nil {
			t.Fatal(err)
		}
		for range libp2p.IncomingStreamCountPerPeerLimit {
			stream, err := s2.NewStream(ctx, overlay1, nil, testProtocolName, testProtocolVersion, testStreamName)
			if err != nil {
				break
			}
			opened++
			t.Cleanup(func() { _ = stream.Reset() })
		}
	}

	if opened != libp2p.IncomingStreamCountLimit {
		t.Fatalf("%d peers held %d inbound streams open, want %d", peers, opened, libp2p.IncomingStreamCountLimit)
	}

	// The handshake needs an inbound stream, so a further peer cannot even connect.
	s3, _ := newService(t, 1, libp2pServiceOpts{})
	if _, err := s3.Connect(ctx, serviceUnderlayAddress(t, s1)); err == nil {
		if _, err := s3.NewStream(ctx, overlay1, nil, testProtocolName, testProtocolVersion, testStreamName); err == nil {
			t.Fatal("stream admitted beyond the node-wide inbound limit")
		}
	}
}
