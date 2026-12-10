// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package codec

import (
	"testing"
	"unsafe"

	"github.com/ethersphere/bee-diet/rpc-bench/internal/fixture"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

const benchSeed = 42

var (
	benchSink  []byte
	benchChunk swarm.Chunk
)

func TestRoundTrip(t *testing.T) {
	chunks := testChunks()
	for _, v := range variants() {
		t.Run(v.name, func(t *testing.T) {
			if v.name == "raw-unsafe" && !littleEndian() {
				t.Skip("raw-unsafe is little-endian only")
			}
			enc := v.newEncoder()
			dec := v.newDecoder()
			for i, ch := range chunks {
				wire, err := enc(ch)
				if err != nil {
					t.Fatal(err)
				}
				wire = append([]byte(nil), wire...)
				got, err := dec(wire)
				if err != nil {
					t.Fatalf("decode %d: %v", i, err)
				}
				if err := fixture.Verify(got, benchSeed, uint64(i)); err != nil {
					t.Fatalf("chunk %d: %v", i, err)
				}
			}
			for _, wire := range [][]byte{nil, {}, {1, 2, 3}} {
				if _, err := dec(wire); err == nil {
					t.Fatalf("short message %d bytes was accepted", len(wire))
				}
			}
		})
	}
}

func TestAliasingVariantsShareInputBuffer(t *testing.T) {
	a := fixture.Chunk(benchSeed, 1)
	b := fixture.Chunk(benchSeed, 2)
	for _, v := range variants() {
		t.Run(v.name, func(t *testing.T) {
			if v.name == "raw-unsafe" && !littleEndian() {
				t.Skip("raw-unsafe is little-endian only")
			}
			enc := v.newEncoder()
			dec := v.newDecoder()
			wireA, err := enc(a)
			if err != nil {
				t.Fatal(err)
			}
			w := append([]byte(nil), wireA...)
			got, err := dec(w)
			if err != nil {
				t.Fatal(err)
			}
			wireB, err := enc(b)
			if err != nil {
				t.Fatal(err)
			}
			ownedB := append([]byte(nil), wireB...)
			if v.reuseDecoder {
				if _, err := dec(ownedB); err != nil {
					t.Fatal(err)
				}
			} else {
				if len(ownedB) != len(w) {
					t.Fatalf("wire length %d then %d", len(w), len(ownedB))
				}
				copy(w, ownedB)
			}
			err = fixture.Verify(got, benchSeed, 1)
			if v.aliasesInput {
				if err == nil {
					t.Fatal("aliased chunk survived a reused buffer; the check would miss a real bug")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRawUnsafeMisaligned(t *testing.T) {
	if !littleEndian() {
		t.Skip("raw-unsafe is little-endian only")
	}
	enc := rawEncode()
	wire, err := enc(fixture.Chunk(1, 1))
	if err != nil {
		t.Fatal(err)
	}
	shifted := make([]byte, len(wire)+1)
	copy(shifted[1:], wire)
	dec := rawUnsafeDecode()
	if _, err := dec(shifted[1:]); err == nil {
		t.Fatal("misaligned wire was accepted")
	}
}

func TestJSONWireSize(t *testing.T) {
	wire, err := jsonEncode()(fixture.Chunk(1, 1))
	if err != nil {
		t.Fatal(err)
	}
	if len(wire) <= 4*fixture.DataSize/3 {
		t.Fatalf("json wire %d bytes, want more than %d", len(wire), 4*fixture.DataSize/3)
	}
}

func TestRawUnsafeLayout(t *testing.T) {
	if unsafe.Sizeof(wireChunk{}) != uintptr(fixture.AddressSize+4+fixture.DataSize) {
		t.Fatalf("wireChunk size %d has padding", unsafe.Sizeof(wireChunk{}))
	}
}

func BenchmarkCodec(b *testing.B) {
	chunks := testChunks()
	for _, v := range variants() {
		b.Run("codec="+v.name, func(b *testing.B) {
			if v.name == "raw-unsafe" && !littleEndian() {
				b.Skip("raw-unsafe is little-endian only")
			}
			b.Run("dir=encode", func(b *testing.B) { benchEncode(b, v, chunks) })
			b.Run("dir=decode", func(b *testing.B) { benchDecode(b, v, chunks) })
		})
	}
}

func benchEncode(b *testing.B, v variant, chunks []swarm.Chunk) {
	b.Helper()
	enc := v.newEncoder()
	var err error
	benchSink, err = enc(chunks[0])
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.SetBytes(fixture.DataSize)
	for i := 0; b.Loop(); i++ {
		benchSink, err = enc(chunks[i%len(chunks)])
		if err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(len(benchSink)), "wire-B/op")
	if err := verifyEncoded(v, chunks); err != nil {
		b.Fatal(err)
	}
}

func benchDecode(b *testing.B, v variant, chunks []swarm.Chunk) {
	b.Helper()
	wires, err := encoded(v, chunks)
	if err != nil {
		b.Fatal(err)
	}
	dec := v.newDecoder()
	benchChunk, err = dec(wires[0])
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.SetBytes(fixture.DataSize)
	for i := 0; b.Loop(); i++ {
		benchChunk, err = dec(wires[i%len(wires)])
		if err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(len(wires[0])), "wire-B/op")
	if err := fixture.Verify(benchChunk, benchSeed, uint64((b.N-1)%len(chunks))); err != nil && !v.aliasesInput {
		b.Fatal(err)
	}
}

func verifyEncoded(v variant, chunks []swarm.Chunk) error {
	enc := v.newEncoder()
	dec := v.newDecoder()
	for i, ch := range chunks {
		wire, err := enc(ch)
		if err != nil {
			return err
		}
		// Copy: encoders reuse their buffer, and aliasing decoders point into it.
		wire = append([]byte(nil), wire...)
		got, err := dec(wire)
		if err != nil {
			return err
		}
		if v.aliasesInput && !v.reuseDecoder {
			continue
		}
		if v.reuseDecoder && v.aliasesInput {
			continue
		}
		if err := fixture.Verify(got, benchSeed, uint64(i)); err != nil {
			return err
		}
		_ = ch
	}
	return nil
}

func encoded(v variant, chunks []swarm.Chunk) ([][]byte, error) {
	enc := v.newEncoder()
	wires := make([][]byte, len(chunks))
	for i, ch := range chunks {
		wire, err := enc(ch)
		if err != nil {
			return nil, err
		}
		wires[i] = append([]byte(nil), wire...)
	}
	return wires, nil
}

func testChunks() []swarm.Chunk {
	chunks := make([]swarm.Chunk, 1024)
	for i := range chunks {
		chunks[i] = fixture.Chunk(benchSeed, uint64(i))
	}
	return chunks
}
