// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package rpc_test

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ethersphere/bee-diet/rpc-bench/internal/fixture"
	"github.com/ethersphere/bee-diet/rpc-bench/internal/harness"
	"github.com/ethersphere/bee-diet/rpc-bench/rpc"
	"github.com/ethersphere/bee-diet/rpc-bench/transport"
)

const warmupSeed = 0x7770

var benchSeeds atomic.Uint64

func BenchmarkRPC(b *testing.B) {
	for _, fw := range rpc.Frameworks() {
		b.Run("fw="+fw, func(b *testing.B) {
			for _, kind := range rpc.Transports(fw) {
				b.Run("tr="+string(kind), func(b *testing.B) {
					for _, op := range []string{"put", "get"} {
						b.Run("op="+op, func(b *testing.B) {
							for _, c := range rpc.Concurrencies(fw) {
								b.Run(fmt.Sprintf("c=%d", c), func(b *testing.B) {
									benchRPC(b, fw, kind, op, c)
								})
							}
						})
					}
				})
			}
		})
	}
}

func benchRPC(b *testing.B, fw string, kind transport.Kind, op string, workers int) {
	b.Helper()
	b.ReportAllocs()

	sess, err := rpc.Open(fw, kind, op, workers, false)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(sess.Close)

	ctx := context.Background()
	slots := make([]opBuf, workers)
	for i := range slots {
		slots[i].data = make([]byte, fixture.DataSize)
	}
	if err := warmup(ctx, sess, op, slots); err != nil {
		b.Fatal(err)
	}

	var srvBefore harness.Snapshot
	if proc := sess.Child(); proc != nil {
		srvBefore, err = proc.Snapshot()
		if err != nil {
			b.Fatal(err)
		}
	}
	cliBefore := harness.TakeSnapshot()
	seed := 0xB0000000 + benchSeeds.Add(1)
	lats := harness.RunOps(b, workers, func(w, i int) error {
		return oneOp(ctx, sess, op, w, seed, uint64(i), &slots[w])
	})
	elapsed := b.Elapsed()
	cliAfter := harness.TakeSnapshot()
	var srvDelta *harness.Delta
	if proc := sess.Child(); proc != nil {
		srvAfter, err := proc.Snapshot()
		if err != nil {
			b.Fatal(err)
		}
		d := srvAfter.Sub(srvBefore)
		srvDelta = &d
	}
	b.SetBytes(fixture.DataSize)
	harness.ReportLatencies(b, &lats)
	harness.ReportThroughput(b, b.N, elapsed)
	harness.ReportProcessMetrics(b, b.N, cliAfter.Sub(cliBefore), srvDelta)
}

type opBuf struct {
	addr [fixture.AddressSize]byte
	data []byte
}

func warmup(ctx context.Context, sess *rpc.Session, op string, slots []opBuf) error {
	var (
		wg   sync.WaitGroup
		once sync.Once
		werr error
	)
	wg.Add(len(slots))
	for w := range slots {
		go func(w int) {
			defer wg.Done()
			for i := range uint64(1000) {
				if err := oneOp(ctx, sess, op, w, warmupSeed, i, &slots[w]); err != nil {
					once.Do(func() { werr = fmt.Errorf("warmup worker %d: %w", w, err) })
					return
				}
			}
		}(w)
	}
	wg.Wait()
	return werr
}

func oneOp(ctx context.Context, sess *rpc.Session, op string, worker int, seed, index uint64, buf *opBuf) error {
	if op == "get" {
		index = rpc.Perm(int(index))
		fixture.FillAddress(&buf.addr, rpc.GetSeed(), index)
		gotAddr, gotData, release, err := sess.Get(ctx, worker, buf.addr[:])
		if release != nil {
			defer release()
		}
		if err != nil {
			return err
		}
		return fixture.VerifyRaw(gotAddr, gotData, rpc.GetSeed(), index)
	}
	fixture.FillAddress(&buf.addr, seed, index)
	fixture.FillData(buf.data, seed, index)
	return sess.Put(ctx, worker, buf.addr[:], buf.data)
}
