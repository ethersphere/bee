// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package harness_test

import (
	"math"
	"testing"
	"time"

	"github.com/ethersphere/bee-diet/rpc-bench/internal/harness"
)

func TestRunRecordsEverySuccess(t *testing.T) {
	const n, c = 100, 4
	lats, elapsed, err := harness.Run(n, c, func(worker, i int) error {
		time.Sleep(100 * time.Microsecond)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if elapsed < 100*time.Microsecond {
		t.Fatalf("elapsed %s is shorter than one op", elapsed)
	}
	if got := lats.Len(); got != n {
		t.Fatalf("samples = %d, want %d", got, n)
	}
	if lats.Quantile(0.50) <= 0 {
		t.Fatal("p50 is zero")
	}
}

func TestRunStopsOnError(t *testing.T) {
	_, _, err := harness.Run(1000, 2, func(worker, i int) error {
		if i == 3 {
			return errStop
		}
		return nil
	})
	if err == nil {
		t.Fatal("error was dropped")
	}
}

var sink []byte

func TestSnapshotSub(t *testing.T) {
	before := harness.TakeSnapshot()
	buf := make([]byte, 1<<16)
	for i := range buf {
		buf[i] = 1
	}
	sink = buf
	after := harness.TakeSnapshot()
	d := after.Sub(before)
	if d.HeapAllocBytes == 0 && d.HeapAllocObjects == 0 {
		t.Fatal("allocation counters did not move")
	}
}

type stopError struct{}

func (stopError) Error() string { return "stop" }

var errStop stopError = struct{}{}

func TestFloatHistQuantile(t *testing.T) {
	h := harness.FloatHist{
		Buckets: []float64{math.Inf(-1), 1e-6, 2e-6, math.Inf(1)},
		Counts:  []uint64{0, 99, 1},
	}
	if g := h.Quantile(0.50); g != 2e-6 {
		t.Fatalf("p50 %v", g)
	}
	if g := h.Quantile(0.99); g != 2e-6 {
		t.Fatalf("p99 %v", g)
	}
	tail := harness.FloatHist{
		Buckets: []float64{math.Inf(-1), 1e-6, math.Inf(1)},
		Counts:  []uint64{0, 10},
	}
	if g := tail.Quantile(0.99); g != 1e-6 {
		t.Fatalf("inf bucket %v", g)
	}
	if g := (harness.FloatHist{}).Quantile(0.99); g != 0 {
		t.Fatalf("empty %v", g)
	}
}

func TestPauseHistogramDeltaUsesNewSamplesOnly(t *testing.T) {
	before := harness.Snapshot{
		GCPauses: harness.FloatHist{
			Buckets: []float64{math.Inf(-1), 1e-4, 2e-4, math.Inf(1)},
			Counts:  []uint64{1, 2, 3},
		},
		LiveHeapBytes: 100,
	}
	after := harness.Snapshot{
		GCPauses: harness.FloatHist{
			Buckets: []float64{math.Inf(-1), 1e-4, 2e-4, math.Inf(1)},
			Counts:  []uint64{1, 4, 3},
		},
		LiveHeapBytes: 250,
	}
	d := after.Sub(before)
	if d.LiveHeapBytes != 250 {
		t.Fatalf("live heap %d, want the later reading", d.LiveHeapBytes)
	}
	if len(d.GCPauses.Counts) != 3 || d.GCPauses.Counts[0] != 0 || d.GCPauses.Counts[1] != 2 || d.GCPauses.Counts[2] != 0 {
		t.Fatalf("delta counts %v, want only the two new samples", d.GCPauses.Counts)
	}
	if g := d.GCPauses.Quantile(0.50); g != 2e-4 {
		t.Fatalf("p50 %v, want the upper edge of the new samples", g)
	}
}
