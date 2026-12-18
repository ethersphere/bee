// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package child re-executes the current test binary as a server process.
// Benchmarks talk to it over stdin/stdout JSON. Payload bytes never use that channel.
package child

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"runtime/pprof"
	"strings"
	"sync"
	"time"

	"github.com/ethersphere/bee-diet/rpc-bench/internal/harness"
)

const (
	// EnvRole selects the child handler. Set only in the child process.
	EnvRole = "BENCH_CHILD_ROLE"
	// EnvConfig is a JSON object passed to the handler.
	EnvConfig = "BENCH_CHILD_CONFIG"

	envClientProcs = "BENCH_GOMAXPROCS_CLIENT"
	envServerProcs = "BENCH_GOMAXPROCS_SERVER"

	// Layer 3 opens a storer, builds a pointer ballast and preloads chunks
	// before it sends ready. 30s was enough for the in-memory layers.
	readyTimeout = 120 * time.Second
	quitTimeout  = 5 * time.Second
)

// Handler is what a child role does after it is ready.
type Handler interface {
	// Start prepares the role and returns an address the parent should dial, if any.
	Start() (addr string, err error)
	Snapshot() harness.Snapshot
	Reset() error
	MemProfile(path string) error
}

// HandlerFunc adapts a function to Handler. Snapshot, Reset and MemProfile use defaults.
type HandlerFunc func() (addr string, err error)

func (f HandlerFunc) Start() (string, error)     { return f() }
func (HandlerFunc) Snapshot() harness.Snapshot   { return harness.TakeSnapshot() }
func (HandlerFunc) Reset() error                 { return nil }
func (HandlerFunc) MemProfile(path string) error { return writeHeapProfile(path) }

var (
	mu       sync.Mutex
	handlers = map[string]Handler{}
)

// Handle registers a role. Call it from init so the re-executed child can see it.
func Handle(role string, h Handler) {
	mu.Lock()
	defer mu.Unlock()
	handlers[role] = h
}

// Run is called from TestMain when EnvRole is set. It does not return on success:
// the process exits after quit or stdin EOF.
func Run(role string) int {
	mu.Lock()
	h, ok := handlers[role]
	mu.Unlock()
	if !ok {
		fmt.Fprintf(os.Stderr, "child: unknown role %q\n", role)
		return 2
	}
	addr, err := h.Start()
	if err != nil {
		fmt.Fprintf(os.Stderr, "child: start %s: %v\n", role, err)
		return 1
	}

	in := json.NewDecoder(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	if err := out.Encode(readyMsg{Ready: true, Addr: addr}); err != nil {
		fmt.Fprintf(os.Stderr, "child: ready: %v\n", err)
		return 1
	}

	for {
		var cmd command
		if err := in.Decode(&cmd); err != nil {
			if errors.Is(err, io.EOF) {
				stopHandler(h)
				return 0
			}
			fmt.Fprintf(os.Stderr, "child: read command: %v\n", err)
			return 1
		}
		switch cmd.Cmd {
		case "snapshot":
			if err := out.Encode(h.Snapshot()); err != nil {
				fmt.Fprintf(os.Stderr, "child: snapshot: %v\n", err)
				return 1
			}
		case "reset":
			err := h.Reset()
			msg := ack{OK: err == nil}
			if err != nil {
				msg.Err = err.Error()
			}
			if err := out.Encode(msg); err != nil {
				fmt.Fprintf(os.Stderr, "child: reset: %v\n", err)
				return 1
			}
		case "memprofile":
			err := h.MemProfile(cmd.Path)
			msg := ack{OK: err == nil}
			if err != nil {
				msg.Err = err.Error()
			}
			if err := out.Encode(msg); err != nil {
				fmt.Fprintf(os.Stderr, "child: memprofile: %v\n", err)
				return 1
			}
		case "quit":
			stopHandler(h)
			return 0
		case "run":
			res := RunResult{}
			ex, ok := h.(Executor)
			if !ok {
				res.Err = "child: run is not supported"
			} else {
				var err error
				res, err = ex.Execute(cmd.N, cmd.Seed)
				if err != nil {
					res.Err = err.Error()
				}
			}
			if err := out.Encode(res); err != nil {
				fmt.Fprintf(os.Stderr, "child: run: %v\n", err)
				return 1
			}
		default:
			fmt.Fprintf(os.Stderr, "child: unknown command %q\n", cmd.Cmd)
			return 1
		}
	}
}

type readyMsg struct {
	Ready bool   `json:"ready"`
	Addr  string `json:"addr,omitempty"`
}

type command struct {
	Cmd  string `json:"cmd"`
	Path string `json:"path,omitempty"`
	N    int    `json:"n,omitempty"`
	Seed uint64 `json:"seed,omitempty"`
}

func stopHandler(h Handler) {
	if s, ok := h.(interface{ Stop() }); ok {
		s.Stop()
	}
}

// Executor is a child that runs a measured workload and returns the result
// on the command stream. The e2e direct baseline implements it.
type Executor interface {
	Execute(n int, seed uint64) (RunResult, error)
}

// RunResult is the direct baseline's measurement. Latencies are already
// reduced to quantiles so the command stream does not carry every sample.
type RunResult struct {
	P50Ns     int64            `json:"p50_ns"`
	P95Ns     int64            `json:"p95_ns"`
	P99Ns     int64            `json:"p99_ns"`
	P999Ns    int64            `json:"p999_ns"`
	ElapsedNs int64            `json:"elapsed_ns"`
	Before    harness.Snapshot `json:"before"`
	After     harness.Snapshot `json:"after"`
	Err       string           `json:"err,omitempty"`
}

type ack struct {
	OK  bool   `json:"ok"`
	Err string `json:"err,omitempty"`
}

// Proc is a running child.
type Proc struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	dec    *json.Decoder
	stderr *strings.Builder
	addr   string
	mu     sync.Mutex
}

// Start re-executes the current binary with role. extra files are inherited as
// fd 3 and up. cfg is JSON-encoded into EnvConfig.
func Start(role string, cfg any, extra []*os.File) (*Proc, error) {
	if cfg == nil {
		cfg = struct{}{}
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return nil, fmt.Errorf("child: encode config: %w", err)
	}

	cmd := exec.Command(os.Args[0])
	cmd.Env = childEnv(role, string(raw))
	cmd.ExtraFiles = extra
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("child: stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("child: stdout: %w", err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("child: start: %w", err)
	}

	p := &Proc{cmd: cmd, stdin: stdin, dec: json.NewDecoder(stdout), stderr: &stderr}
	if err := p.awaitReady(); err != nil {
		_ = p.kill()
		return nil, err
	}
	return p, nil
}

func (p *Proc) awaitReady() error {
	type result struct {
		msg readyMsg
		err error
	}
	ch := make(chan result, 1)
	go func() {
		var msg readyMsg
		err := p.dec.Decode(&msg)
		ch <- result{msg: msg, err: err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			return fmt.Errorf("child: ready: %w\nstderr:\n%s", r.err, p.stderr.String())
		}
		if !r.msg.Ready {
			return fmt.Errorf("child: not ready\nstderr:\n%s", p.stderr.String())
		}
		p.mu.Lock()
		p.addr = r.msg.Addr
		p.mu.Unlock()
		return nil
	case <-time.After(readyTimeout):
		return fmt.Errorf("child: ready timeout\nstderr:\n%s", p.stderr.String())
	}
}

// Addr is the address the child reported in its ready message.
// TCP listeners use it; other transports leave it empty.
func (p *Proc) Addr() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.addr
}

// Snapshot asks the child for its process counters.
func (p *Proc) Snapshot() (harness.Snapshot, error) {
	var snap harness.Snapshot
	if err := p.roundTrip(command{Cmd: "snapshot"}, &snap); err != nil {
		return harness.Snapshot{}, err
	}
	return snap, nil
}

// Execute asks the child to run n operations and return quantiles, the
// harness duration and the process snapshots that bracket that duration.
func (p *Proc) Execute(n int, seed uint64) (RunResult, error) {
	var res RunResult
	if err := p.roundTrip(command{Cmd: "run", N: n, Seed: seed}, &res); err != nil {
		return RunResult{}, err
	}
	if res.Err != "" {
		return res, fmt.Errorf("child: run: %s", res.Err)
	}
	return res, nil
}

// Reset asks the child to drop stored state.
func (p *Proc) Reset() error {
	var msg ack
	if err := p.roundTrip(command{Cmd: "reset"}, &msg); err != nil {
		return err
	}
	if !msg.OK {
		return fmt.Errorf("child: reset: %s", msg.Err)
	}
	return nil
}

// MemProfile asks the child to write a heap profile to path.
func (p *Proc) MemProfile(path string) error {
	var msg ack
	if err := p.roundTrip(command{Cmd: "memprofile", Path: path}, &msg); err != nil {
		return err
	}
	if !msg.OK {
		return fmt.Errorf("child: memprofile: %s", msg.Err)
	}
	return nil
}

// Quit tells the child to exit and waits for it. It kills the process if it stays up.
func (p *Proc) Quit() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cmd.Process == nil {
		return nil
	}
	_ = json.NewEncoder(p.stdin).Encode(command{Cmd: "quit"})
	_ = p.stdin.Close()
	done := make(chan error, 1)
	go func() { done <- p.cmd.Wait() }()
	select {
	case err := <-done:
		p.cmd.Process = nil
		return err
	case <-time.After(quitTimeout):
		return p.killLocked()
	}
}

func (p *Proc) roundTrip(cmd command, dst any) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := json.NewEncoder(p.stdin).Encode(cmd); err != nil {
		return fmt.Errorf("child: write %s: %w\nstderr:\n%s", cmd.Cmd, err, p.stderr.String())
	}
	if err := p.dec.Decode(dst); err != nil {
		return fmt.Errorf("child: read %s: %w\nstderr:\n%s", cmd.Cmd, err, p.stderr.String())
	}
	return nil
}

// CloseStdin closes the child's command stream. The child exits on EOF.
func (p *Proc) CloseStdin() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stdin.Close()
}

// Wait waits for the child to exit.
func (p *Proc) Wait() error {
	return p.cmd.Wait()
}

func (p *Proc) kill() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.killLocked()
}

func (p *Proc) killLocked() error {
	if p.cmd.Process == nil {
		return nil
	}
	err := p.cmd.Process.Kill()
	_ = p.cmd.Wait()
	p.cmd.Process = nil
	return err
}

func childEnv(role, cfg string) []string {
	procs := os.Getenv(envServerProcs)
	if procs == "" {
		procs = "4"
	}
	env := make([]string, 0, len(os.Environ())+3)
	for _, e := range os.Environ() {
		if strings.HasPrefix(e, EnvRole+"=") || strings.HasPrefix(e, EnvConfig+"=") || strings.HasPrefix(e, "GOMAXPROCS=") {
			continue
		}
		env = append(env, e)
	}
	return append(env, EnvRole+"="+role, EnvConfig+"="+cfg, "GOMAXPROCS="+procs)
}

func writeHeapProfile(path string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	runtime.GC()
	return pprof.WriteHeapProfile(f)
}

// ClientGOMAXPROCS is the requested client process limit, or 4.
func ClientGOMAXPROCS() int {
	return atoiDefault(os.Getenv(envClientProcs), 4)
}

func atoiDefault(s string, def int) int {
	if s == "" {
		return def
	}
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return def
		}
		n = n*10 + int(c-'0')
	}
	if n <= 0 {
		return def
	}
	return n
}
