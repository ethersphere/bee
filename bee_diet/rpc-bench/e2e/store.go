// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package e2e

import (
	"context"
	"fmt"

	"github.com/ethersphere/bee-diet/rpc-bench/internal/fixture"
	"github.com/ethersphere/bee-diet/rpc-bench/internal/store"
	"github.com/ethersphere/bee-diet/rpc-bench/rpc"
)

// preload writes the Get set. Indexes are 0..PreloadN-1; readers walk rpc.Perm.
func preload(st store.Store) error {
	ctx := context.Background()
	seed := rpc.GetSeed()
	for i := range rpc.PreloadN {
		if err := st.Put(ctx, fixture.Chunk(seed, uint64(i))); err != nil {
			return fmt.Errorf("e2e: preload %d: %w", i, err)
		}
	}
	return nil
}
