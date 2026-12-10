// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fixture_test

import (
	"testing"

	"github.com/ethersphere/bee-diet/rpc-bench/internal/fixture"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

func TestFillDeterministic(t *testing.T) {
	a := fixture.Chunk(7, 9)
	b := fixture.Chunk(7, 9)
	if !a.Address().Equal(b.Address()) {
		t.Fatal("address differs for the same seed and index")
	}
	if string(a.Data()) != string(b.Data()) {
		t.Fatal("data differs for the same seed and index")
	}
	other := fixture.Chunk(7, 10)
	if a.Address().Equal(other.Address()) {
		t.Fatal("index does not change the address")
	}
}

func TestVerify(t *testing.T) {
	const seed, index = 3, 11
	ch := fixture.Chunk(seed, index)
	if err := fixture.Verify(ch, seed, index); err != nil {
		t.Fatal(err)
	}
	if err := fixture.VerifyRaw(ch.Address().Bytes(), ch.Data(), seed, index); err != nil {
		t.Fatal(err)
	}

	bad := swarm.NewChunk(ch.Address(), append([]byte(nil), ch.Data()...))
	bad.Data()[swarm.SpanSize] ^= 0xff
	if err := fixture.Verify(bad, seed, index); err == nil {
		t.Fatal("corrupted data was accepted")
	}

	var addr [fixture.AddressSize]byte
	copy(addr[:], ch.Address().Bytes())
	addr[31] ^= 0xff
	if err := fixture.VerifyRaw(addr[:], ch.Data(), seed, index); err == nil {
		t.Fatal("corrupted address was accepted")
	}
}

func TestFillNoAlloc(t *testing.T) {
	var addr [fixture.AddressSize]byte
	data := make([]byte, fixture.DataSize)
	allocs := testing.AllocsPerRun(1000, func() {
		fixture.FillAddress(&addr, 1, 2)
		fixture.FillData(data, 1, 2)
	})
	if allocs != 0 {
		t.Fatalf("Fill allocs = %v, want 0", allocs)
	}
}

func BenchmarkFixtureFill(b *testing.B) {
	var addr [fixture.AddressSize]byte
	data := make([]byte, fixture.DataSize)
	b.ReportAllocs()
	b.SetBytes(fixture.DataSize)
	for i := 0; b.Loop(); i++ {
		fixture.FillAddress(&addr, 1, uint64(i))
		fixture.FillData(data, 1, uint64(i))
	}
	if addr[0] == 0 && data[0] == 0 && data[fixture.DataSize-1] == 0 {
		b.Fatal("fill produced an all-zero chunk")
	}
}
