// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node_test

import (
	"errors"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/node"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/storage/inmemchunkstore"
	testingc "github.com/ethersphere/bee/v2/pkg/storage/testing"
)

func TestRPCServiceGetChunk(t *testing.T) {
	t.Parallel()

	store := inmemchunkstore.New()
	ch := testingc.GenerateTestRandomChunk()
	if err := store.Put(t.Context(), ch); err != nil {
		t.Fatal(err)
	}

	var svc node.RPCService = node.NewRPCService(store)

	got, err := svc.GetChunk(t.Context(), ch.Address())
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if !got.Equal(ch) {
		t.Fatal("got a different chunk")
	}

	missing := testingc.GenerateTestRandomChunk().Address()
	if _, err := svc.GetChunk(t.Context(), missing); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("missing chunk: got %v, want %v", err, storage.ErrNotFound)
	}
}
