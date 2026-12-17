// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package kademlia_test

import (
	"context"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/bzz"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/topology/kademlia"
	"github.com/ethersphere/bee/v2/pkg/util/testutil"
	ma "github.com/multiformats/go-multiaddr"
)

// TestMissingAddressBookEntryClearsAttempts guards against the failed
// connection attempts of a peer staying in the retry table forever when the
// peer is dropped because its address book entry is gone.
func TestMissingAddressBookEntryClearsAttempts(t *testing.T) {
	t.Parallel()

	timeToRetry := 100 * time.Millisecond
	var (
		conns, failedConns       int32
		base, kad, ab, _, signer = newTestKademlia(t, &conns, &failedConns, kademlia.Options{
			TimeToRetry: &timeToRetry,
		})
	)

	kad.SetStorageRadius(0)

	if err := kad.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	testutil.CleanupCloser(t, kad)

	peer, err := bzz.NewAddress(signer, []ma.Multiaddr{nonConnectableAddress}, swarm.RandAddressAt(t, base, 1), 0, nonce, 1, common.Address{})
	if err != nil {
		t.Fatal(err)
	}
	if err := ab.Put(peer.Overlay, *peer, false); err != nil {
		t.Fatal(err)
	}

	kad.AddPeers(peer.Overlay)
	waitCounter(t, &failedConns, 1)

	if got := kad.WaitNextAttempts(peer.Overlay); got != 1 {
		t.Fatalf("got %d failed attempts, want 1", got)
	}

	if err := ab.Remove(peer.Overlay); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for kad.WaitNextAttempts(peer.Overlay) != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("failed attempts for %s still recorded after its address book entry was removed", peer.Overlay)
		}
		kad.Trigger()
		time.Sleep(timeToRetry / 2)
	}
}
