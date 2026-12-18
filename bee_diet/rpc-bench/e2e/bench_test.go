// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package e2e_test

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethersphere/bee-diet/rpc-bench/e2e"
	"github.com/ethersphere/bee-diet/rpc-bench/internal/fixture"
	"github.com/ethersphere/bee-diet/rpc-bench/internal/harness"
	"github.com/ethersphere/bee-diet/rpc-bench/rpc"
	"github.com/ethersphere/bee-diet/rpc-bench/transport"
)

const (
	warmupMin  = 2000
	warmupMax  = 128_000
	warmupSeed = 0xE2E00000
)

func BenchmarkE2E(b *testing.B) {
	sizes, err := ballastList()
	if err != nil {
		b.Fatal(err)
	}
	for _, spec := range benchSpecs() {
		b.Run("cfg="+spec.name, func(b *testing.B) {
			for _, mb := range sizes {
				b.Run(fmt.Sprintf("ballast=%d", mb), func(b *testing.B) {
					for _, op := range []string{"put", "get"} {
						b.Run("op="+op, func(b *testing.B) {
							for _, workers := range []int{1, 32} {
								b.Run(fmt.Sprintf("c=%d", workers), func(b *testing.B) {
									benchE2E(b, spec, mb, op, workers)
								})
							}
						})
					}
				})
			}
		})
	}
}

type benchSpec struct {
	name   string
	direct bool
	fw     string
	kind   transport.Kind
}

func benchSpecs() []benchSpec {
	out := []benchSpec{{name: "direct", direct: true}}
	for _, spec := range rpcSpecs() {
		out = append(out, benchSpec{name: spec.name, fw: spec.fw, kind: spec.kind})
	}
	return out
}

func benchE2E(b *testing.B, spec benchSpec, ballast int, op string, workers int) {
	b.Helper()
	b.ReportAllocs()
	n := benchOps(b)
	dir := b.TempDir()
	if spec.direct {
		benchDirect(b, dir, ballast, op, workers, n)
		return
	}
	benchRPC(b, spec, dir, ballast, op, workers, n)
}

func benchDirect(b *testing.B, dir string, ballast int, op string, workers, n int) {
	b.Helper()
	d, err := e2e.OpenDirect(op, workers, ballast, dir)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(d.Close)
	warmed := warmDirect(b, d)
	seed := measureSeed()
	b.ResetTimer()
	res, err := d.Run(n, seed)
	b.StopTimer()
	if err != nil {
		b.Fatal(err)
	}
	reportRun(b, n, time.Duration(res.ElapsedNs), res.P50Ns, res.P95Ns, res.P99Ns, res.P999Ns, warmed)
	reportServerOnly(b, n, res.After.Sub(res.Before))
	reportGCDetail(b, "srv-", n, time.Duration(res.ElapsedNs), res.After.Sub(res.Before))
}

func benchRPC(b *testing.B, spec benchSpec, dir string, ballast int, op string, workers, n int) {
	b.Helper()
	sess, err := e2e.OpenRPC(spec.fw, spec.kind, op, workers, ballast, dir, false)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(sess.Close)
	bufs := newBufs(workers)
	warmed := warmRPC(b, sess, op, bufs)
	seed := measureSeed()
	clientBefore := harness.TakeSnapshot()
	serverBefore, err := sess.Child().Snapshot()
	if err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	lats, elapsed, err := e2e.RunWorkload(n, workers, func(w, i int) error {
		return oneRPC(context.Background(), sess.Call(), op, w, seed, uint64(i), &bufs[w])
	})
	b.StopTimer()
	if err != nil {
		b.Fatal(err)
	}
	clientAfter := harness.TakeSnapshot()
	serverAfter, err := sess.Child().Snapshot()
	if err != nil {
		b.Fatal(err)
	}
	reportRun(b, n, elapsed, lats.Quantile(0.50).Nanoseconds(), lats.Quantile(0.95).Nanoseconds(), lats.Quantile(0.99).Nanoseconds(), lats.Quantile(0.999).Nanoseconds(), warmed)
	client := clientAfter.Sub(clientBefore)
	server := serverAfter.Sub(serverBefore)
	harness.ReportProcessMetrics(b, n, client, &server)
	reportGCExtra(b, server)
	reportGCDetail(b, "srv-", n, elapsed, server)
	reportGCDetail(b, "cli-", n, elapsed, client)
}

func fixedWarmup(b *testing.B) int {
	b.Helper()
	s := os.Getenv("BENCH_GC_WARMUP")
	if s == "" {
		return 0
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		b.Fatalf("invalid BENCH_GC_WARMUP %q", s)
	}
	return n
}

func warmDirect(b *testing.B, d *e2e.Direct) int {
	b.Helper()
	if n := fixedWarmup(b); n > 0 {
		if _, err := d.Run(n, uint64(warmupSeed)); err != nil {
			b.Fatal(err)
		}
		return n
	}
	n := warmupMin
	seed := uint64(warmupSeed)
	for {
		res, err := d.Run(n, seed)
		if err != nil {
			b.Fatal(err)
		}
		if res.After.GCCycles > res.Before.GCCycles || n >= warmupMax {
			return n
		}
		seed++
		n *= 2
		if n > warmupMax {
			n = warmupMax
		}
	}
}

func warmRPC(b *testing.B, sess *e2e.Session, op string, bufs []opBuf) int {
	b.Helper()
	if n := fixedWarmup(b); n > 0 {
		if _, _, err := e2e.RunWorkload(n, len(bufs), func(w, i int) error {
			return oneRPC(context.Background(), sess.Call(), op, w, uint64(warmupSeed), uint64(i), &bufs[w])
		}); err != nil {
			b.Fatal(err)
		}
		return n
	}
	n := warmupMin
	seed := uint64(warmupSeed)
	ctx := context.Background()
	for {
		before, err := sess.Child().Snapshot()
		if err != nil {
			b.Fatal(err)
		}
		if _, _, err := e2e.RunWorkload(n, len(bufs), func(w, i int) error {
			return oneRPC(ctx, sess.Call(), op, w, seed, uint64(i), &bufs[w])
		}); err != nil {
			b.Fatal(err)
		}
		after, err := sess.Child().Snapshot()
		if err != nil {
			b.Fatal(err)
		}
		if after.GCCycles > before.GCCycles || n >= warmupMax {
			return n
		}
		seed++
		n *= 2
		if n > warmupMax {
			n = warmupMax
		}
	}
}

func reportRun(b *testing.B, n int, elapsed time.Duration, p50, p95, p99, p999 int64, warmed int) {
	b.Helper()
	b.ReportMetric(float64(n), "run-ops")
	b.ReportMetric(float64(warmed), "warmup-ops")
	if os.Getenv("BENCH_GC_RATE") != "" {
		rate, err := e2e.ArrivalRate()
		if err != nil {
			b.Fatal(err)
		}
		b.ReportMetric(float64(rate), "target-ops/s")
		b.ReportMetric(elapsed.Seconds(), "run-seconds")
		// p95 is part of the rate-limited report. Closed-loop lines stay as they were.
		b.ReportMetric(float64(p95), "p95-ns")
	}
	if n > 0 && elapsed > 0 {
		b.ReportMetric(float64(elapsed.Nanoseconds())/float64(n), "run-ns/op")
	}
	b.ReportMetric(float64(p50), "p50-ns")
	b.ReportMetric(float64(p99), "p99-ns")
	b.ReportMetric(float64(p999), "p999-ns")
	harness.ReportThroughput(b, n, elapsed)
}

func reportServerOnly(b *testing.B, ops int, d harness.Delta) {
	b.Helper()
	if ops <= 0 {
		return
	}
	b.ReportMetric(float64(d.HeapAllocObjects)/float64(ops), "srv-allocs/op")
	b.ReportMetric(float64(d.HeapAllocBytes)/float64(ops), "srv-B/op")
	b.ReportMetric(float64((d.UserCPU+d.SysCPU).Nanoseconds())/float64(ops), "srv-cpu-ns/op")
	b.ReportMetric(float64(d.GCCycles)*1000/float64(ops), "srv-gc/kop")
	if d.TotalCPUSeconds > 0 {
		b.ReportMetric(d.GCCPUSeconds/d.TotalCPUSeconds*100, "srv-gc-cpu-%")
	}
	b.ReportMetric(float64(d.MaxRSSKiB)/1024, "srv-maxrss-MiB")
	reportGCExtra(b, d)
}

func reportGCExtra(b *testing.B, d harness.Delta) {
	b.Helper()
	b.ReportMetric(float64(d.GCCycles), "srv-gc-cycles")
	b.ReportMetric(d.GCPauses.Quantile(0.99)*1e9, "srv-gc-p99-ns")
}

// reportGCDetail adds rate-limited GC metrics. Names already reported by
// reportGCExtra (srv-gc-cycles, srv-gc-p99-ns) are not repeated: ReportMetric
// panics on a duplicate. GCCPUSeconds is a Go CPU-class total frozen at GC
// stop-the-world snapshots, not a share of getrusage process CPU.
// elapsed is the workload wall time. For RPC the server snapshots also cover
// the control-channel round trip around that interval.
func reportGCDetail(b *testing.B, prefix string, n int, elapsed time.Duration, d harness.Delta) {
	b.Helper()
	if os.Getenv("BENCH_GC_RATE") == "" || n <= 0 || elapsed <= 0 {
		return
	}
	seconds := elapsed.Seconds()
	if prefix != "srv-" {
		b.ReportMetric(float64(d.GCCycles), prefix+"gc-cycles")
	}
	b.ReportMetric(float64(d.GCCycles)*60/seconds, prefix+"gc/min")
	b.ReportMetric(float64(d.HeapAllocBytes)/seconds/1048576, prefix+"alloc-MiB/s")
	b.ReportMetric(d.GCCPUSeconds, prefix+"gc-cpu-s")
	b.ReportMetric(d.GCCPUSeconds*1e6/float64(n), prefix+"gc-cpu-us/op")
	b.ReportMetric(d.TotalCPUSeconds, prefix+"runtime-capacity-s")
	b.ReportMetric(float64(d.LiveHeapBytes)/1048576, prefix+"live-heap-MiB")
	var pauses uint64
	for _, c := range d.GCPauses.Counts {
		pauses += c
	}
	b.ReportMetric(float64(pauses), prefix+"gc-pause-count")
	if pauses > 0 {
		b.ReportMetric(d.GCPauses.Quantile(.50)*1e9, prefix+"gc-pause-p50-ns")
		if prefix != "srv-" {
			b.ReportMetric(d.GCPauses.Quantile(.99)*1e9, prefix+"gc-p99-ns")
		}
	}
}

func newBufs(workers int) []opBuf {
	bufs := make([]opBuf, workers)
	for i := range bufs {
		bufs[i].data = make([]byte, fixture.DataSize)
	}
	return bufs
}

func benchOps(b *testing.B) int {
	b.Helper()
	s := os.Getenv("BENCH_L3_OPS")
	if s == "" {
		return b.N
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		b.Fatalf("BENCH_L3_OPS %q", s)
	}
	return n
}

func ballastList() ([]int, error) {
	s := os.Getenv("BENCH_BALLAST_MIB")
	if s == "" {
		return []int{0, 256}, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return nil, fmt.Errorf("BENCH_BALLAST_MIB %q", s)
	}
	return []int{n}, nil
}

var putSeq atomic.Uint64

func measureSeed() uint64 {
	return 0xE3000000 + putSeq.Add(1)
}

func oneRPC(ctx context.Context, call rpc.Caller, op string, worker int, seed, index uint64, buf *opBuf) error {
	if op == "get" {
		index = rpc.Perm(int(index))
		fixture.FillAddress(&buf.addr, rpc.GetSeed(), index)
		gotAddr, gotData, release, err := call.Get(ctx, worker, buf.addr[:])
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
	return call.Put(ctx, worker, buf.addr[:], buf.data)
}
