// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package chunkrpc

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/chunkrpc/chunkv1"
	"github.com/ethersphere/bee/v2/pkg/node"
	"github.com/ethersphere/bee/v2/pkg/postage"
	"github.com/ethersphere/bee/v2/pkg/pusher"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/topology"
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

// TestErrorReason checks the reason of each error the SWIP lists, wrapped as
// the node wraps it, and that an error without one has none.
func TestErrorReason(t *testing.T) {
	t.Parallel()

	const (
		notFound    = node.ChunkErrorNotFound
		unavailable = node.ChunkErrorUnavailable
		invalid     = node.ChunkErrorInvalid
		internal    = node.ChunkErrorInternal
	)
	tests := []struct {
		name string
		code node.ChunkErrorCode
		err  error
		want chunkv1.Reason
	}{
		{"address", invalid, node.ErrChunkInvalidAddress, chunkv1.Reason_INVALID_CHUNK_ADDRESS},
		{"data", invalid, node.ErrChunkInvalidData, chunkv1.Reason_INVALID_CHUNK_DATA},
		{"stamp", invalid, postage.ErrStampInvalid, chunkv1.Reason_STAMP_INVALID},
		{"owner", invalid, postage.ErrOwnerMismatch, chunkv1.Reason_OWNER_MISMATCH},
		{"bucket", invalid, postage.ErrBucketMismatch, chunkv1.Reason_BUCKET_MISMATCH},
		{"index", invalid, postage.ErrInvalidIndex, chunkv1.Reason_INVALID_INDEX},
		{"unknown batch", invalid, storage.ErrNotFound, chunkv1.Reason_STORAGE_NOT_FOUND},
		{"unknown batch, syncing", unavailable, fmt.Errorf("%w: %w", node.ErrPostageNotSynced, storage.ErrNotFound), chunkv1.Reason_STORAGE_NOT_FOUND},
		{"expired batch", invalid, postage.ErrNotUsable, chunkv1.Reason_NOT_USABLE},
		{"new batch, syncing", unavailable, fmt.Errorf("%w: %w", node.ErrPostageNotSynced, postage.ErrNotUsable), chunkv1.Reason_NOT_USABLE},
		{"no chain", invalid, postage.ErrChainDisabled, chunkv1.Reason_CHAIN_DISABLED},
		{"no peer", unavailable, topology.ErrNotFound, chunkv1.Reason_NO_PEER_FOUND},
		{"not synced", unavailable, pusher.ErrCouldNotSync, chunkv1.Reason_COULD_NOT_SYNC},
		{"missing chunk", notFound, storage.ErrNotFound, chunkv1.Reason_REASON_UNSPECIFIED},
		{"internal", internal, storage.ErrNotFound, chunkv1.Reason_REASON_UNSPECIFIED},
		{"unlisted", invalid, errors.New("stamp of no kind"), chunkv1.Reason_REASON_UNSPECIFIED},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := &node.ChunkError{Code: tc.code, Err: fmt.Errorf("put: %w", tc.err)}
			got := chunkError(swarm.RandAddress(t), err)
			if got.GetReason() != tc.want || got.GetCode() != chunkv1.Code(tc.code) {
				t.Fatalf("got %v %v, want %v %v", got.GetCode(), got.GetReason(), chunkv1.Code(tc.code), tc.want)
			}
		})
	}
}
