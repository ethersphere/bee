// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"runtime/pprof"
	"sync"

	"github.com/ethersphere/bee-diet/rpc-bench/internal/child"
	"github.com/ethersphere/bee-diet/rpc-bench/internal/fixture"
	"github.com/ethersphere/bee-diet/rpc-bench/internal/harness"
	"github.com/ethersphere/bee-diet/rpc-bench/internal/store"
	"github.com/ethersphere/bee-diet/rpc-bench/rpc"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

func init() {
	// The re-executed test binary must see the role before it reads stdin.
	child.Handle(RoleDirect, &directSvc{})
}

// directSvc runs the baseline inside the child. The parent only forwards N
// and prints the numbers the child measured.
type directSvc struct {
	st      *store.StorerStore
	head    *node
	op      string
	workers int
	bufs    []opBuf
}

type opBuf struct {
	addr [fixture.AddressSize]byte
	data []byte
}

func (s *directSvc) Start() (string, error) {
	var cfg Config
	if err := json.Unmarshal([]byte(os.Getenv(child.EnvConfig)), &cfg); err != nil {
		return "", fmt.Errorf("e2e: direct config: %w", err)
	}
	if cfg.Workers < 1 {
		cfg.Workers = 1
	}
	if cfg.Op == "" {
		cfg.Op = "put"
	}
	st, err := store.NewStorerStore(context.Background(), cfg.Dir)
	if err != nil {
		return "", err
	}
	s.st = st
	s.op = cfg.Op
	s.workers = cfg.Workers
	s.head = ballast(cfg.BallastMiB)
	if cfg.Op == "get" {
		if err := preload(st); err != nil {
			s.Stop()
			return "", err
		}
	}
	s.bufs = make([]opBuf, cfg.Workers)
	for i := range s.bufs {
		s.bufs[i].data = make([]byte, fixture.DataSize)
	}
	return "", nil
}

func (s *directSvc) Snapshot() harness.Snapshot { return harness.TakeSnapshot() }

func (s *directSvc) Reset() error { return nil }

func (s *directSvc) Stop() {
	if s.st != nil {
		_ = s.st.Close()
		s.st = nil
	}
}

func (s *directSvc) MemProfile(path string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return pprof.Lookup("allocs").WriteTo(f, 0)
}

func (s *directSvc) Execute(n int, seed uint64) (child.RunResult, error) {
	if n < 1 {
		return child.RunResult{}, fmt.Errorf("e2e: n %d", n)
	}
	ctx := context.Background()
	before := harness.TakeSnapshot()
	lats, elapsed, err := RunWorkload(n, s.workers, func(w, i int) error {
		return s.one(ctx, w, seed, uint64(i))
	})
	after := harness.TakeSnapshot()
	runtime.KeepAlive(s.head)
	res := child.RunResult{
		P50Ns:     lats.Quantile(0.50).Nanoseconds(),
		P95Ns:     lats.Quantile(0.95).Nanoseconds(),
		P99Ns:     lats.Quantile(0.99).Nanoseconds(),
		P999Ns:    lats.Quantile(0.999).Nanoseconds(),
		ElapsedNs: elapsed.Nanoseconds(),
		Before:    before,
		After:     after,
	}
	if err != nil {
		res.Err = err.Error()
	}
	return res, nil
}

func (s *directSvc) one(ctx context.Context, w int, seed, index uint64) error {
	buf := &s.bufs[w]
	if s.op == "get" {
		index = rpc.Perm(int(index))
		fixture.FillAddress(&buf.addr, rpc.GetSeed(), index)
		ch, err := s.st.Get(ctx, swarm.NewAddress(buf.addr[:]))
		if err != nil {
			return err
		}
		return fixture.Verify(ch, rpc.GetSeed(), index)
	}
	fixture.FillAddress(&buf.addr, seed, index)
	fixture.FillData(buf.data, seed, index)
	return s.st.Put(ctx, swarm.NewChunk(swarm.NewAddress(buf.addr[:]), buf.data))
}

// Direct is the parent side of RoleDirect.
type Direct struct {
	proc *child.Proc
	once sync.Once
}

// OpenDirect starts the baseline child. dir is the storer directory.
func OpenDirect(op string, workers, ballastMiB int, dir string) (*Direct, error) {
	if workers < 1 {
		return nil, fmt.Errorf("e2e: workers %d", workers)
	}
	cfg := Config{
		Workers:    workers,
		BallastMiB: ballastMiB,
		Dir:        dir,
	}
	cfg.Op = op
	proc, err := child.Start(RoleDirect, cfg, nil)
	if err != nil {
		return nil, err
	}
	return &Direct{proc: proc}, nil
}

// Run asks the child to execute n operations and return its own timings.
func (d *Direct) Run(n int, seed uint64) (child.RunResult, error) {
	return d.proc.Execute(n, seed)
}

// Close stops the child.
func (d *Direct) Close() {
	d.once.Do(func() {
		if d.proc != nil {
			_ = d.proc.Quit()
		}
	})
}
