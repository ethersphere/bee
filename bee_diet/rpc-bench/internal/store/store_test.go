// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package store_test

import (
	"context"
	"testing"

	"github.com/ethersphere/bee-diet/rpc-bench/internal/fixture"
	"github.com/ethersphere/bee-diet/rpc-bench/internal/store"
)

func TestMemStoreRoundTripAndReset(t *testing.T) {
	ctx := context.Background()
	s := &store.MemStore{}
	ch := fixture.Chunk(1, 2)
	if err := s.Put(ctx, ch); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, ch.Address())
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.Verify(got, 1, 2); err != nil {
		t.Fatal(err)
	}
	s.Reset()
	if _, err := s.Get(ctx, ch.Address()); err == nil {
		t.Fatal("get after reset succeeded")
	}
}

func TestMemStoreKeepsCallerBuffer(t *testing.T) {
	ctx := context.Background()
	s := &store.MemStore{}
	ch := fixture.Chunk(4, 5)
	if err := s.Put(ctx, ch); err != nil {
		t.Fatal(err)
	}
	ch.Data()[swarmSpan()] ^= 0xff
	got, err := s.Get(ctx, ch.Address())
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.Verify(got, 4, 5); err == nil {
		t.Fatal("MemStore copied the chunk; aliasing bugs would stay hidden")
	}
}

func TestStorerStoreAcceptsSyntheticChunks(t *testing.T) {
	t.Run("mem", func(t *testing.T) { testStorer(t, "") })
	t.Run("disk", func(t *testing.T) { testStorer(t, t.TempDir()) })
}

func testStorer(t *testing.T, dir string) {
	t.Helper()
	ctx := context.Background()
	s, err := store.NewStorerStore(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	ch := fixture.Chunk(9, 8)
	if err := s.Put(ctx, ch); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, ch.Address())
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.Verify(got, 9, 8); err != nil {
		t.Fatal(err)
	}
}

func swarmSpan() int { return 8 }
