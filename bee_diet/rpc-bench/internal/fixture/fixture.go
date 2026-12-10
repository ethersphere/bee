// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package fixture builds synthetic chunks for the RPC benchmarks.
// Addresses are not BMT hashes: chunkstore.Put does not check them, and
// generation must be allocation-free inside the measured loop.
package fixture

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/ethersphere/bee/v2/pkg/swarm"
)

const (
	AddressSize = swarm.HashSize
	DataSize    = swarm.ChunkWithSpanSize
)

var (
	errAddress = errors.New("fixture: address mismatch")
	errData    = errors.New("fixture: data mismatch")
)

// FillAddress writes the address of chunk (seed, index) into dst.
func FillAddress(dst *[AddressSize]byte, seed, index uint64) {
	binary.BigEndian.PutUint64(dst[:8], seed)
	binary.BigEndian.PutUint64(dst[8:16], index)
	writeUint64s(dst[16:], seed^0xA5A5A5A5A5A5A5A5, index)
}

// FillData writes the data of chunk (seed, index) into dst.
// len(dst) must be DataSize.
func FillData(dst []byte, seed, index uint64) {
	if len(dst) != DataSize {
		panic(fmt.Sprintf("fixture: FillData len %d want %d", len(dst), DataSize))
	}
	binary.LittleEndian.PutUint64(dst[:swarm.SpanSize], swarm.ChunkSize)
	writeUint64s(dst[swarm.SpanSize:], seed, index)
}

// Chunk allocates and returns chunk (seed, index).
func Chunk(seed, index uint64) swarm.Chunk {
	var addr [AddressSize]byte
	FillAddress(&addr, seed, index)
	data := make([]byte, DataSize)
	FillData(data, seed, index)
	return swarm.NewChunk(swarm.NewAddress(addr[:]), data)
}

// Verify reports an error when ch is not chunk (seed, index).
func Verify(ch swarm.Chunk, seed, index uint64) error {
	if ch == nil {
		return errors.New("fixture: nil chunk")
	}
	return VerifyRaw(ch.Address().Bytes(), ch.Data(), seed, index)
}

// VerifyRaw is Verify for raw address and data slices.
func VerifyRaw(addr, data []byte, seed, index uint64) error {
	var wantAddr [AddressSize]byte
	FillAddress(&wantAddr, seed, index)
	if len(addr) != AddressSize || string(addr) != string(wantAddr[:]) {
		return errAddress
	}
	wantData := make([]byte, DataSize)
	FillData(wantData, seed, index)
	if len(data) != DataSize || string(data) != string(wantData) {
		return errData
	}
	return nil
}

func writeUint64s(dst []byte, seed, index uint64) {
	x := seed ^ (index * 0x9E3779B97F4A7C15)
	if x == 0 {
		x = 0x6A09E667F3BCC909
	}
	for off := 0; off+8 <= len(dst); off += 8 {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
		binary.LittleEndian.PutUint64(dst[off:off+8], x)
	}
	if rem := len(dst) % 8; rem != 0 {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
		var tmp [8]byte
		binary.LittleEndian.PutUint64(tmp[:], x)
		off := len(dst) - rem
		copy(dst[off:], tmp[:rem])
	}
}
