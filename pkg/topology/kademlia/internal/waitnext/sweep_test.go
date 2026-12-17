// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package waitnext_test

import (
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/topology/kademlia/internal/waitnext"
)

// TestExpiredEntriesAreReclaimed guards against unbounded growth: every
// disconnected peer gets an entry, and a peer that never returns would
// otherwise keep it forever.
func TestExpiredEntriesAreReclaimed(t *testing.T) {
	t.Parallel()

	const peers = 100_000

	waitNext := waitnext.New()

	// Entries that still carry state must survive a sweep.
	failed := swarm.RandAddress(t)
	waitNext.Set(failed, time.Now().Add(-time.Second), 3)
	waiting := swarm.RandAddress(t)
	waitNext.SetTryAfter(waiting, time.Now().Add(time.Hour))

	expired := time.Now().Add(-time.Second)
	for range peers {
		waitNext.SetTryAfter(swarm.RandAddress(t), expired)
	}

	if got := waitNext.Len(); got > 4096 {
		t.Fatalf("got %d entries after %d expired inserts, want them reclaimed", got, peers)
	}
	if got := waitNext.Attempts(failed); got != 3 {
		t.Fatalf("got %d attempts, want 3", got)
	}
	if !waitNext.Waiting(waiting) {
		t.Fatal("peer that is still waiting was removed")
	}
}
