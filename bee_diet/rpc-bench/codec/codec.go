// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package codec compares ways to turn one chunk into bytes and back.
// There is no transport and no RPC here.
package codec

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"unsafe"

	"google.golang.org/protobuf/proto"

	"github.com/ethersphere/bee-diet/rpc-bench/internal/fixture"
	"github.com/ethersphere/bee-diet/rpc-bench/pb"
	"github.com/ethersphere/bee-diet/rpc-bench/pbgogo"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

var (
	errShort = errors.New("codec: short message")
	errSize  = errors.New("codec: unexpected size")
	errAlign = errors.New("codec: misaligned wire")
)

// wireChunk is the raw-unsafe layout. It is little-endian and has no padding
// between Addr and Len: Addr is 32 bytes, so Len starts at a 4-byte boundary.
type wireChunk struct {
	Addr [fixture.AddressSize]byte
	Len  uint32
	Data [fixture.DataSize]byte
}

type variant struct {
	name         string
	newEncoder   func() func(swarm.Chunk) ([]byte, error)
	newDecoder   func() func([]byte) (swarm.Chunk, error)
	aliasesInput bool
	// reuseDecoder reports that a second decode with the same decoder can
	// overwrite a previously returned chunk (pooled buffers).
	reuseDecoder bool
}

func variants() []variant {
	out := []variant{
		{name: "pbgo", newEncoder: pbgoEncode, newDecoder: pbgoDecode},
		{name: "pbgo-reuse", newEncoder: pbgoReuseEncode, newDecoder: pbgoReuseDecode},
		{name: "gogo", newEncoder: gogoEncode, newDecoder: gogoDecode},
		{name: "vt", newEncoder: vtEncode, newDecoder: vtDecode},
		{name: "vt-pool", newEncoder: vtPoolEncode, newDecoder: vtPoolDecode, reuseDecoder: true},
		{name: "vt-pool-nocopy", newEncoder: vtPoolEncode, newDecoder: vtPoolNoCopyDecode, aliasesInput: true, reuseDecoder: true},
		{name: "vt-unsafe", newEncoder: vtEncode, newDecoder: vtUnsafeDecode, aliasesInput: true},
		{name: "raw", newEncoder: rawEncode, newDecoder: rawDecode},
		{name: "raw-alias", newEncoder: rawEncode, newDecoder: rawAliasDecode, aliasesInput: true},
		{name: "raw-unsafe", newEncoder: rawEncode, newDecoder: rawUnsafeDecode, aliasesInput: true},
		{name: "json", newEncoder: jsonEncode, newDecoder: jsonDecode},
	}
	for i := range out {
		dec := out[i].newDecoder
		out[i].newDecoder = func() func([]byte) (swarm.Chunk, error) {
			fn := dec()
			return func(wire []byte) (swarm.Chunk, error) {
				if len(wire) == 0 {
					return nil, errShort
				}
				return fn(wire)
			}
		}
	}
	return out
}

func chunkFrom(addr, data []byte) (swarm.Chunk, error) {
	if len(addr) != fixture.AddressSize || len(data) != fixture.DataSize {
		return nil, errSize
	}
	return swarm.NewChunk(swarm.NewAddress(addr), data), nil
}

func checkChunk(ch swarm.Chunk) error {
	if ch == nil || len(ch.Address().Bytes()) != fixture.AddressSize || len(ch.Data()) != fixture.DataSize {
		return errSize
	}
	return nil
}

func pbgoEncode() func(swarm.Chunk) ([]byte, error) {
	return func(ch swarm.Chunk) ([]byte, error) {
		if err := checkChunk(ch); err != nil {
			return nil, err
		}
		return proto.Marshal(&pb.PutRequest{Address: ch.Address().Bytes(), Data: ch.Data()})
	}
}

func pbgoDecode() func([]byte) (swarm.Chunk, error) {
	return func(wire []byte) (swarm.Chunk, error) {
		msg := new(pb.PutRequest)
		if err := proto.Unmarshal(wire, msg); err != nil {
			return nil, err
		}
		return chunkFrom(msg.Address, msg.Data)
	}
}

func pbgoReuseEncode() func(swarm.Chunk) ([]byte, error) {
	msg := &pb.PutRequest{}
	buf := make([]byte, 0, 8192)
	return func(ch swarm.Chunk) ([]byte, error) {
		if err := checkChunk(ch); err != nil {
			return nil, err
		}
		msg.Address = ch.Address().Bytes()
		msg.Data = ch.Data()
		var err error
		buf, err = proto.MarshalOptions{}.MarshalAppend(buf[:0], msg)
		return buf, err
	}
}

func pbgoReuseDecode() func([]byte) (swarm.Chunk, error) {
	msg := &pb.PutRequest{}
	return func(wire []byte) (swarm.Chunk, error) {
		if err := proto.Unmarshal(wire, msg); err != nil {
			return nil, err
		}
		return chunkFrom(msg.Address, msg.Data)
	}
}

func gogoEncode() func(swarm.Chunk) ([]byte, error) {
	msg := &pbgogo.PutRequest{}
	buf := make([]byte, 0, 8192)
	return func(ch swarm.Chunk) ([]byte, error) {
		if err := checkChunk(ch); err != nil {
			return nil, err
		}
		msg.Address = ch.Address().Bytes()
		msg.Data = ch.Data()
		size := msg.Size()
		if cap(buf) < size {
			buf = make([]byte, size)
		}
		buf = buf[:size]
		n, err := msg.MarshalTo(buf)
		if err != nil {
			return nil, err
		}
		return buf[:n], nil
	}
}

func gogoDecode() func([]byte) (swarm.Chunk, error) {
	msg := &pbgogo.PutRequest{}
	return func(wire []byte) (swarm.Chunk, error) {
		// An empty buffer is a successful unmarshal of an empty message and
		// would leave the previous chunk in place.
		if len(wire) == 0 {
			return nil, errShort
		}
		msg.Reset()
		if err := msg.Unmarshal(wire); err != nil {
			return nil, err
		}
		return chunkFrom(msg.Address, msg.Data)
	}
}

func vtMarshal(msg *pb.PutRequest, buf []byte) ([]byte, error) {
	size := msg.SizeVT()
	if cap(buf) < size {
		buf = make([]byte, size)
	}
	buf = buf[:size]
	n, err := msg.MarshalToSizedBufferVT(buf)
	if err != nil {
		return nil, err
	}
	return buf[len(buf)-n:], nil
}

func vtEncode() func(swarm.Chunk) ([]byte, error) {
	msg := &pb.PutRequest{}
	buf := make([]byte, 0, 8192)
	return func(ch swarm.Chunk) ([]byte, error) {
		if err := checkChunk(ch); err != nil {
			return nil, err
		}
		msg.Address = ch.Address().Bytes()
		msg.Data = ch.Data()
		out, err := vtMarshal(msg, buf)
		buf = out
		return out, err
	}
}

func vtDecode() func([]byte) (swarm.Chunk, error) {
	return func(wire []byte) (swarm.Chunk, error) {
		msg := &pb.PutRequest{}
		if err := msg.UnmarshalVT(wire); err != nil {
			return nil, err
		}
		return chunkFrom(msg.Address, msg.Data)
	}
}

func vtPoolEncode() func(swarm.Chunk) ([]byte, error) {
	buf := make([]byte, 0, 8192)
	return func(ch swarm.Chunk) ([]byte, error) {
		if err := checkChunk(ch); err != nil {
			return nil, err
		}
		msg := pb.PutRequestFromVTPool()
		// Copy into the pooled buffers. Storing the caller's slices and then
		// ReturnToVTPool keeps those slices alive inside the pool, so a later
		// UnmarshalVT overwrites the caller's chunk.
		msg.Address = append(msg.Address[:0], ch.Address().Bytes()...)
		msg.Data = append(msg.Data[:0], ch.Data()...)
		out, err := vtMarshal(msg, buf)
		buf = out
		msg.ReturnToVTPool()
		return out, err
	}
}

func vtPoolDecode() func([]byte) (swarm.Chunk, error) {
	return func(wire []byte) (swarm.Chunk, error) {
		msg := pb.PutRequestFromVTPool()
		if err := msg.UnmarshalVT(wire); err != nil {
			msg.ReturnToVTPool()
			return nil, err
		}
		// ResetVT keeps the backing array. Copy before the message goes back,
		// or the next UnmarshalVT overwrites this chunk.
		addr := append([]byte(nil), msg.Address...)
		data := append([]byte(nil), msg.Data...)
		msg.ReturnToVTPool()
		return chunkFrom(addr, data)
	}
}

func vtPoolNoCopyDecode() func([]byte) (swarm.Chunk, error) {
	// One pinned message. sync.Pool does not promise that Get returns the
	// object just Put, so Put/Get would make this negative control flaky.
	msg := pb.PutRequestFromVTPool()
	return func(wire []byte) (swarm.Chunk, error) {
		if err := msg.UnmarshalVT(wire); err != nil {
			return nil, err
		}
		return chunkFrom(msg.Address, msg.Data)
	}
}

func vtUnsafeDecode() func([]byte) (swarm.Chunk, error) {
	return func(wire []byte) (swarm.Chunk, error) {
		msg := &pb.PutRequest{}
		if err := msg.UnmarshalVTUnsafe(wire); err != nil {
			return nil, err
		}
		return chunkFrom(msg.Address, msg.Data)
	}
}

func rawEncode() func(swarm.Chunk) ([]byte, error) {
	buf := make([]byte, int(unsafe.Sizeof(wireChunk{})))
	return func(ch swarm.Chunk) ([]byte, error) {
		if err := checkChunk(ch); err != nil {
			return nil, err
		}
		copy(buf[:fixture.AddressSize], ch.Address().Bytes())
		binary.LittleEndian.PutUint32(buf[fixture.AddressSize:fixture.AddressSize+4], uint32(len(ch.Data())))
		copy(buf[fixture.AddressSize+4:], ch.Data())
		return buf, nil
	}
}

func rawDecode() func([]byte) (swarm.Chunk, error) {
	return func(wire []byte) (swarm.Chunk, error) {
		addr, data, err := rawParts(wire)
		if err != nil {
			return nil, err
		}
		return chunkFrom(append([]byte(nil), addr...), append([]byte(nil), data...))
	}
}

func rawAliasDecode() func([]byte) (swarm.Chunk, error) {
	return func(wire []byte) (swarm.Chunk, error) {
		addr, data, err := rawParts(wire)
		if err != nil {
			return nil, err
		}
		return chunkFrom(addr, data)
	}
}

func rawUnsafeDecode() func([]byte) (swarm.Chunk, error) {
	return func(wire []byte) (swarm.Chunk, error) {
		if !littleEndian() {
			return nil, errors.New("codec: raw-unsafe requires little-endian")
		}
		if len(wire) < int(unsafe.Sizeof(wireChunk{})) {
			return nil, errShort
		}
		if uintptr(unsafe.Pointer(&wire[0]))%unsafe.Alignof(wireChunk{}) != 0 {
			return nil, errAlign
		}
		wc := (*wireChunk)(unsafe.Pointer(&wire[0]))
		if wc.Len != uint32(fixture.DataSize) {
			return nil, errSize
		}
		return chunkFrom(wc.Addr[:], wc.Data[:wc.Len])
	}
}

func littleEndian() bool {
	var buf [2]byte
	binary.NativeEndian.PutUint16(buf[:], 1)
	return buf[0] == 1
}

func rawParts(wire []byte) (addr, data []byte, err error) {
	if len(wire) < fixture.AddressSize+4 {
		return nil, nil, errShort
	}
	n := binary.LittleEndian.Uint32(wire[fixture.AddressSize : fixture.AddressSize+4])
	if n != uint32(fixture.DataSize) || len(wire) < fixture.AddressSize+4+int(n) {
		return nil, nil, errSize
	}
	off := fixture.AddressSize + 4
	return wire[:fixture.AddressSize], wire[off : off+int(n)], nil
}

type jsonChunk struct {
	Address []byte `json:"address"`
	Data    []byte `json:"data"`
}

func jsonEncode() func(swarm.Chunk) ([]byte, error) {
	return func(ch swarm.Chunk) ([]byte, error) {
		if err := checkChunk(ch); err != nil {
			return nil, err
		}
		return json.Marshal(jsonChunk{Address: ch.Address().Bytes(), Data: ch.Data()})
	}
}

func jsonDecode() func([]byte) (swarm.Chunk, error) {
	return func(wire []byte) (swarm.Chunk, error) {
		var msg jsonChunk
		if err := json.Unmarshal(wire, &msg); err != nil {
			return nil, err
		}
		return chunkFrom(msg.Address, msg.Data)
	}
}
