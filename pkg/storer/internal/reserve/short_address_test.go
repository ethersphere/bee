// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package reserve_test

import (
	"testing"

	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/storer/internal/reserve"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// TestShortAddressRejected guards against reserve index items being encoded
// for an address that is not HashSize long. Their IDs use the address as
// given but the encodings pad it, so such entries can never be found or
// evicted again.
func TestShortAddressRejected(t *testing.T) {
	t.Parallel()

	short := swarm.NewAddress([]byte{1, 2, 3, 4})

	for _, tc := range []struct {
		name string
		item storage.Item
	}{
		{name: "batch radius item", item: &reserve.BatchRadiusItem{BatchID: make([]byte, swarm.HashSize), StampHash: make([]byte, swarm.HashSize), Address: short}},
		{name: "chunk bin item", item: &reserve.ChunkBinItem{BatchID: make([]byte, swarm.HashSize), StampHash: make([]byte, swarm.HashSize), Address: short}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if _, err := tc.item.Marshal(); err == nil {
				t.Fatal("expected marshal error for a short address")
			}
		})
	}
}
