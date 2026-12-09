// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"context"

	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// RPCService is the node's in-process service for programs that embed it,
// such as the envelope. They receive it through Bee.RpcService after the node
// has started and call it directly, without going over the HTTP API.
type RPCService interface {
	// GetChunk returns the chunk with the given address, from the local store
	// or, if it isn't there, from the network.
	GetChunk(ctx context.Context, addr swarm.Address) (swarm.Chunk, error)
}

type rpcService struct {
	getter storage.Getter
}

var _ RPCService = (*rpcService)(nil)

func newRPCService(getter storage.Getter) *rpcService {
	return &rpcService{getter: getter}
}

func (r *rpcService) GetChunk(ctx context.Context, addr swarm.Address) (swarm.Chunk, error) {
	return r.getter.Get(ctx, addr)
}
