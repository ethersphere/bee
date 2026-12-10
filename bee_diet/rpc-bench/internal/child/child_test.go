// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package child_test

import (
	"os"
	"testing"

	"github.com/ethersphere/bee-diet/rpc-bench/internal/child"
)

func TestMain(m *testing.M) {
	if role := os.Getenv(child.EnvRole); role != "" {
		os.Exit(child.Run(role))
	}
	os.Exit(m.Run())
}

func init() {
	child.Handle("test-ping", child.HandlerFunc(func() (string, error) {
		return "ready-addr", nil
	}))
}

func TestChildSnapshotAndQuit(t *testing.T) {
	p, err := child.Start("test-ping", map[string]string{"k": "v"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := p.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if snap.HeapAllocBytes == 0 && snap.TotalCPUSeconds == 0 {
		t.Fatal("empty snapshot")
	}
	if err := p.Quit(); err != nil {
		t.Fatal(err)
	}
}

func TestChildExitsOnStdinClose(t *testing.T) {
	p, err := child.Start("test-ping", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.CloseStdin(); err != nil {
		t.Fatal(err)
	}
	if err := p.Wait(); err != nil {
		t.Fatal(err)
	}
}
