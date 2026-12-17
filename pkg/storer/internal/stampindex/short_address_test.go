// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package stampindex_test

import (
	"testing"

	"github.com/ethersphere/bee/v2/pkg/storer/internal/stampindex"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// TestMarshalShortChunkAddress guards against a chunk address shorter than
// HashSize being padded on marshal, so that it does not read back equal.
func TestMarshalShortChunkAddress(t *testing.T) {
	t.Parallel()

	item := stampindex.NewItemWithValues(make([]byte, swarm.StampTimestampSize), swarm.NewAddress([]byte{1, 2, 3, 4}))
	if _, err := item.Marshal(); err == nil {
		t.Fatal("expected marshal error for a short chunk address")
	}
}
