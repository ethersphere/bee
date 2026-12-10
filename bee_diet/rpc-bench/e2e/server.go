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

	"github.com/ethersphere/bee-diet/rpc-bench/internal/child"
	"github.com/ethersphere/bee-diet/rpc-bench/internal/harness"
	"github.com/ethersphere/bee-diet/rpc-bench/internal/store"
	"github.com/ethersphere/bee-diet/rpc-bench/rpc"
	"github.com/ethersphere/bee-diet/rpc-bench/transport"
)

func init() {
	// The re-executed test binary must see the role before it reads stdin.
	child.Handle(RoleServer, &serverSvc{})
}

// serverSvc keeps the storer and the pointer ballast reachable until Stop.
type serverSvc struct {
	st   *store.StorerStore
	head *node
}

func (s *serverSvc) Start() (string, error) {
	var cfg Config
	if err := json.Unmarshal([]byte(os.Getenv(child.EnvConfig)), &cfg); err != nil {
		return "", fmt.Errorf("e2e: server config: %w", err)
	}
	st, err := store.NewStorerStore(context.Background(), cfg.Dir)
	if err != nil {
		return "", err
	}
	s.st = st
	s.head = ballast(cfg.BallastMiB)
	if cfg.Op == "get" {
		if err := preload(st); err != nil {
			s.Stop()
			return "", err
		}
	}
	ln, err := transport.Listen(cfg.Kind, cfg.Config)
	if err != nil {
		s.Stop()
		return "", err
	}
	if _, err := rpc.Serve(cfg.FW, st, ln, cfg.StaticWindow); err != nil {
		_ = ln.Close()
		s.Stop()
		return "", err
	}
	runtime.KeepAlive(s.head)
	if cfg.Kind == transport.KindTCP {
		return ln.Addr().String(), nil
	}
	return "", nil
}

func (s *serverSvc) Snapshot() harness.Snapshot { return harness.TakeSnapshot() }

func (s *serverSvc) Reset() error { return nil }

func (s *serverSvc) MemProfile(path string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return pprof.Lookup("allocs").WriteTo(f, 0)
}

func (s *serverSvc) Stop() {
	if s.st != nil {
		_ = s.st.Close()
		s.st = nil
	}
	runtime.KeepAlive(s.head)
}
