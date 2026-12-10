// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package e2e_test

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ethersphere/bee-diet/rpc-bench/e2e"
	"github.com/ethersphere/bee-diet/rpc-bench/internal/fixture"
	"github.com/ethersphere/bee-diet/rpc-bench/internal/store"
	"github.com/ethersphere/bee-diet/rpc-bench/rpc"
	"github.com/ethersphere/bee-diet/rpc-bench/transport"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

func TestInterleavedVerify(t *testing.T) {
	for _, spec := range rpcSpecs() {
		t.Run(spec.name, func(t *testing.T) {
			const workers = 8
			sess, err := e2e.OpenRPC(spec.fw, spec.kind, "put", workers, 0, t.TempDir(), true)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(sess.Close)
			if bad := exercise(t, sess.Call(), workers); bad != 0 {
				t.Fatalf("corrupted chunks: %d", bad)
			}
		})
	}
}

func TestE2EDirectMatchesRPC(t *testing.T) {
	const (
		n    = 1000
		seed = 0xD1EC7001
	)
	ctx := context.Background()
	for _, spec := range rpcSpecs() {
		t.Run(spec.name, func(t *testing.T) {
			dirD := t.TempDir()
			d, err := e2e.OpenDirect("put", 1, 0, dirD)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := d.Run(n, seed); err != nil {
				d.Close()
				t.Fatal(err)
			}
			d.Close()

			local, err := store.NewStorerStore(ctx, dirD)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = local.Close() })

			sess, err := e2e.OpenRPC(spec.fw, spec.kind, "put", 1, 0, t.TempDir(), true)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(sess.Close)
			var buf opBuf
			buf.data = make([]byte, fixture.DataSize)
			for i := range n {
				if err := oneRPC(ctx, sess.Call(), "put", 0, seed, uint64(i), &buf); err != nil {
					t.Fatal(err)
				}
			}
			for i := range n {
				fixture.FillAddress(&buf.addr, seed, uint64(i))
				ch, err := local.Get(ctx, swarm.NewAddress(buf.addr[:]))
				if err != nil {
					t.Fatalf("direct get %d: %v", i, err)
				}
				if err := fixture.Verify(ch, seed, uint64(i)); err != nil {
					t.Fatalf("direct chunk %d: %v", i, err)
				}
				gotAddr, gotData, release, err := sess.Call().Get(ctx, 0, buf.addr[:])
				if release != nil {
					defer release()
				}
				if err != nil {
					t.Fatalf("rpc get %d: %v", i, err)
				}
				if err := fixture.VerifyRaw(gotAddr, gotData, seed, uint64(i)); err != nil {
					t.Fatalf("rpc chunk %d: %v", i, err)
				}
				if !bytes.Equal(ch.Data(), gotData) {
					t.Fatalf("chunk %d differs between direct and rpc", i)
				}
			}
		})
	}
}

func TestDirectGet(t *testing.T) {
	d, err := e2e.OpenDirect("get", 2, 0, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	res, err := d.Run(64, 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.ElapsedNs <= 0 || res.P50Ns <= 0 {
		t.Fatalf("elapsed %d p50 %d", res.ElapsedNs, res.P50Ns)
	}
}

func TestNotFound(t *testing.T) {
	for _, spec := range rpcSpecs() {
		t.Run(spec.name, func(t *testing.T) {
			sess, err := e2e.OpenRPC(spec.fw, spec.kind, "put", 1, 0, t.TempDir(), true)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(sess.Close)
			var addr [fixture.AddressSize]byte
			fixture.FillAddress(&addr, 0xdead, 1)
			_, _, release, err := sess.Call().Get(context.Background(), 0, addr[:])
			if release != nil {
				release()
			}
			if err == nil || !strings.Contains(err.Error(), "not found") {
				t.Fatalf("got %v, want an error containing %q", err, "not found")
			}
		})
	}
}

type rpcSpec struct {
	name string
	fw   string
	kind transport.Kind
}

func rpcSpecs() []rpcSpec {
	return []rpcSpec{
		{name: "grpc-default-tcp", fw: rpc.FWDefault, kind: transport.KindTCP},
		{name: "grpc-default-uds", fw: rpc.FWDefault, kind: transport.KindUDS},
		{name: "grpc-default-shm-spin", fw: rpc.FWDefault, kind: transport.KindShmSpin},
		{name: "raw-uds", fw: rpc.FWRaw, kind: transport.KindUDS},
		{name: "raw-shm-spin", fw: rpc.FWRaw, kind: transport.KindShmSpin},
		{name: "grpc-vt-ref-uds", fw: rpc.FWRef, kind: transport.KindUDS},
	}
}

type opBuf struct {
	addr [fixture.AddressSize]byte
	data []byte
}

func exercise(t *testing.T, call rpc.Caller, workers int) int {
	t.Helper()
	const (
		nPer    = 32
		lag     = 4
		extra   = 200
		putSeed = 0xA11CE
	)
	ctx := context.Background()
	var bad atomic.Int64
	var errMu sync.Mutex
	var opErr error
	fail := func(err error) {
		if err == nil {
			return
		}
		errMu.Lock()
		if opErr == nil {
			opErr = err
		}
		errMu.Unlock()
	}
	check := func(worker int, index uint64, buf *opBuf) {
		fixture.FillAddress(&buf.addr, putSeed, index)
		gotAddr, gotData, release, err := call.Get(ctx, worker, buf.addr[:])
		if release != nil {
			defer release()
		}
		if err != nil {
			if strings.Contains(err.Error(), "not found") {
				bad.Add(1)
				return
			}
			fail(err)
			return
		}
		if fixture.VerifyRaw(gotAddr, gotData, putSeed, index) != nil {
			bad.Add(1)
		}
	}

	var wg sync.WaitGroup
	wg.Add(workers)
	for g := range workers {
		go func(g int) {
			defer wg.Done()
			var buf opBuf
			buf.data = make([]byte, fixture.DataSize)
			for k := range nPer {
				index := uint64(g + k*workers)
				fixture.FillAddress(&buf.addr, putSeed, index)
				fixture.FillData(buf.data, putSeed, index)
				if err := call.Put(ctx, g, buf.addr[:], buf.data); err != nil {
					fail(err)
					return
				}
				if k < lag {
					continue
				}
				check(g, uint64(g+(k-lag)*workers), &buf)
			}
		}(g)
	}
	wg.Wait()
	if opErr != nil {
		t.Fatal(opErr)
	}

	var buf opBuf
	buf.data = make([]byte, fixture.DataSize)
	for i := workers * nPer; i < workers*nPer+extra; i++ {
		fixture.FillAddress(&buf.addr, putSeed, uint64(i))
		fixture.FillData(buf.data, putSeed, uint64(i))
		if err := call.Put(ctx, 0, buf.addr[:], buf.data); err != nil {
			t.Fatal(err)
		}
	}
	for i := range workers * nPer {
		check(0, uint64(i), &buf)
	}
	return int(bad.Load())
}
