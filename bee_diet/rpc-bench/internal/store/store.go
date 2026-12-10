// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package store is the Put/Get surface used by every benchmark layer.
package store

import (
	"bytes"
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/ethersphere/bee-diet/rpc-bench/internal/fixture"
	"github.com/ethersphere/bee/v2/pkg/log"
	batchstoremock "github.com/ethersphere/bee/v2/pkg/postage/batchstore/mock"
	stabilmock "github.com/ethersphere/bee/v2/pkg/stabilization/mock"
	"github.com/ethersphere/bee/v2/pkg/storer"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	topologymock "github.com/ethersphere/bee/v2/pkg/topology/mock"
)

// Store is the storage seam under test.
type Store interface {
	Put(ctx context.Context, ch swarm.Chunk) error
	Get(ctx context.Context, addr swarm.Address) (swarm.Chunk, error)
}

// MemStore is an in-memory map. It keeps the chunk it is given and does not
// copy it, so a caller that retains the chunk observes buffer reuse.
type MemStore struct {
	CopyOnPut bool

	mu sync.RWMutex
	m  map[string]swarm.Chunk
}

func (s *MemStore) Put(_ context.Context, ch swarm.Chunk) error {
	if s.CopyOnPut {
		ch = copyChunk(ch)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = make(map[string]swarm.Chunk)
	}
	s.m[ch.Address().ByteString()] = ch
	return nil
}

func (s *MemStore) Get(_ context.Context, addr swarm.Address) (swarm.Chunk, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	ch, ok := s.m[addr.ByteString()]
	if !ok {
		return nil, fmt.Errorf("store: chunk %s not found", addr)
	}
	return ch, nil
}

// Reset drops every stored chunk.
func (s *MemStore) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m = make(map[string]swarm.Chunk)
}

// Preload stores n chunks (seed, 0..n-1).
func (s *MemStore) Preload(seed uint64, n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = make(map[string]swarm.Chunk, n)
	}
	for i := range n {
		ch := fixture.Chunk(seed, uint64(i))
		s.m[ch.Address().ByteString()] = ch
	}
}

func copyChunk(ch swarm.Chunk) swarm.Chunk {
	addr := append([]byte(nil), ch.Address().Bytes()...)
	data := append([]byte(nil), ch.Data()...)
	return swarm.NewChunk(swarm.NewAddress(addr), data)
}

// StorerStore is a real storer.DB. Put writes through the cache (leveldb index
// plus sharky). Get reads the local chunk store and does not update cache
// access time.
type StorerStore struct {
	db *storer.DB
}

// NewStorerStore opens a storer. dir is a directory on disk, or empty for an
// in-memory repository. CacheCapacity is the storer default (1_000_000): a
// smaller cache evicts during a long Put run and then Get returns not-found.
func NewStorerStore(ctx context.Context, dir string) (*StorerStore, error) {
	opts := &storer.Options{
		Address:               swarm.NewAddress(bytes.Repeat([]byte{0x7f}, swarm.HashSize)),
		RadiusSetter:          topologymock.NewTopologyDriver(),
		Batchstore:            batchstoremock.New(),
		StartupStabilizer:     stabilmock.NewSubscriber(true),
		ReserveCapacity:       0,
		ReserveWakeUpDuration: time.Second,
		CacheCapacity:         1_000_000,
		LdbOpenFilesLimit:     256,
		LdbBlockCacheCapacity: 32 * 1024 * 1024,
		LdbWriteBufferSize:    32 * 1024 * 1024,
		Logger:                log.Noop,
	}
	db, err := storer.New(ctx, dir, opts)
	if err != nil {
		return nil, fmt.Errorf("store: open storer: %w", err)
	}
	return &StorerStore{db: db}, nil
}

func (s *StorerStore) Put(ctx context.Context, ch swarm.Chunk) error {
	if err := s.db.Cache().Put(ctx, ch); err != nil {
		return fmt.Errorf("store: cache put: %w", err)
	}
	return nil
}

func (s *StorerStore) Get(ctx context.Context, addr swarm.Address) (swarm.Chunk, error) {
	ch, err := s.db.ChunkStore().Get(ctx, addr)
	if err != nil {
		return nil, fmt.Errorf("store: chunkstore get: %w", err)
	}
	return ch, nil
}

// Close shuts the underlying storer down.
func (s *StorerStore) Close() error {
	return s.db.Close()
}
