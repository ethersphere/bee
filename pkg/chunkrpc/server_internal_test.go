// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package chunkrpc

import (
	"context"
	"errors"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/chunkrpc/chunkv1"
	"github.com/ethersphere/bee/v2/pkg/node"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// failingChunks fails every call, as the node does once a call's context ends.
type failingChunks struct{}

func (failingChunks) Get(context.Context, swarm.Address) (swarm.Chunk, error) {
	return nil, errors.New("context canceled")
}

func (failingChunks) Put(context.Context, swarm.Address, []byte, []byte) (*node.UploadReceipt, error) {
	return nil, errors.New("context canceled")
}

// TestEndedCallIsAStatus checks the server's side of a call whose context
// ended, which the client's own cancel hides: the server answers with the
// gRPC status of the context, not with a ChunkError.
func TestEndedCallIsAStatus(t *testing.T) {
	t.Parallel()

	s := &server{chunks: failingChunks{}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := s.Get(ctx, &chunkv1.GetRequest{Address: swarm.RandAddress(t).Bytes()}); status.Code(err) != codes.Canceled {
		t.Errorf("Get: got %v, want the Canceled status", err)
	}
	if _, err := s.Put(ctx, &chunkv1.PutRequest{Address: swarm.RandAddress(t).Bytes()}); status.Code(err) != codes.Canceled {
		t.Errorf("Put: got %v, want the Canceled status", err)
	}
}
