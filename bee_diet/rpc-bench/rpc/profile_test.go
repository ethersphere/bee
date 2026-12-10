// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package rpc_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime/pprof"
	"testing"

	"github.com/ethersphere/bee-diet/rpc-bench/internal/fixture"
	"github.com/ethersphere/bee-diet/rpc-bench/rpc"
	"github.com/ethersphere/bee-diet/rpc-bench/transport"
)

// TestAllocProfile writes cumulative allocation profiles for the three
// frameworks the layer 2 plan asks about. It stays out of an ordinary test
// run: BENCH_PROFILE=1 go test -run TestAllocProfile ./rpc/
func TestAllocProfile(t *testing.T) {
	if os.Getenv("BENCH_PROFILE") == "" {
		t.Skip("set BENCH_PROFILE=1")
	}
	dir := filepath.Join("..", "results")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		fw string
		op string
	}{
		{rpc.FWDefault, "put"},
		{rpc.FWDefault, "get"},
		{rpc.FWVT, "put"},
		{rpc.FWVT, "get"},
		{rpc.FWConnect, "put"},
		{rpc.FWConnect, "get"},
	}
	for _, tc := range cases {
		t.Run(tc.fw+"/"+tc.op, func(t *testing.T) {
			sess, err := rpc.Open(tc.fw, transport.KindUDS, tc.op, 32, false)
			if err != nil {
				t.Fatal(err)
			}
			defer sess.Close()
			slots := make([]opBuf, 32)
			for i := range slots {
				slots[i].data = make([]byte, fixture.DataSize)
			}
			ctx := context.Background()
			const n = 20000
			for i := range n {
				w := i % 32
				if err := oneOp(ctx, sess, tc.op, w, 0xB10F, uint64(i), &slots[w]); err != nil {
					t.Fatal(err)
				}
			}
			base := filepath.Join(dir, "20261208-l2-pprof-"+tc.fw+"-"+tc.op)
			if err := writeAllocs(base + "-cli.out"); err != nil {
				t.Fatal(err)
			}
			if proc := sess.Child(); proc != nil {
				if err := proc.MemProfile(base + "-srv.out"); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func writeAllocs(path string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return pprof.Lookup("allocs").WriteTo(f, 0)
}
