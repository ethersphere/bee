// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package chunkrpc serves the node's chunk service (node.Chunks) over the
// SWIP-89 Chunk RPC, on a unix socket, for the envelope in the same process.
// The envelope starts the server, so a bee without it opens no socket.
package chunkrpc

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
)

// listen opens the unix socket, first removing one left behind by a node
// that did not stop cleanly. A path taken by anything but a socket is an
// error, and is left alone.
func listen(socket string) (net.Listener, error) {
	info, err := os.Lstat(socket)
	switch {
	case err == nil && info.Mode()&fs.ModeSocket == 0:
		return nil, fmt.Errorf("chunk rpc: %s exists and is not a socket", socket)
	case err == nil:
		if err := os.Remove(socket); err != nil {
			return nil, fmt.Errorf("chunk rpc: remove the stale socket: %w", err)
		}
	case !errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("chunk rpc: %w", err)
	}
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "unix", socket)
	if err != nil {
		return nil, fmt.Errorf("chunk rpc: %w", err)
	}
	return ln, nil
}
