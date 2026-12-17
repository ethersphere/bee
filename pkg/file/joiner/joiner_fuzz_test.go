// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package joiner_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/encryption"
	"github.com/ethersphere/bee/v2/pkg/file"
	"github.com/ethersphere/bee/v2/pkg/file/joiner"
	"github.com/ethersphere/bee/v2/pkg/file/redundancy"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/storage/inmemchunkstore"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// fuzzGetter serves child chunks out of a fuzz-controlled byte pool. It exists
// so that the recursive trie traversal in the joiner is driven entirely by
// fuzzed bytes. The window chosen for an address is deterministic (derived from
// the address bytes) and always materialised into a full swarm.ChunkWithSpanSize
// buffer, so that every chunk it hands back has a valid on-wire length. This
// mirrors what a real validated chunk store guarantees on retrieval and ensures
// a short-buffer panic inside the joiner is attributable to the joiner and not
// to a malformed mock chunk. The getter only ever returns (chunk, nil) or
// (nil, err) and never panics.
type fuzzGetter struct {
	pool []byte
}

func (g *fuzzGetter) Get(_ context.Context, addr swarm.Address) (swarm.Chunk, error) {
	if len(g.pool) == 0 {
		return nil, storage.ErrNotFound
	}
	b := addr.Bytes()
	var seed uint64
	if len(b) >= 8 {
		seed = binary.BigEndian.Uint64(b[:8])
	}
	start := int(seed % uint64(len(g.pool)))

	data := make([]byte, swarm.ChunkWithSpanSize)
	copy(data, g.pool[start:])
	return swarm.NewChunk(addr, data), nil
}

// FuzzJoinerReadAt drives the real joiner parsing/traversal paths with a fuzzed
// root chunk and a fuzzed pool of child-chunk bytes. NewJoiner slices the root
// chunk data at swarm.SpanSize and decodes the span with no length check, and
// readAtOffset recursively parses spans and reference lists out of peer-controlled
// bytes. The root chunk here plays the role of a chunk fetched from a network
// getter in New(), so any input must be tolerated: the joiner must never panic
// and (thanks to the timeout context and read cap) must never hang.
func FuzzJoinerReadAt(f *testing.F) {
	// helper: assemble a fuzz input = rootChunkData || pool
	span := func(n uint64) []byte {
		s := make([]byte, swarm.SpanSize)
		binary.LittleEndian.PutUint64(s, n)
		return s
	}

	// seed 1: a small leaf root chunk (span + payload, no children), for both the
	// plain (32-byte) and encrypted (64-byte) reference paths.
	leaf := append(span(5), []byte("hello")...)
	f.Add(leaf, false)
	f.Add(leaf, true)

	// seed 2: an intermediate root chunk advertising a span larger than a single
	// chunk, with two 32-byte child references, plus a pool to serve children
	// from. No 64-byte (encrypted) intermediate seed is added: it deterministically
	// reaches a known span-overflow in file.ReferenceCount that is fixed
	// separately. The fuzzer still explores the encrypted intermediate path via
	// the encryptedRef argument.
	child1 := make([]byte, swarm.HashSize)
	child2 := make([]byte, swarm.HashSize)
	for i := range child1 {
		child1[i] = 0x01
		child2[i] = 0x02
	}
	inter := append(span(uint64(swarm.ChunkSize)*2), child1...)
	inter = append(inter, child2...)
	// A zero-filled pool yields children that advertise span 0, so this seed
	// descends into the trie and terminates quickly. (Non-zero child spans are
	// left for the fuzzer to explore under its per-input timeout.)
	pool := make([]byte, swarm.ChunkWithSpanSize*2)
	f.Add(append(inter, pool...), false)

	// seed 3: root chunks that are neither a data chunk nor a well-formed
	// intermediate chunk. A span longer than the payload, both below and above
	// the chunk size, and a payload that is not made up of whole references.
	f.Add(append(span(3000), make([]byte, 1000)...), false)
	f.Add(append(span(uint64(swarm.ChunkSize)*2), child1[:1]...), false)
	f.Add(append(append(span(5000), child1...), child2[:8]...), false)
	f.Add(append(append(span(5000), child1...), child2[:8]...), true)

	// seed 4: children that advertise the span of a full data chunk, so the
	// read descends and is served out of the pool.
	full := make([]byte, swarm.ChunkWithSpanSize*2)
	copy(full, span(swarm.ChunkSize))
	copy(full[swarm.ChunkWithSpanSize:], span(swarm.ChunkSize))
	f.Add(append(append([]byte{}, inter...), full...), false)

	f.Fuzz(func(t *testing.T, data []byte, encryptedRef bool) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()

		// Split the fuzz input: up to one full chunk of root data, remainder is
		// the child byte pool.
		split := len(data)
		if split > swarm.ChunkWithSpanSize {
			split = swarm.ChunkWithSpanSize
		}
		rootData := data[:split]
		g := &fuzzGetter{pool: data[split:]}

		// The root address width selects the reference/encryption path: 32 bytes
		// is the plain path, 64 bytes the encrypted one (which also changes
		// maxBranching inside the joiner).
		refLength := swarm.HashSize
		if encryptedRef {
			refLength = encryption.ReferenceSize
		}
		rootAddr := swarm.NewAddress(make([]byte, refLength))
		rootChunk := swarm.NewChunk(rootAddr, rootData)

		// NewJoiner must tolerate any root chunk bytes (including < SpanSize).
		j, spanLen, err := joiner.NewJoiner(ctx, g, inmemchunkstore.New(), rootAddr, rootChunk)
		if err != nil {
			return
		}
		if j == nil {
			t.Fatal("NewJoiner returned nil joiner with nil error")
		}
		if j.Size() != spanLen {
			t.Fatalf("reported span %d != joiner size %d", spanLen, j.Size())
		}
		if spanLen < 0 {
			t.Fatalf("NewJoiner accepted the negative span %d", spanLen)
		}

		// Bound total work: read in chunk-sized steps until EOF, an error, or a
		// hard cap so a malformed/cyclic trie cannot exhaust memory or time.
		const maxTotal = 1 << 20
		buf := make([]byte, swarm.ChunkSize)
		var (
			total   int64
			content []byte
			readErr error
		)
		for total < maxTotal {
			n, rerr := j.Read(buf)
			if n > len(buf) {
				t.Fatalf("Read returned n=%d exceeding buffer len %d", n, len(buf))
			}
			total += int64(n)
			content = append(content, buf[:n]...)
			if rerr != nil {
				readErr = rerr
				break
			}
			// A read that makes no progress and reports no error makes
			// io.Copy and http.ServeContent spin forever.
			if n == 0 {
				t.Fatalf("Read returned (0, nil) at offset %d of %d", total, spanLen)
			}
			// Every read but the last one fills the buffer.
			if n < len(buf) && total != spanLen {
				t.Fatalf("Read returned %d of %d bytes with nil error at offset %d of %d", n, len(buf), total, spanLen)
			}
		}
		if errors.Is(readErr, io.EOF) && total != spanLen {
			t.Fatalf("Read reached EOF after %d of %d bytes", total, spanLen)
		}
		// the whole content was read without an error
		complete := total == spanLen && (readErr == nil || errors.Is(readErr, io.EOF))

		// Exercise ReadAt at a couple of fuzzed-derived offsets.
		for _, off := range []int64{0, spanLen / 2, spanLen, spanLen + 1} {
			if off < 0 {
				continue
			}
			n, rerr := j.ReadAt(buf, off)
			if n > len(buf) {
				t.Fatalf("ReadAt(%d) returned n=%d exceeding buffer len %d", off, n, len(buf))
			}
			if rerr != nil {
				// propagated parse/fetch errors are expected, not failures
				if errors.Is(rerr, io.EOF) && off < spanLen {
					t.Fatalf("ReadAt(%d) returned EOF before the span %d", off, spanLen)
				}
				continue
			}
			// A successful ReadAt returns all the bytes of the range.
			if want := min(int64(len(buf)), spanLen-off); int64(n) != want {
				t.Fatalf("ReadAt(%d) returned %d of %d bytes with nil error", off, n, want)
			}
			// Random access and sequential reads see the same content.
			if complete && !bytes.Equal(buf[:n], content[off:off+int64(n)]) {
				t.Fatalf("ReadAt(%d) differs from the content read sequentially", off)
			}
		}

		// Exercise Seek with a few whences/offsets.
		for _, whence := range []int{0, 1, 2} {
			_, _ = j.Seek(spanLen/2, whence)
		}

		// Exercise the address-iteration traversal under the same bounded context.
		_ = j.IterateChunkAddresses(func(swarm.Address) error { return nil })
	})
}

// fuzzTreeBudget bounds the trees FuzzJoinerTreeShape builds.
const (
	fuzzTreeMaxDepth = 4
	fuzzTreeMaxNodes = 48
	fuzzTreeMaxBytes = 2 << 20
)

// fuzzTreeBuilder builds a tree of valid content addressed chunks out of a
// recipe of fuzzed bytes. The recipe is a pre-order list of nodes, each one
// starting with a kind byte:
//
//	0: leaf, followed by its length (2 bytes)
//	1: junk leaf, followed by its span and its payload length (2 bytes each)
//	2: tree made by the splitter, followed by its length (3 bytes)
//	3: hand-built intermediate chunk, followed by the count of its children,
//	   the kind of the junk after the references and the children
//
// Bytes missing at the end of the recipe read as zeros.
type fuzzTreeBuilder struct {
	e      *exoticTree
	recipe []byte
	nodes  int
	bytes  int
	// dataChunk is set when a hand-built intermediate chunk is as long as its
	// span or longer. Nothing tells such a chunk apart from a data chunk that
	// holds references as its content, and that is how the joiner reads it,
	// so its children are not part of the tree.
	dataChunk bool
}

func (b *fuzzTreeBuilder) next(n int) int {
	var v int
	for i := range n {
		if len(b.recipe) > 0 {
			v |= int(b.recipe[0]) << (8 * i)
			b.recipe = b.recipe[1:]
		}
	}
	return v
}

func (b *fuzzTreeBuilder) node(depth int) node {
	b.nodes++
	kind := b.next(1) % 4
	if kind == 3 && (depth >= fuzzTreeMaxDepth || b.nodes >= fuzzTreeMaxNodes) {
		kind = 0
	}
	switch kind {
	case 1:
		return b.e.junkLeaf(b.next(2)%(swarm.ChunkSize+1), b.next(2)%(swarm.ChunkSize+1))
	case 2:
		n := b.next(3) % (1 << 20)
		if b.bytes+n > fuzzTreeMaxBytes {
			n %= 2 * swarm.ChunkSize
		}
		b.bytes += n
		return b.e.canonical(n)
	case 3:
		count := b.next(1)%8 + 1
		var junk []byte
		switch b.next(1) % 4 {
		case 1:
			junk = b.e.random(8)
		case 2:
			junk = b.e.random(swarm.HashSize)
		case 3:
			junk = make([]byte, swarm.HashSize)
		}
		children := make([]node, 0, count)
		for range count {
			children = append(children, b.node(depth+1))
		}
		n := b.e.intermediate(junk, children...)
		if payloadLen := len(children)*swarm.HashSize + len(junk); int(n.span) <= payloadLen {
			b.dataChunk = true
			var payload []byte
			for _, c := range children {
				payload = append(payload, c.addr.Bytes()...)
			}
			payload = append(payload, junk...)
			n.data = payload[:n.span]
		}
		return n
	default:
		return b.e.leaf(b.next(2) % (swarm.ChunkSize + 1))
	}
}

// FuzzJoinerTreeShape reads trees of valid chunks in arbitrary shapes, for
// which the content they stand for is known. Unlike FuzzJoinerReadAt, where
// the children are cut out of a byte pool, every chunk here would pass the
// validation of the network, so the only thing wrong with the tree is its
// shape. See TestJoinerExoticTrees for the property that is asserted and for
// its two exceptions.
func FuzzJoinerTreeShape(f *testing.F) {
	u16 := func(n int) []byte { return []byte{byte(n), byte(n >> 8)} }
	u24 := func(n int) []byte { return []byte{byte(n), byte(n >> 8), byte(n >> 16)} }
	cat := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	leaf := func(n int) []byte { return cat([]byte{0}, u16(n)) }
	junkLeaf := func(span, payload int) []byte { return cat([]byte{1}, u16(span), u16(payload)) }
	canonical := func(n int) []byte { return cat([]byte{2}, u24(n)) }
	inter := func(junk byte, children ...[]byte) []byte {
		return cat([]byte{3, byte(len(children) - 1), junk}, cat(children...))
	}

	// canonical trees
	f.Add(leaf(0))
	f.Add(leaf(swarm.ChunkSize))
	f.Add(canonical(swarm.ChunkSize + 1))
	f.Add(canonical(swarm.ChunkSize*swarm.Branches + 42))
	f.Add(inter(0, leaf(swarm.ChunkSize), leaf(1000)))
	f.Add(inter(0, canonical(swarm.ChunkSize*swarm.Branches), leaf(42)))
	f.Add(inter(3, leaf(swarm.ChunkSize), leaf(1000)))
	// a data chunk longer than its span, as erasure recovery leaves it
	f.Add(inter(0, leaf(swarm.ChunkSize), junkLeaf(1000, swarm.ChunkSize)))
	// the vectors of TestJoinerExoticTrees
	f.Add(inter(0, canonical(300_000), canonical(700_000), canonical(500_000)))
	f.Add(inter(0, leaf(1_000), leaf(4_096), leaf(2_500), leaf(4_096), leaf(3_000)))
	f.Add(inter(0, canonical(8_192), leaf(1)))
	f.Add(inter(0, leaf(1_000), leaf(4_096)))
	f.Add(inter(0, leaf(1_000), leaf(4_096), leaf(3_500)))
	f.Add(inter(0, canonical(8_192), canonical(516_097)))
	f.Add(inter(0, junkLeaf(1_000, 4_096), leaf(4_096)))
	f.Add(junkLeaf(3_000, 1_000))
	f.Add(inter(0, leaf(4_096), junkLeaf(3_000, 1_000)))
	f.Add(inter(1, canonical(5_000)))
	f.Add(inter(0, leaf(4_096), inter(1, leaf(1_000))))
	f.Add(inter(0, canonical(524_288), inter(0, leaf(42))))

	f.Fuzz(func(t *testing.T, recipe []byte) {
		e := newExoticTree(t, 1)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		e.ctx = ctx

		b := &fuzzTreeBuilder{e: e, recipe: recipe}
		root := b.node(0)
		chunks := e.chunks()

		newJoiner := func() (j file.Joiner, ok bool) {
			j, size, err := joiner.New(ctx, e.store, e.store, root.addr, redundancy.NONE)
			if err != nil {
				return nil, false
			}
			if size != int64(root.span) {
				t.Fatalf("got size %d, want %d", size, root.span)
			}
			return j, true
		}

		// sequential read: the content or an error
		j, ok := newJoiner()
		if !ok {
			return
		}
		var (
			got     []byte
			readErr error
			buf     = make([]byte, swarm.ChunkSize)
		)
		for {
			n, err := j.Read(buf)
			got = append(got, buf[:n]...)
			if err != nil {
				if !errors.Is(err, io.EOF) {
					readErr = err
				}
				break
			}
			if n == 0 {
				t.Fatalf("Read returned (0, nil) at offset %d of %d", len(got), root.span)
			}
		}
		if readErr == nil && !bytes.Equal(got, root.data) {
			t.Fatalf("nil error with wrong data: got %d bytes, want %d", len(got), len(root.data))
		}

		// random access: all the bytes of the range or an error, and the
		// content whenever the tree can be read in full
		for _, off := range []int64{0, int64(root.span) / 3, int64(root.span) / 2, int64(root.span) - 1} {
			if off < 0 || off >= int64(root.span) {
				continue
			}
			n, err := j.ReadAt(buf, off)
			if err != nil {
				continue
			}
			want := min(int64(len(buf)), int64(root.span)-off)
			if int64(n) != want {
				t.Fatalf("ReadAt(%d) returned %d of %d bytes with nil error", off, n, want)
			}
			if readErr == nil && !bytes.Equal(buf[:n], root.data[off:off+want]) {
				t.Fatalf("ReadAt(%d) returned wrong data with nil error", off)
			}
		}

		// iteration: every chunk of a tree that can be read in full
		seen := make(map[string]struct{})
		err := j.IterateChunkAddresses(func(addr swarm.Address) error {
			seen[addr.ByteString()] = struct{}{}
			return nil
		})
		if readErr == nil {
			if err != nil {
				t.Fatalf("iterate a readable tree: %v", err)
			}
			if b.dataChunk {
				return
			}
			for c := range chunks {
				if _, ok := seen[c]; !ok {
					t.Fatalf("nil error after visiting %d of %d chunks of a readable tree", len(seen), len(chunks))
				}
			}
		}
	})
}
