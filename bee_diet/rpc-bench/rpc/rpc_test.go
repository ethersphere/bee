// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package rpc_test

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ethersphere/bee-diet/rpc-bench/internal/fixture"
	"github.com/ethersphere/bee-diet/rpc-bench/rpc"
	"github.com/ethersphere/bee-diet/rpc-bench/transport"
)

func TestInterleavedVerify(t *testing.T) {
	for _, fw := range append(rpc.Frameworks(), rpc.FWUnsafe) {
		for _, kind := range rpc.Transports(fw) {
			t.Run(fw+"/"+string(kind), func(t *testing.T) {
				if fw == rpc.FWUnsafe {
					skipUnsafeUnderRace(t)
				}
				const workers = 8
				sess, err := rpc.Open(fw, kind, "put", workers, true)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(sess.Close)
				bad := exercise(t, sess, workers)
				if fw == rpc.FWUnsafe {
					if bad == 0 {
						t.Fatal("grpc-vt-unsafe kept every chunk intact; the corruption check is too weak")
					}
					return
				}
				if bad != 0 {
					t.Fatalf("corrupted chunks: %d", bad)
				}
			})
		}
	}
}

func TestFrameworkErrors(t *testing.T) {
	for _, fw := range append(rpc.Frameworks(), rpc.FWUnsafe) {
		kind := transport.KindUDS
		if fw == rpc.FWDefault {
			kind = transport.KindBufconn
		}
		t.Run(fw+"/"+string(kind), func(t *testing.T) {
			if fw == rpc.FWUnsafe {
				skipUnsafeUnderRace(t)
			}
			sess, err := rpc.Open(fw, kind, "put", 1, true)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(sess.Close)
			var addr [fixture.AddressSize]byte
			fixture.FillAddress(&addr, 0xdead, 1)
			_, _, release, err := sess.Get(context.Background(), 0, addr[:])
			if release != nil {
				release()
			}
			if err == nil || !strings.Contains(err.Error(), "not found") {
				t.Fatalf("got %v, want an error containing %q", err, "not found")
			}
		})
	}
}

func exercise(t *testing.T, sess *rpc.Session, workers int) int {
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
		gotAddr, gotData, release, err := sess.Get(ctx, worker, buf.addr[:])
		if release != nil {
			defer release()
		}
		if err != nil {
			// A missing chunk is the address half of the same corruption:
			// the key was taken from a buffer a later RPC had already reused.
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
				if err := sess.Put(ctx, g, buf.addr[:], buf.data); err != nil {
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
		if err := sess.Put(ctx, 0, buf.addr[:], buf.data); err != nil {
			t.Fatal(err)
		}
	}
	for i := range workers * nPer {
		check(0, uint64(i), &buf)
	}
	return int(bad.Load())
}
