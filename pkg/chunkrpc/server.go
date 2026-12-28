// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package chunkrpc

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/ethersphere/bee/v2/pkg/chunkrpc/chunkv1"
	"github.com/ethersphere/bee/v2/pkg/node"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"google.golang.org/grpc"
	"google.golang.org/grpc/status"
)

const (
	// maxRecvMsgSize is above the largest chunk, a SOC of swarm.SocMaxChunkSize
	// bytes, plus its stamp and the message around them.
	maxRecvMsgSize = 16 << 20
	// stopTimeout is how long a stop waits for the calls in flight before it
	// cuts them.
	stopTimeout = 5 * time.Second
)

// Serve serves chunks on the unix socket, in the background, and returns the
// function that stops it: it lets the calls in flight finish, or cuts them
// after stopTimeout, and removes the socket.
func Serve(chunks node.Chunks, socket string) (stop func(), err error) {
	ln, err := listen(socket)
	if err != nil {
		return nil, err
	}
	srv := grpc.NewServer(grpc.MaxRecvMsgSize(maxRecvMsgSize))
	chunkv1.RegisterChunkServiceServer(srv, &server{chunks: chunks})
	go func() {
		// Serve returns when the server stops; a listener that fails on its
		// own takes the socket's calls down, which the client sees.
		_ = srv.Serve(ln)
	}()
	return func() {
		done := make(chan struct{})
		go func() {
			srv.GracefulStop()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(stopTimeout):
			srv.Stop()
			<-done
		}
		_ = os.Remove(socket)
	}, nil
}

// server is the ChunkService over the node's chunk service. A ChunkError is
// a reply; a gRPC status is only for a call whose context ended.
type server struct {
	chunkv1.UnimplementedChunkServiceServer
	chunks node.Chunks
}

func (s *server) Get(ctx context.Context, req *chunkv1.GetRequest) (*chunkv1.GetResponse, error) {
	addr := swarm.NewAddress(req.GetAddress())
	ch, err := s.chunks.Get(ctx, addr)
	if err != nil {
		if ctxErr := contextError(ctx); ctxErr != nil {
			return nil, ctxErr
		}
		return &chunkv1.GetResponse{Result: &chunkv1.GetResponse_Error{Error: chunkError(addr, err)}}, nil
	}
	return &chunkv1.GetResponse{Result: &chunkv1.GetResponse_Chunk{Chunk: &chunkv1.Chunk{
		Address: ch.Address().Bytes(),
		Data:    ch.Data(),
	}}}, nil
}

func (s *server) Put(ctx context.Context, req *chunkv1.PutRequest) (*chunkv1.PutResponse, error) {
	// The address comes as the caller gives it: Put rejects data that does
	// not match it.
	addr := swarm.NewAddress(req.GetAddress())
	receipt, err := s.chunks.Put(ctx, addr, req.GetData(), req.GetStamp())
	if err != nil {
		if ctxErr := contextError(ctx); ctxErr != nil {
			return nil, ctxErr
		}
		return &chunkv1.PutResponse{Result: &chunkv1.PutResponse_Error{Error: chunkError(addr, err)}}, nil
	}
	return &chunkv1.PutResponse{Result: &chunkv1.PutResponse_Receipt{Receipt: &chunkv1.Receipt{
		Address:       receipt.Address.Bytes(),
		Storer:        receipt.Storer.Bytes(),
		Signature:     receipt.Signature,
		Nonce:         receipt.Nonce,
		StorageRadius: uint32(receipt.StorageRadius),
	}}}, nil
}

// contextError is the gRPC status of a call whose context ended, or nil
// while it runs. The SWIP makes the caller's deadline or cancel a failure of
// the binding, not a ChunkError, whatever the node made of it.
func contextError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return status.FromContextError(err).Err()
	}
	return nil
}

// chunkError is the reply error of a failed call: the node's code, or
// INTERNAL for an error that carries none.
func chunkError(addr swarm.Address, err error) *chunkv1.ChunkError {
	code := chunkv1.Code_CODE_INTERNAL
	var chErr *node.ChunkError
	if errors.As(err, &chErr) && chErr.Code >= node.ChunkErrorNotFound && chErr.Code <= node.ChunkErrorInternal {
		code = chunkv1.Code(chErr.Code)
	}
	return &chunkv1.ChunkError{
		Address: addr.Bytes(),
		Message: err.Error(),
		Code:    code,
	}
}
