// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package rpc

import (
	"fmt"
	"sync"

	"google.golang.org/grpc/mem"

	"github.com/ethersphere/bee-diet/rpc-bench/pb"
)

// vtMessage is the generated vtprotobuf surface used by the codecs.
// Pointer receivers: gRPC passes *pb.PutRequest and the other messages.
type vtMessage interface {
	SizeVT() int
	MarshalToSizedBufferVT([]byte) (int, error)
	UnmarshalVT([]byte) error
	UnmarshalVTUnsafe([]byte) error
}

// vtCodec copies on unmarshal. The pooled receive buffer is released
// before Unmarshal returns, and the message owns its bytes.
type vtCodec struct{}

func (vtCodec) Name() string { return "proto" }

func (vtCodec) Marshal(v any) (mem.BufferSlice, error) {
	return marshalVT(v)
}

func (vtCodec) Unmarshal(data mem.BufferSlice, v any) error {
	msg, err := asVT(v)
	if err != nil {
		return err
	}
	buf := data.MaterializeToBuffer(mem.DefaultBufferPool())
	defer buf.Free()
	return msg.UnmarshalVT(buf.ReadOnlyData())
}

// unsafeCodec aliases the receive buffer and releases it before Unmarshal
// returns. A store that keeps the chunk then observes later RPCs. This is
// the negative control.
type unsafeCodec struct{}

func (unsafeCodec) Name() string { return "proto" }

func (unsafeCodec) Marshal(v any) (mem.BufferSlice, error) {
	return marshalVT(v)
}

func (unsafeCodec) Unmarshal(data mem.BufferSlice, v any) error {
	msg, err := asVT(v)
	if err != nil {
		return err
	}
	buf := data.MaterializeToBuffer(mem.DefaultBufferPool())
	defer buf.Free()
	return msg.UnmarshalVTUnsafe(buf.ReadOnlyData())
}

// refCodec aliases the receive buffer and keeps a reference until Release.
// The server calls Release after Put. With MemStore.CopyOnPut the only copy
// is the one the store makes, and it happens before the buffer returns to
// the pool. The caller must Release every message this codec unmarshals.
type refCodec struct {
	held sync.Map // message pointer -> mem.Buffer
}

func newRefCodec() *refCodec { return &refCodec{} }

func (c *refCodec) Name() string { return "proto" }

func (c *refCodec) Marshal(v any) (mem.BufferSlice, error) {
	return marshalVT(v)
}

func (c *refCodec) Unmarshal(data mem.BufferSlice, v any) error {
	msg, err := asVT(v)
	if err != nil {
		return err
	}
	var buf mem.Buffer
	if len(data) == 1 {
		data[0].Ref()
		buf = data[0]
	} else {
		buf = data.MaterializeToBuffer(mem.DefaultBufferPool())
	}
	if err := msg.UnmarshalVTUnsafe(buf.ReadOnlyData()); err != nil {
		buf.Free()
		return err
	}
	c.held.Store(v, buf)
	return nil
}

// Release returns the buffer held for v. A second call is a no-op.
func (c *refCodec) Release(v any) {
	if c == nil || v == nil {
		return
	}
	buf, ok := c.held.LoadAndDelete(v)
	if !ok {
		return
	}
	buf.(mem.Buffer).Free()
}

func asVT(v any) (vtMessage, error) {
	msg, ok := v.(vtMessage)
	if !ok {
		return nil, fmt.Errorf("rpc: %T is not a vt message", v)
	}
	return msg, nil
}

func marshalVT(v any) (mem.BufferSlice, error) {
	msg, err := asVT(v)
	if err != nil {
		return nil, err
	}
	size := msg.SizeVT()
	if mem.IsBelowBufferPoolingThreshold(size) {
		buf := make([]byte, size)
		n, err := msg.MarshalToSizedBufferVT(buf)
		if err != nil {
			return nil, err
		}
		if n != size {
			copy(buf[:n], buf[size-n:size])
			buf = buf[:n]
		}
		return mem.BufferSlice{mem.SliceBuffer(buf)}, nil
	}
	pool := mem.DefaultBufferPool()
	bp := pool.Get(size)
	raw := *bp
	if cap(raw) < size {
		pool.Put(bp)
		return nil, fmt.Errorf("rpc: buffer pool returned cap %d, want %d", cap(raw), size)
	}
	dst := raw[:size]
	n, err := msg.MarshalToSizedBufferVT(dst)
	if err != nil {
		pool.Put(bp)
		return nil, err
	}
	if n != size {
		copy(dst[:n], dst[size-n:size])
	}
	// Put requires a prefix of the slice Get returned, so the message occupies
	// the front of the pooled buffer and the capacity stays reusable.
	*bp = raw[:n]
	return mem.BufferSlice{mem.NewBuffer(bp, pool)}, nil
}

// Compile-time check that the generated messages satisfy the codec.
var (
	_ vtMessage = (*pb.PutRequest)(nil)
	_ vtMessage = (*pb.PutResponse)(nil)
	_ vtMessage = (*pb.GetRequest)(nil)
	_ vtMessage = (*pb.GetResponse)(nil)
)
