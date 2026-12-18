// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package harness runs a fixed number of operations, records per-operation
// latency, and reads process-wide allocation and GC counters.
package harness

import (
	"encoding/json"
	"fmt"
	"math"
	"runtime/metrics"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// Latencies is the per-operation wall time, in nanoseconds.
type Latencies struct {
	samples []int64
	sorted  bool
}

// Run executes op for i in [0, n) using concurrency workers and returns
// per-op latencies and the total wall time. It does not depend on testing.B,
// so a child process can use it for the in-process baseline.
func Run(n, concurrency int, op func(worker, i int) error) (Latencies, time.Duration, error) {
	return RunAtRate(n, concurrency, 0, op)
}

// RunAtRate schedules n arrivals at rate operations/second. A zero rate
// preserves the original closed-loop benchmark: latency is service time only.
// A positive rate schedules index i at start+i/rate. Latency then runs from
// that scheduled arrival through completion, so it includes worker backlog
// and timer delay. An error stops further starts. An index already claimed
// but not yet started is abandoned, not executed twice and not left running
// after the failure.
func RunAtRate(n, concurrency, rate int, op func(worker, i int) error) (Latencies, time.Duration, error) {
	if rate < 0 {
		return Latencies{}, 0, fmt.Errorf("negative arrival rate: %d", rate)
	}
	if concurrency < 1 {
		concurrency = 1
	}
	if n < 0 {
		n = 0
	}
	buckets := make([][]int64, concurrency)
	perWorker := 0
	if concurrency > 0 {
		perWorker = n/concurrency + 1
	}
	for i := range buckets {
		buckets[i] = make([]int64, 0, perWorker)
	}

	var (
		next   atomic.Int64
		failed atomic.Bool
		errMu  sync.Mutex
		errVal error
		wg     sync.WaitGroup
	)
	start := time.Now()
	wg.Add(concurrency)
	for w := range concurrency {
		go func(w int) {
			defer wg.Done()
			for {
				if failed.Load() {
					return
				}
				i := int(next.Add(1) - 1)
				if i >= n {
					return
				}
				var t0 time.Time
				if rate > 0 {
					t0 = scheduledArrival(start, i, rate)
					for {
						if failed.Load() {
							return
						}
						delay := time.Until(t0)
						if delay <= 0 {
							break
						}
						time.Sleep(delay)
					}
					// The index was claimed before the wait. Do not start it
					// after another worker has already failed.
					if failed.Load() {
						return
					}
				} else {
					t0 = time.Now()
				}
				if err := op(w, i); err != nil {
					if failed.CompareAndSwap(false, true) {
						errMu.Lock()
						errVal = err
						errMu.Unlock()
					}
					return
				}
				buckets[w] = append(buckets[w], time.Since(t0).Nanoseconds())
			}
		}(w)
	}
	wg.Wait()
	elapsed := time.Since(start)

	total := 0
	for _, b := range buckets {
		total += len(b)
	}
	samples := make([]int64, 0, total)
	for _, b := range buckets {
		samples = append(samples, b...)
	}
	return Latencies{samples: samples}, elapsed, errVal
}

// scheduledArrival is start plus i/rate seconds. The split avoids overflowing
// time.Duration on a large index.
func scheduledArrival(start time.Time, i, rate int) time.Time {
	return start.Add(time.Duration(i/rate)*time.Second + time.Duration(i%rate)*time.Second/time.Duration(rate))
}

// RunOps wraps Run for benchmarks. The timer covers only Run.
func RunOps(b *testing.B, concurrency int, op func(worker, i int) error) Latencies {
	b.Helper()
	b.ResetTimer()
	lats, _, err := Run(b.N, concurrency, op)
	b.StopTimer()
	if err != nil {
		b.Fatal(err)
	}
	return lats
}

// Len is the number of recorded operations.
func (l *Latencies) Len() int { return len(l.samples) }

// Quantile returns the p-th latency, p in [0, 1]. The sample is sorted once.
func (l *Latencies) Quantile(p float64) time.Duration {
	if len(l.samples) == 0 {
		return 0
	}
	if !l.sorted {
		slices.Sort(l.samples)
		l.sorted = true
	}
	if p <= 0 {
		return time.Duration(l.samples[0])
	}
	if p >= 1 {
		return time.Duration(l.samples[len(l.samples)-1])
	}
	idx := int(float64(len(l.samples)-1) * p)
	return time.Duration(l.samples[idx])
}

// ReportLatencies adds p50, p99 and p999 to the benchmark result.
func ReportLatencies(b *testing.B, l *Latencies) {
	b.Helper()
	b.ReportMetric(float64(l.Quantile(0.50).Nanoseconds()), "p50-ns")
	b.ReportMetric(float64(l.Quantile(0.99).Nanoseconds()), "p99-ns")
	b.ReportMetric(float64(l.Quantile(0.999).Nanoseconds()), "p999-ns")
}

// ReportThroughput adds chunks/s for a measured run of ops.
func ReportThroughput(b *testing.B, ops int, elapsed time.Duration) {
	b.Helper()
	if elapsed <= 0 || ops <= 0 {
		return
	}
	b.ReportMetric(float64(ops)/elapsed.Seconds(), "chunks/s")
}

// Snapshot is a point-in-time reading of process counters.
// CPU classes come from the Go runtime and are comparable across variants,
// not against wall time. UserCPU and SysCPU come from getrusage.
type Snapshot struct {
	UserCPU          time.Duration `json:"user_cpu"`
	SysCPU           time.Duration `json:"sys_cpu"`
	MaxRSSKiB        int64         `json:"max_rss_kib"`
	HeapAllocBytes   uint64        `json:"heap_alloc_bytes"`
	HeapAllocObjects uint64        `json:"heap_alloc_objects"`
	GCCycles         uint64        `json:"gc_cycles"`
	GCCPUSeconds     float64       `json:"gc_cpu_seconds"`
	TotalCPUSeconds  float64       `json:"total_cpu_seconds"`
	GCPauses         FloatHist     `json:"gc_pauses"`
	LiveHeapBytes    uint64        `json:"live_heap_bytes"`
}

// FloatHist is a copy of a runtime/metrics float histogram.
// Bucket edges include ±Inf, which encoding/json cannot encode as numbers,
// so MarshalJSON writes those edges as "-inf" and "inf".
type FloatHist struct {
	Counts  []uint64  `json:"counts"`
	Buckets []float64 `json:"buckets"`
}

func (h FloatHist) MarshalJSON() ([]byte, error) {
	buckets := make([]any, len(h.Buckets))
	for i, b := range h.Buckets {
		switch {
		case math.IsInf(b, 1):
			buckets[i] = "inf"
		case math.IsInf(b, -1):
			buckets[i] = "-inf"
		default:
			buckets[i] = b
		}
	}
	return json.Marshal(struct {
		Counts  []uint64 `json:"counts"`
		Buckets []any    `json:"buckets"`
	}{Counts: h.Counts, Buckets: buckets})
}

func (h *FloatHist) UnmarshalJSON(data []byte) error {
	var raw struct {
		Counts  []uint64 `json:"counts"`
		Buckets []any    `json:"buckets"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	h.Counts = raw.Counts
	h.Buckets = make([]float64, len(raw.Buckets))
	for i, b := range raw.Buckets {
		switch v := b.(type) {
		case float64:
			h.Buckets[i] = v
		case string:
			if v == "inf" {
				h.Buckets[i] = math.Inf(1)
			} else if v == "-inf" {
				h.Buckets[i] = math.Inf(-1)
			} else {
				return fmt.Errorf("harness: bad histogram edge %q", v)
			}
		default:
			return fmt.Errorf("harness: bad histogram edge %T", b)
		}
	}
	return nil
}

// Delta is Snapshot minus an earlier Snapshot.
type Delta struct {
	UserCPU          time.Duration `json:"user_cpu"`
	SysCPU           time.Duration `json:"sys_cpu"`
	MaxRSSKiB        int64         `json:"max_rss_kib"`
	HeapAllocBytes   uint64        `json:"heap_alloc_bytes"`
	HeapAllocObjects uint64        `json:"heap_alloc_objects"`
	GCCycles         uint64        `json:"gc_cycles"`
	GCCPUSeconds     float64       `json:"gc_cpu_seconds"`
	TotalCPUSeconds  float64       `json:"total_cpu_seconds"`
	GCPauses         FloatHist     `json:"gc_pauses"`
	LiveHeapBytes    uint64        `json:"live_heap_bytes"`
}

// metricNames are read in this order by TakeSnapshot.
// /cpu/classes/total:cpu-seconds is GOMAXPROCS integrated over wall time and,
// in Go 1.26, is copied from the last GC stop-the-world snapshot
// (runtime.cpuStatsAggregate leaves the live accumulate call disabled).
// /cpu/classes/gc/total:cpu-seconds is that same snapshot. Their ratio is a
// share of Go's CPU-class accounting, not a share of getrusage process CPU.
// Both can stay unchanged between GC cycles. /gc/heap/live:bytes is the heap
// marked live by the previous GC, not bytes allocated during the window.
var metricNames = []string{
	"/gc/heap/allocs:bytes",
	"/gc/heap/allocs:objects",
	"/gc/cycles/total:gc-cycles",
	"/cpu/classes/gc/total:cpu-seconds",
	"/cpu/classes/total:cpu-seconds",
	"/sched/pauses/total/gc:seconds",
	"/gc/heap/live:bytes",
}

// TakeSnapshot reads the current process counters.
func TakeSnapshot() Snapshot {
	var ru syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &ru)

	samples := make([]metrics.Sample, len(metricNames))
	for i, name := range metricNames {
		samples[i].Name = name
	}
	metrics.Read(samples)

	s := Snapshot{
		UserCPU:   timevalDuration(ru.Utime),
		SysCPU:    timevalDuration(ru.Stime),
		MaxRSSKiB: ru.Maxrss,
	}
	if samples[0].Value.Kind() == metrics.KindUint64 {
		s.HeapAllocBytes = samples[0].Value.Uint64()
	}
	if samples[1].Value.Kind() == metrics.KindUint64 {
		s.HeapAllocObjects = samples[1].Value.Uint64()
	}
	if samples[2].Value.Kind() == metrics.KindUint64 {
		s.GCCycles = samples[2].Value.Uint64()
	}
	if samples[3].Value.Kind() == metrics.KindFloat64 {
		s.GCCPUSeconds = samples[3].Value.Float64()
	}
	if samples[4].Value.Kind() == metrics.KindFloat64 {
		s.TotalCPUSeconds = samples[4].Value.Float64()
	}
	if samples[5].Value.Kind() == metrics.KindFloat64Histogram {
		s.GCPauses = copyHist(samples[5].Value.Float64Histogram())
	}
	if samples[6].Value.Kind() == metrics.KindUint64 {
		s.LiveHeapBytes = samples[6].Value.Uint64()
	}
	return s
}

// Sub returns the change since before. MaxRSS is the later reading, not a difference.
func (s Snapshot) Sub(before Snapshot) Delta {
	return Delta{
		UserCPU:          s.UserCPU - before.UserCPU,
		SysCPU:           s.SysCPU - before.SysCPU,
		MaxRSSKiB:        s.MaxRSSKiB,
		HeapAllocBytes:   s.HeapAllocBytes - before.HeapAllocBytes,
		HeapAllocObjects: s.HeapAllocObjects - before.HeapAllocObjects,
		GCCycles:         s.GCCycles - before.GCCycles,
		GCCPUSeconds:     s.GCCPUSeconds - before.GCCPUSeconds,
		TotalCPUSeconds:  s.TotalCPUSeconds - before.TotalCPUSeconds,
		GCPauses:         s.GCPauses.sub(before.GCPauses),
		LiveHeapBytes:    s.LiveHeapBytes,
	}
}

// ReportProcessMetrics writes per-side allocation and GC metrics.
// server is nil for in-process runs, where both sides share one heap.
func ReportProcessMetrics(b *testing.B, ops int, client Delta, server *Delta) {
	b.Helper()
	if ops <= 0 {
		return
	}
	reportSide(b, "cli-", client, ops)
	if server != nil {
		reportSide(b, "srv-", *server, ops)
		b.ReportMetric(float64(server.GCCycles)*1000/float64(ops), "srv-gc/kop")
		if server.TotalCPUSeconds > 0 {
			b.ReportMetric(server.GCCPUSeconds/server.TotalCPUSeconds*100, "srv-gc-cpu-%")
		}
		b.ReportMetric(float64(server.MaxRSSKiB)/1024, "srv-maxrss-MiB")
	}
}

func reportSide(b *testing.B, prefix string, d Delta, ops int) {
	b.Helper()
	b.ReportMetric(float64(d.HeapAllocObjects)/float64(ops), prefix+"allocs/op")
	b.ReportMetric(float64(d.HeapAllocBytes)/float64(ops), prefix+"B/op")
	b.ReportMetric(float64((d.UserCPU+d.SysCPU).Nanoseconds())/float64(ops), prefix+"cpu-ns/op")
}

func timevalDuration(tv syscall.Timeval) time.Duration {
	return time.Duration(tv.Sec)*time.Second + time.Duration(tv.Usec)*time.Microsecond
}

func copyHist(h *metrics.Float64Histogram) FloatHist {
	return FloatHist{
		Counts:  append([]uint64(nil), h.Counts...),
		Buckets: append([]float64(nil), h.Buckets...),
	}
}

// Quantile returns an upper bound, in the histogram's own unit, of the p-th
// observation. p is in [0, 1]. A +Inf edge is reported as the finite lower
// edge of that bucket. An empty histogram returns 0.
func (h FloatHist) Quantile(p float64) float64 {
	if len(h.Counts) == 0 || len(h.Buckets) < len(h.Counts)+1 {
		return 0
	}
	var total uint64
	for _, c := range h.Counts {
		total += c
	}
	if total == 0 {
		return 0
	}
	if p < 0 {
		p = 0
	}
	if p > 1 {
		p = 1
	}
	target := uint64(math.Ceil(p * float64(total)))
	if target < 1 {
		target = 1
	}
	var cum uint64
	for i, c := range h.Counts {
		cum += c
		if cum >= target {
			hi := h.Buckets[i+1]
			if math.IsInf(hi, 0) || math.IsNaN(hi) {
				lo := h.Buckets[i]
				if math.IsInf(lo, 0) || math.IsNaN(lo) {
					return 0
				}
				return lo
			}
			return hi
		}
	}
	return 0
}

func (h FloatHist) sub(before FloatHist) FloatHist {
	if len(h.Counts) != len(before.Counts) || len(h.Buckets) != len(before.Buckets) {
		return FloatHist{}
	}
	out := FloatHist{
		Counts:  make([]uint64, len(h.Counts)),
		Buckets: h.Buckets,
	}
	for i := range h.Counts {
		out.Counts[i] = h.Counts[i] - before.Counts[i]
	}
	return out
}
