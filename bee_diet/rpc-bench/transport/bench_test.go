// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package transport_test

import (
	"context"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/ethersphere/bee-diet/rpc-bench/internal/child"
	"github.com/ethersphere/bee-diet/rpc-bench/internal/fixture"
	"github.com/ethersphere/bee-diet/rpc-bench/internal/harness"
	"github.com/ethersphere/bee-diet/rpc-bench/transport"
)

const transportWarmup = 1000

func BenchmarkTransport(b *testing.B) {
	for _, kind := range transport.Kinds() {
		for _, op := range []string{"put", "get"} {
			for _, c := range []int{1, 32} {
				b.Run(fmt.Sprintf("tr=%s/op=%s/c=%d", kind, op, c), func(b *testing.B) {
					benchTransport(b, kind, op, c)
				})
			}
		}
	}
}

func benchTransport(b *testing.B, kind transport.Kind, op string, c int) {
	b.Helper()
	b.ReportAllocs()

	var (
		proc *child.Proc
		dial func(context.Context) (net.Conn, error)
		stop func()
		err  error
	)
	inProc := kind == transport.KindNetPipe || kind == transport.KindBufconn
	if inProc {
		dial, stop, err = transport.StartLocal(kind, op, c)
	} else {
		proc, dial, stop, err = transport.StartChild(transport.Config{
			Kind: kind, Op: op, Channels: c, Mode: "frame",
		})
	}
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(stop)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	conns := make([]net.Conn, 0, c)
	b.Cleanup(func() {
		for _, cn := range conns {
			_ = cn.Close()
		}
	})
	for range c {
		cn, err := dial(ctx)
		if err != nil {
			b.Fatal(err)
		}
		conns = append(conns, cn)
	}

	reqs := make([][]byte, c)
	resps := make([][]byte, c)
	for i := range c {
		reqs[i] = make([]byte, transport.FrameCap())
		resps[i] = make([]byte, transport.FrameCap())
	}
	if err := warmup(conns, op, reqs, resps); err != nil {
		b.Fatal(err)
	}

	var srvBefore harness.Snapshot
	if proc != nil {
		srvBefore, err = proc.Snapshot()
		if err != nil {
			b.Fatal(err)
		}
	}
	cliBefore := harness.TakeSnapshot()
	next := make([]uint64, c)
	for i := range next {
		next[i] = transportWarmup
	}
	lats := harness.RunOps(b, c, func(w, i int) error {
		seq := next[w]
		next[w]++
		return transport.Exchange(conns[w], op, seq, uint64(i), reqs[w], resps[w])
	})
	elapsed := b.Elapsed()
	cliAfter := harness.TakeSnapshot()
	var srvDelta *harness.Delta
	if proc != nil {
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

func warmup(conns []net.Conn, op string, reqs, resps [][]byte) error {
	var (
		wg   sync.WaitGroup
		once sync.Once
		werr error
	)
	wg.Add(len(conns))
	for i := range conns {
		go func(i int) {
			defer wg.Done()
			for seq := range uint64(transportWarmup) {
				if err := transport.Exchange(conns[i], op, seq, seq, reqs[i], resps[i]); err != nil {
					once.Do(func() { werr = fmt.Errorf("warmup ch %d: %w", i, err) })
					return
				}
			}
		}(i)
	}
	wg.Wait()
	return werr
}
