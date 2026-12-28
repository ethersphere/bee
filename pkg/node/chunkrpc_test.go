// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"errors"
	"testing"
)

// TestStartChunkRPC checks when the node serves the chunk RPC: never without
// a socket, never without a server to serve it, and otherwise on its own
// chunk service, with the stop the server returned.
func TestStartChunkRPC(t *testing.T) {
	t.Parallel()

	chunks := newChunks(nil, nil, nil, rpcSelf{}, nil)
	stopped := false
	var served struct {
		chunks Chunks
		socket string
	}
	serve := func(c Chunks, socket string) (func(), error) {
		served.chunks, served.socket = c, socket
		return func() { stopped = true }, nil
	}

	stop, err := startChunkRPC(chunks, &Options{ServeChunks: serve})
	if err != nil || stop != nil || served.socket != "" {
		t.Fatalf("without a socket: stop set %v, served %q, err %v; want nothing served", stop != nil, served.socket, err)
	}

	if _, err := startChunkRPC(chunks, &Options{ChunkSocket: "chunk.sock"}); err == nil {
		t.Fatal("a socket with no server to serve it was accepted")
	}

	stop, err = startChunkRPC(chunks, &Options{ChunkSocket: "chunk.sock", ServeChunks: serve})
	if err != nil {
		t.Fatal(err)
	}
	if served.chunks != chunks || served.socket != "chunk.sock" {
		t.Fatalf("served %q on another chunk service: %v", served.socket, served.chunks != chunks)
	}
	stop()
	if !stopped {
		t.Fatal("the stop returned is not the server's")
	}

	failing := func(Chunks, string) (func(), error) { return nil, errors.New("listen failed") }
	if _, err := startChunkRPC(chunks, &Options{ChunkSocket: "chunk.sock", ServeChunks: failing}); err == nil {
		t.Fatal("a server that failed to start was taken as started")
	}
}
