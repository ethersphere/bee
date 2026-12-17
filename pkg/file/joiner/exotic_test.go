// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package joiner_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	mrand "math/rand"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/cac"
	"github.com/ethersphere/bee/v2/pkg/file/joiner"
	"github.com/ethersphere/bee/v2/pkg/file/pipeline/builder"
	"github.com/ethersphere/bee/v2/pkg/file/redundancy"
	"github.com/ethersphere/bee/v2/pkg/storage/inmemchunkstore"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// The test vectors below are the trees of the Shtuka Research note 0072,
// "Too Much Junk in the Chunk: Exotic Tries, Tropical Freeze". Every chunk
// passes cac.Valid, and unless a vector says otherwise every intermediate's
// span is the sum of its children's spans, but the trees do not have the
// canonical shape the splitter emits.
//
// For every vector the joiner must either return the file's bytes exactly or
// return an error. It must never return (0, nil) from Read before the end,
// return fewer or different bytes with a nil error, panic, hang, or finish
// IterateChunkAddresses with a nil error without visiting every chunk.
//
// The joiner holds that property with two documented exceptions, both of which
// could only be closed by fetching chunks that are not needed otherwise:
//
//   - A ReadAt that lies entirely within well-formed chunks succeeds even when
//     a chunk outside of the read range is malformed (P05). It returns the
//     bytes of the canonical tree with the same root span and references,
//     which is what every other reader of that range gets. Detecting it means
//     fetching the whole tree to the left of the offset on every range
//     request.
//   - IterateChunkAddresses does not fetch the data chunks, so it cannot tell
//     that a reference in the place of a data chunk is an intermediate chunk
//     with children of its own (P11, wrapper). Such a tree is not readable:
//     Read and ReadAt of that chunk return ErrMalformedTrie, so every chunk of
//     a tree that can be read is visited. Detecting it means fetching every
//     data chunk, about 128 times the fetches of an iteration.

const exoticTimeout = 5 * time.Second

// exoticTree builds a tree chunk by chunk in its own store.
type exoticTree struct {
	t     *testing.T
	ctx   context.Context
	store *inmemchunkstore.ChunkStore
	rnd   *mrand.Rand
}

// node is a built subtree: its root address, its span and the file bytes it
// stands for.
type node struct {
	addr swarm.Address
	span uint64
	data []byte
}

func newExoticTree(t *testing.T, seed int64) *exoticTree {
	t.Helper()
	return &exoticTree{t: t, ctx: context.Background(), store: inmemchunkstore.New(), rnd: mrand.New(mrand.NewSource(seed))}
}

func (e *exoticTree) random(n int) []byte {
	b := make([]byte, n)
	_, _ = e.rnd.Read(b)
	return b
}

// raw stores a chunk with an arbitrary span over an arbitrary payload.
func (e *exoticTree) raw(span uint64, payload []byte) swarm.Address {
	e.t.Helper()
	data := make([]byte, swarm.SpanSize+len(payload))
	binary.LittleEndian.PutUint64(data, span)
	copy(data[swarm.SpanSize:], payload)
	ch, err := cac.NewWithDataSpan(data)
	if err != nil {
		e.t.Fatal(err)
	}
	if !cac.Valid(ch) {
		e.t.Fatalf("chunk %s is not a valid cac", ch.Address())
	}
	if err := e.store.Put(e.ctx, ch); err != nil {
		e.t.Fatal(err)
	}
	return ch.Address()
}

// leaf stores n random bytes as a leaf.
func (e *exoticTree) leaf(n int) node {
	e.t.Helper()
	data := e.random(n)
	return node{addr: e.raw(uint64(n), data), span: uint64(n), data: data}
}

// junkLeaf stores a leaf whose span differs from its payload length. The file
// bytes are the payload cut or padded with zeros to the span.
func (e *exoticTree) junkLeaf(span, payloadLen int) node {
	e.t.Helper()
	payload := e.random(payloadLen)
	data := make([]byte, span)
	copy(data, payload)
	return node{addr: e.raw(uint64(span), payload), span: uint64(span), data: data}
}

// canonical splits n random bytes with Bee's pipeline builder.
func (e *exoticTree) canonical(n int) node {
	e.t.Helper()
	data := e.random(n)
	pb := builder.NewPipelineBuilder(e.ctx, e.store, false, 0)
	addr, err := builder.FeedPipeline(e.ctx, pb, bytes.NewReader(data))
	if err != nil {
		e.t.Fatal(err)
	}
	return node{addr: addr, span: uint64(n), data: data}
}

// intermediate stores a hand-built intermediate over children, with the sum
// of their spans as its span, and junk bytes after the references.
func (e *exoticTree) intermediate(junk []byte, children ...node) node {
	e.t.Helper()
	var (
		span    uint64
		data    []byte
		payload []byte
	)
	for _, c := range children {
		span += c.span
		data = append(data, c.data...)
		payload = append(payload, c.addr.Bytes()...)
	}
	payload = append(payload, junk...)
	return node{addr: e.raw(span, payload), span: span, data: data}
}

func (e *exoticTree) root(children ...node) node {
	e.t.Helper()
	return e.intermediate(nil, children...)
}

// chunks returns every chunk address in the tree's store.
func (e *exoticTree) chunks() map[string]struct{} {
	e.t.Helper()
	all := make(map[string]struct{})
	err := e.store.Iterate(e.ctx, func(ch swarm.Chunk) (bool, error) {
		all[ch.Address().ByteString()] = struct{}{}
		return false, nil
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return all
}

type exoticVector struct {
	name        string
	build       func(e *exoticTree) node
	offsets     []int64 // ReadAt offsets, each read with a 4,096-byte buffer
	mustSucceed bool    // the tree is canonical and must read in full
	mustError   bool    // the tree is malformed on the way of a full read, which must error
	// skip maps a subtest that the joiner does not satisfy to the reason; see
	// the exceptions in the comment above.
	skip map[string]string
}

const (
	skipRangeRead = "the malformed chunk is outside of the read range, detecting it needs the left siblings fetched on every range request"
	skipLeafFetch = "the chunk in the place of a data chunk is not fetched by the iteration, detecting it needs every data chunk fetched; reading it fails"
)

func exoticVectors() []exoticVector {
	return []exoticVector{
		{
			// Case A: three canonical subtrees of 300,000, 700,000 and
			// 500,000 bytes under one root. Read stalls at offset 300,000.
			name: "case A",
			build: func(e *exoticTree) node {
				return e.root(e.canonical(300_000), e.canonical(700_000), e.canonical(500_000))
			},
			offsets: []int64{1_000, 400_000, 1_100_000},
		},
		{
			// Case B: five leaves under one root of span 14,692.
			name: "case B",
			build: func(e *exoticTree) node {
				return e.root(e.leaf(1_000), e.leaf(4_096), e.leaf(2_500), e.leaf(4_096), e.leaf(3_000))
			},
			offsets: []int64{4_096, 8_192},
		},
		{
			// Control C: the splitter's own tree over 1,500,000 bytes.
			name: "control C",
			build: func(e *exoticTree) node {
				return e.canonical(1_500_000)
			},
			offsets:     []int64{1_000, 400_000, 1_100_000},
			mustSucceed: true,
		},
		{
			// P01, minimal stall: span 8,193 over canonical(8,192) and a
			// one-byte leaf.
			name: "P01 minimal stall",
			build: func(e *exoticTree) node {
				return e.root(e.canonical(8_192), e.leaf(1))
			},
		},
		{
			// P02, minimal panic: a short leaf followed by a full one.
			name: "P02 minimal panic",
			build: func(e *exoticTree) node {
				return e.root(e.leaf(1_000), e.leaf(4_096))
			},
			offsets: []int64{2_000},
		},
		{
			name: "P03 case A",
			build: func(e *exoticTree) node {
				return e.root(e.canonical(300_000), e.canonical(700_000), e.canonical(500_000))
			},
			offsets: []int64{1_000, 400_000, 1_100_000},
		},
		{
			name: "P04 case B",
			build: func(e *exoticTree) node {
				return e.root(e.leaf(1_000), e.leaf(4_096), e.leaf(2_500), e.leaf(4_096), e.leaf(3_000))
			},
			offsets: []int64{4_096, 8_192},
		},
		{
			// P05: ReadAt at 4,096 fetches only child 1 and skips the short
			// child 0. The note calls this undetectable without fetching
			// the left siblings.
			name: "P05 residual",
			build: func(e *exoticTree) node {
				return e.root(e.leaf(1_000), e.leaf(4_096), e.leaf(3_500))
			},
			offsets:   []int64{4_096},
			mustError: true,
			skip:      map[string]string{"readat 4096": skipRangeRead},
		},
		{
			// P06, the smallest stall that passes the parent check: 132
			// chunks, span 524,289.
			name: "P06 132-chunk stall",
			build: func(e *exoticTree) node {
				return e.root(e.canonical(8_192), e.canonical(516_097))
			},
			offsets: []int64{8_192},
		},
		{
			// P07: a leaf whose payload (4,096) is longer than its span
			// (1,000); the bytes past the span must not reach the caller.
			name: "P07 junk leaf",
			build: func(e *exoticTree) node {
				return e.root(e.junkLeaf(1_000, 4_096), e.leaf(4_096))
			},
			offsets: []int64{0},
		},
		{
			// P08: a root whose span (3,000) is longer than its payload
			// (1,000) is read as an intermediate of 31.25 references.
			name: "P08 short leaf as root",
			build: func(e *exoticTree) node {
				return e.junkLeaf(3_000, 1_000)
			},
			offsets: []int64{0},
		},
		{
			name: "P09 short leaf as child",
			build: func(e *exoticTree) node {
				return e.root(e.leaf(4_096), e.junkLeaf(3_000, 1_000))
			},
			offsets: []int64{4_096},
		},
		{
			// P10: a root of span 5,000 with one reference to
			// canonical(5,000) and 8 random bytes after it.
			name: "P10 ragged root",
			build: func(e *exoticTree) node {
				return e.intermediate(e.random(8), e.canonical(5_000))
			},
			offsets: []int64{0},
		},
		{
			// P11: a child of span 1,000 with one reference to a 1,000-byte
			// leaf and 8 random bytes after it.
			name: "P11 ragged child",
			build: func(e *exoticTree) node {
				return e.root(e.leaf(4_096), e.intermediate(e.random(8), e.leaf(1_000)))
			},
			offsets:   []int64{4_096},
			mustError: true,
			skip:      map[string]string{"iterate": skipLeafFetch},
		},
		{
			// The wrapper tree, the shape TestJoinerTwoLevelsAcrossChunk
			// reads: canonical(524,288) and an intermediate of span 42 over
			// a 42-byte leaf. Read used to succeed while traversal missed the
			// leaf. The splitter never wraps a single chunk, so the tree is
			// rejected when read.
			name: "wrapper",
			build: func(e *exoticTree) node {
				return e.root(e.canonical(524_288), e.root(e.leaf(42)))
			},
			offsets:   []int64{524_288},
			mustError: true,
			skip:      map[string]string{"iterate": skipLeafFetch},
		},
	}
}

// TestJoinerExoticTrees runs the vectors of note 0072 through Read,
// ReadAt and IterateChunkAddresses.
func TestJoinerExoticTrees(t *testing.T) {
	t.Parallel()

	for i, v := range exoticVectors() {
		t.Run(v.name, func(t *testing.T) {
			t.Parallel()

			e := newExoticTree(t, 7200+int64(i))
			root := v.build(e)
			chunks := e.chunks()

			skip := func(t *testing.T, name string) {
				t.Helper()
				if reason, ok := v.skip[name]; ok {
					t.Skip(reason)
				}
			}

			t.Run("read", func(t *testing.T) {
				skip(t, "read")
				exoticReadLoop(t, e, root, v.mustSucceed, v.mustError)
			})
			for _, off := range v.offsets {
				name := fmt.Sprintf("readat %d", off)
				t.Run(name, func(t *testing.T) {
					skip(t, name)
					exoticReadAt(t, e, root, off, v.mustSucceed)
				})
			}
			t.Run("iterate", func(t *testing.T) {
				skip(t, "iterate")
				exoticIterate(t, e, root, chunks, v.mustSucceed)
			})
		})
	}
}

// runGuarded runs fn with a watchdog and converts a panic reaching the caller
// into a test failure.
func runGuarded(t *testing.T, fn func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				done <- fmt.Errorf("panic reached caller: %v", r)
			}
		}()
		done <- fn()
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(exoticTimeout):
		t.Fatalf("call did not return within %s", exoticTimeout)
		return nil
	}
}

var errPanic = errors.New("panic")

func checkErr(t *testing.T, err error, mustSucceed bool) {
	t.Helper()
	if err == nil {
		return
	}
	if mustSucceed {
		t.Fatalf("canonical tree: unexpected error: %v", err)
	}
	if bytes.HasPrefix([]byte(err.Error()), []byte("panic")) {
		t.Fatalf("%v: %v", errPanic, err)
	}
	if !errors.Is(err, joiner.ErrMalformedTrie) {
		t.Logf("error other than ErrMalformedTrie: %v", err)
	}
}

func exoticReadLoop(t *testing.T, e *exoticTree, root node, mustSucceed, mustError bool) {
	t.Helper()
	var got []byte
	err := runGuarded(t, func() error {
		j, _, err := joiner.New(e.ctx, e.store, e.store, root.addr, redundancy.NONE)
		if err != nil {
			return err
		}
		buf := make([]byte, swarm.ChunkSize)
		for {
			n, err := j.Read(buf)
			got = append(got, buf[:n]...)
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			if n == 0 {
				return fmt.Errorf("stall: Read returned (0, nil) at offset %d of %d", len(got), len(root.data))
			}
		}
	})
	if err != nil && bytes.HasPrefix([]byte(err.Error()), []byte("stall")) {
		t.Fatal(err)
	}
	checkErr(t, err, mustSucceed)
	if mustError && !errors.Is(err, joiner.ErrMalformedTrie) {
		t.Fatalf("got error %v, want %v", err, joiner.ErrMalformedTrie)
	}
	if err == nil && !bytes.Equal(got, root.data) {
		t.Fatalf("nil error with wrong data: got %d bytes, want %d", len(got), len(root.data))
	}
}

func exoticReadAt(t *testing.T, e *exoticTree, root node, off int64, mustSucceed bool) {
	t.Helper()
	end := min(off+swarm.ChunkSize, int64(len(root.data)))
	want := root.data[off:end]
	var got []byte
	err := runGuarded(t, func() error {
		j, _, err := joiner.New(e.ctx, e.store, e.store, root.addr, redundancy.NONE)
		if err != nil {
			return err
		}
		buf := make([]byte, swarm.ChunkSize)
		n, err := j.ReadAt(buf, off)
		got = buf[:n]
		if errors.Is(err, io.EOF) && n == len(want) {
			return nil
		}
		return err
	})
	checkErr(t, err, mustSucceed)
	if err != nil {
		return
	}
	if len(got) != len(want) {
		t.Fatalf("nil error with short read: got %d bytes, want %d", len(got), len(want))
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("nil error with wrong data at offset %d", off)
	}
}

func exoticIterate(t *testing.T, e *exoticTree, root node, chunks map[string]struct{}, mustSucceed bool) {
	t.Helper()
	seen := make(map[string]struct{})
	err := runGuarded(t, func() error {
		j, _, err := joiner.New(e.ctx, e.store, e.store, root.addr, redundancy.NONE)
		if err != nil {
			return err
		}
		return j.IterateChunkAddresses(func(addr swarm.Address) error {
			seen[addr.ByteString()] = struct{}{}
			return nil
		})
	})
	checkErr(t, err, mustSucceed)
	if err != nil {
		return
	}
	for c := range chunks {
		if _, ok := seen[c]; !ok {
			t.Fatalf("nil error after visiting %d of %d chunks", len(seen), len(chunks))
		}
	}
}

// TestJoinerExoticIterateShortRoot checks that the iteration rejects a root
// data chunk shorter than its span (P08), as Read and ReadAt do, instead of
// reporting it as a tree with nothing else to visit.
func TestJoinerExoticIterateShortRoot(t *testing.T) {
	t.Parallel()

	e := newExoticTree(t, 7200)
	root := e.junkLeaf(3_000, 1_000)

	j, _, err := joiner.New(e.ctx, e.store, e.store, root.addr, redundancy.NONE)
	if err != nil {
		t.Fatal(err)
	}
	err = j.IterateChunkAddresses(func(swarm.Address) error { return nil })
	if !errors.Is(err, joiner.ErrMalformedTrie) {
		t.Fatalf("got error %v, want %v", err, joiner.ErrMalformedTrie)
	}
}
