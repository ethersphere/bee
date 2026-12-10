// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package e2e

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/ethersphere/bee-diet/rpc-bench/internal/child"
	"github.com/ethersphere/bee-diet/rpc-bench/internal/fixture"
	"github.com/ethersphere/bee-diet/rpc-bench/rpc"
	"github.com/ethersphere/bee-diet/rpc-bench/transport"
)

const readySeed = 0x7265616479

// Session is one RPC client and its storer child.
type Session struct {
	proc    *child.Proc
	call    rpc.Caller
	release func()
	op      string
	once    sync.Once
}

// OpenRPC starts a storer child and a client. staticWindow disables gRPC's
// BDP estimator so tests can run under the race detector.
func OpenRPC(fw string, kind transport.Kind, op string, workers, ballastMiB int, dir string, static bool) (*Session, error) {
	if workers < 1 {
		return nil, fmt.Errorf("e2e: workers %d", workers)
	}
	conns := rpc.ConnCount(fw, workers)
	extra, tcfg, release, err := transport.ChildSetup(kind, transport.Config{
		Kind:     kind,
		Channels: conns,
		Op:       op,
	})
	if err != nil {
		return nil, err
	}
	cfg := Config{
		FW:           fw,
		Workers:      workers,
		BallastMiB:   ballastMiB,
		Dir:          dir,
		StaticWindow: static,
		Config:       tcfg,
	}
	proc, err := child.Start(RoleServer, cfg, extra)
	if err != nil {
		if release != nil {
			release()
		}
		return nil, err
	}
	transport.ReleaseChildEnds(tcfg)
	if tcfg.Addr == "" {
		tcfg.Addr = proc.Addr()
	}
	call, err := rpc.NewCaller(fw, transport.Dialer(kind, tcfg), conns, static)
	if err != nil {
		_ = proc.Quit()
		if release != nil {
			release()
		}
		return nil, err
	}
	s := &Session{proc: proc, call: call, release: release, op: op}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.waitReady(ctx); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// Call is the framework client.
func (s *Session) Call() rpc.Caller { return s.call }

// Child is the server process.
func (s *Session) Child() *child.Proc { return s.proc }

// Close stops the client and the child.
func (s *Session) Close() {
	s.once.Do(func() {
		if s.call != nil {
			_ = s.call.Close()
		}
		if s.proc != nil {
			_ = s.proc.Quit()
		}
		if s.release != nil {
			s.release()
		}
	})
}

func (s *Session) waitReady(ctx context.Context) error {
	var addr [fixture.AddressSize]byte
	data := make([]byte, fixture.DataSize)
	var err error
	for ctx.Err() == nil {
		if s.op == "get" {
			fixture.FillAddress(&addr, rpc.GetSeed(), rpc.Perm(0))
			_, _, release, getErr := s.call.Get(ctx, 0, addr[:])
			if release != nil {
				release()
			}
			err = getErr
		} else {
			fixture.FillAddress(&addr, readySeed, 0)
			fixture.FillData(data, readySeed, 0)
			err = s.call.Put(ctx, 0, addr[:], data)
		}
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
		case <-time.After(20 * time.Millisecond):
		}
	}
	return fmt.Errorf("e2e: server not ready: %w", err)
}
