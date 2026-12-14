// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package joiner_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	mrand "math/rand"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/cac"
	"github.com/ethersphere/bee/v2/pkg/file/joiner"
	"github.com/ethersphere/bee/v2/pkg/file/pipeline/builder"
	"github.com/ethersphere/bee/v2/pkg/file/redundancy"
	"github.com/ethersphere/bee/v2/pkg/file/redundancy/getter"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/storage/inmemchunkstore"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// missingGetter does not find the chunks in miss.
type missingGetter struct {
	storage.Getter
	miss map[string]struct{}
}

func (g *missingGetter) Get(ctx context.Context, addr swarm.Address) (swarm.Chunk, error) {
	if _, ok := g.miss[addr.ByteString()]; ok {
		return nil, storage.ErrNotFound
	}
	return g.Getter.Get(ctx, addr)
}

// paddedGetter returns every content addressed chunk padded with zeros to the
// full chunk size, the way erasure decoding saves the chunks it recovers.
type paddedGetter struct {
	storage.Getter
}

func (g *paddedGetter) Get(ctx context.Context, addr swarm.Address) (swarm.Chunk, error) {
	ch, err := g.Getter.Get(ctx, addr)
	if err != nil {
		return nil, err
	}
	if !cac.Valid(ch) {
		return ch, nil
	}
	data := make([]byte, swarm.ChunkWithSpanSize)
	copy(data, ch.Data())
	return swarm.NewChunk(addr, data), nil
}

// cachedGetter looks a chunk up in the cache before the next getter.
type cachedGetter struct {
	cache storage.Getter
	next  storage.Getter
}

func (g *cachedGetter) Get(ctx context.Context, addr swarm.Address) (swarm.Chunk, error) {
	if ch, err := g.cache.Get(ctx, addr); err == nil {
		return ch, nil
	}
	return g.next.Get(ctx, addr)
}

// readFile reads the joiner to the end with a buffer that does not align with
// the chunk size.
func readFile(j io.Reader) ([]byte, error) {
	var (
		got []byte
		buf = make([]byte, 3*swarm.ChunkSize+17)
	)
	for {
		n, err := j.Read(buf)
		got = append(got, buf[:n]...)
		if errors.Is(err, io.EOF) {
			return got, nil
		}
		if err != nil {
			return got, err
		}
		if n == 0 {
			return got, errors.New("read returned (0, nil)")
		}
	}
}

// TestJoinerSplitterTrees asserts that the shape checks of the joiner accept
// every tree the splitter emits: with and without encryption, on every
// redundancy level, at the sizes where a tree of up to two levels changes its
// shape, with the chunks padded and with single chunks missing and recovered.
func TestJoinerSplitterTrees(t *testing.T) {
	t.Parallel()

	const chunk = swarm.ChunkSize

	for _, encrypt := range []bool{false, true} {
		for _, level := range []redundancy.Level{redundancy.NONE, redundancy.MEDIUM, redundancy.STRONG, redundancy.INSANE, redundancy.PARANOID} {
			t.Run(fmt.Sprintf("encrypt %v level %d", encrypt, level), func(t *testing.T) {
				t.Parallel()

				// the number of data references in a full intermediate chunk
				var shards int
				switch {
				case level == redundancy.NONE && encrypt:
					shards = swarm.EncryptedBranches
				case level == redundancy.NONE:
					shards = swarm.Branches
				case encrypt:
					shards = level.GetMaxEncShards()
				default:
					shards = level.GetMaxShards()
				}
				sizes := []int{
					0, 1, chunk, chunk + 1, 2*chunk + 1,
					shards * chunk, shards*chunk + 1, (shards+1)*chunk + 1,
				}

				rnd := mrand.New(mrand.NewSource(int64(level)))
				for _, size := range sizes {
					testJoinerSplitterTree(t, rnd, encrypt, level, size)
				}
			})
		}
	}
}

func testJoinerSplitterTree(t *testing.T, rnd *mrand.Rand, encrypt bool, level redundancy.Level, size int) {
	t.Helper()

	ctx := context.Background()
	data := make([]byte, size)
	_, _ = rnd.Read(data)
	store := inmemchunkstore.New()
	addr, err := builder.FeedPipeline(ctx, builder.NewPipelineBuilder(ctx, store, encrypt, level), bytes.NewReader(data))
	if err != nil {
		t.Fatalf("size %d: split: %v", size, err)
	}

	read := func(ctx context.Context, g storage.Getter, p storage.Putter, description string) {
		t.Helper()
		j, l, err := joiner.New(ctx, g, p, addr, level)
		if err != nil {
			t.Fatalf("size %d, %s: new joiner: %v", size, description, err)
		}
		if l != int64(size) {
			t.Fatalf("size %d, %s: got size %d", size, description, l)
		}
		got, err := readFile(j)
		if err != nil {
			t.Fatalf("size %d, %s: read: %v", size, description, err)
		}
		if !bytes.Equal(got, data) {
			t.Fatalf("size %d, %s: read %d bytes that differ from the file", size, description, len(got))
		}
		for range 8 {
			if size == 0 {
				break
			}
			off := rnd.Intn(size)
			buf := make([]byte, 1+rnd.Intn(3*swarm.ChunkSize))
			want := data[off:min(size, off+len(buf))]
			n, err := j.ReadAt(buf, int64(off))
			if err != nil {
				t.Fatalf("size %d, %s: read %d bytes at %d: %v", size, description, len(buf), off, err)
			}
			if !bytes.Equal(buf[:n], want) {
				t.Fatalf("size %d, %s: read %d bytes at %d that differ from the file", size, description, n, off)
			}
		}
	}
	iterate := func(ctx context.Context, g storage.Getter, p storage.Putter, description string) []swarm.Address {
		t.Helper()
		j, _, err := joiner.New(ctx, g, p, addr, level)
		if err != nil {
			t.Fatalf("size %d, %s: new joiner: %v", size, description, err)
		}
		var (
			addrs []swarm.Address
			seen  = make(map[string]struct{})
		)
		err = j.IterateChunkAddresses(func(addr swarm.Address) error {
			if _, ok := seen[addr.ByteString()]; !ok {
				seen[addr.ByteString()] = struct{}{}
				addrs = append(addrs, addr)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("size %d, %s: iterate: %v", size, description, err)
		}
		// the dispersed replicas of the root are not content addressed chunks
		// and are not part of the iteration
		var stored int
		err = store.Iterate(ctx, func(ch swarm.Chunk) (bool, error) {
			if !cac.Valid(ch) {
				return false, nil
			}
			stored++
			if _, ok := seen[ch.Address().ByteString()]; !ok {
				return true, fmt.Errorf("chunk %s not visited", ch.Address())
			}
			return false, nil
		})
		if err != nil {
			t.Fatalf("size %d, %s: iterate: %v", size, description, err)
		}
		if stored != len(addrs) {
			t.Fatalf("size %d, %s: iterate visited %d chunks, want %d", size, description, len(addrs), stored)
		}
		return addrs
	}

	read(ctx, store, inmemchunkstore.New(), "all chunks")
	addrs := iterate(ctx, store, inmemchunkstore.New(), "all chunks")

	padded := &paddedGetter{store}
	read(ctx, padded, inmemchunkstore.New(), "padded chunks")
	iterate(ctx, padded, inmemchunkstore.New(), "padded chunks")

	if level == redundancy.NONE || len(addrs) < 2 {
		return
	}

	// Every chunk but the root is missing in turn and is recovered from its
	// siblings. In the larger trees only a sample of the chunks is.
	missing := addrs[1:]
	if len(missing) > 8 {
		missing = []swarm.Address{addrs[1], addrs[len(addrs)-1], addrs[1+rnd.Intn(len(addrs)-1)]}
	}
	strategy, fallback, timeout := getter.RACE, true, "1s"
	recoveryCtx, err := getter.SetConfigInContext(ctx, &strategy, &fallback, &timeout, log.Noop)
	if err != nil {
		t.Fatal(err)
	}
	for _, missingAddr := range missing {
		description := fmt.Sprintf("chunk %s missing", missingAddr)
		g := &missingGetter{Getter: store, miss: map[string]struct{}{missingAddr.ByteString(): {}}}
		cache := inmemchunkstore.New()
		read(recoveryCtx, g, cache, description)
		iterate(recoveryCtx, g, cache, description)
		// the next download finds the recovered chunk in the cache, padded
		read(ctx, &cachedGetter{cache: cache, next: g}, inmemchunkstore.New(), description+" and cached")
	}
}
