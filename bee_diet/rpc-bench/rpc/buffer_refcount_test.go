// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package rpc_test

import (
	"testing"
	"unsafe"

	"google.golang.org/grpc/mem"
)

// ledgerPool is a deterministic stand-in for grpc's buffer pool. grpc's own
// Free decides whether to call Put. The default pool is a sync.Pool, which can
// drop a returned buffer, so a withheld address would be indistinguishable
// from "the pool threw it away".
type ledgerPool struct {
	free []*[]byte
}

func (p *ledgerPool) Get(length int) *[]byte {
	if n := len(p.free); n > 0 {
		b := p.free[n-1]
		p.free = p.free[:n-1]
		*b = (*b)[:length]
		return b
	}
	buf := make([]byte, length)
	return &buf
}

func (p *ledgerPool) Put(b *[]byte) {
	p.free = append(p.free, b)
}

func (p *ledgerPool) has(region unsafe.Pointer) bool {
	for _, b := range p.free {
		if sliceRegion(*b) == region {
			return true
		}
	}
	return false
}

func sliceRegion(b []byte) unsafe.Pointer {
	return unsafe.Pointer(unsafe.SliceData(b))
}

func fill(b []byte, v byte) {
	for i := range b {
		b[i] = v
	}
}

func allSet(b []byte, v byte) bool {
	for _, x := range b {
		if x != v {
			return false
		}
	}
	return true
}

// TestHeldRefSkipsBufferRegion checks the refcount rule used by a codec that
// keeps a frame buffer alive: while the count is above zero, grpc's Free does
// not return that array to the pool, so later Gets write elsewhere. The same
// array is handed out again only after the last Free.
func TestHeldRefSkipsBufferRegion(t *testing.T) {
	const (
		size   = 4096
		mark   = 0x5A
		spares = 3
	)
	if mem.IsBelowBufferPoolingThreshold(size) {
		t.Fatal("buffer is below the pooling threshold, so NewBuffer would not refcount it")
	}

	pool := &ledgerPool{}
	for i := range spares {
		b := pool.Get(size)
		fill(*b, byte(0x10+i))
		pool.Put(b)
	}

	held := pool.Get(size)
	fill(*held, mark)
	region := sliceRegion(*held)
	buf := mem.NewBuffer(held, pool)

	// Same sequence as unmarshal with an extra codec ref: the transport ref
	// and the codec ref, then the transport ref is dropped. One ref remains.
	buf.Ref()
	buf.Free()

	if pool.has(region) {
		t.Fatal("buffer was returned to the pool while a ref is still held")
	}
	if !allSet(*held, mark) {
		t.Fatal("buffer changed when the transport ref was dropped")
	}

	// Free slots exist. Each one must be a different region, and writing it
	// must leave the held region intact.
	written := make([]unsafe.Pointer, 0, spares)
	for i := range spares {
		got := pool.Get(size)
		gotRegion := sliceRegion(*got)
		if gotRegion == region {
			t.Fatal("Get returned the held region while other free buffers existed")
		}
		fill(*got, byte(0xA0+i))
		if !allSet(*held, mark) {
			t.Fatal("write to a free buffer modified the held region")
		}
		written = append(written, gotRegion)
	}

	// The free list is empty. A further Get has to allocate. Reusing the held
	// region here would mean the ref did not keep it out of circulation.
	fresh := pool.Get(size)
	freshRegion := sliceRegion(*fresh)
	if freshRegion == region {
		t.Fatal("Get reused the held region after the free list was empty")
	}
	for _, prev := range written {
		if freshRegion == prev {
			t.Fatal("Get after the free list was empty returned an already handed out region")
		}
	}
	fill(*fresh, 0xEE)
	if !allSet(*held, mark) {
		t.Fatal("write to a newly allocated buffer modified the held region")
	}

	// The last ref is what returns the array. The next Get must be that same
	// region, and a write must finally change it.
	buf.Free()
	if !pool.has(region) {
		t.Fatal("last Free did not return the buffer to the pool")
	}
	reused := pool.Get(size)
	if sliceRegion(*reused) != region {
		t.Fatal("Get after the last Free did not return the previously held region")
	}
	fill(*reused, 0xFF)
	if allSet(*held, mark) {
		t.Fatal("write after the last Free left the previously held region unchanged")
	}
}
