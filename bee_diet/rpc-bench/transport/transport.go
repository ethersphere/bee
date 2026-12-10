// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package transport moves chunk-sized byte streams between processes.
// Every transport is a net.Conn so a later layer can hand the same
// connection to gRPC, ConnectRPC, or JSON-RPC.
package transport

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"golang.org/x/sys/unix"
	"google.golang.org/grpc/test/bufconn"

	"github.com/ethersphere/bee-diet/rpc-bench/internal/child"
)

// Kind selects a transport.
type Kind string

const (
	KindNetPipe     Kind = "netpipe"      // net.Pipe, one process
	KindBufconn     Kind = "bufconn"      // gRPC bufconn, one process
	KindTCP         Kind = "tcp"          // 127.0.0.1, TCP_NODELAY
	KindUDS         Kind = "uds"          // unix stream socket
	KindPipe        Kind = "pipe"         // os.Pipe pairs, two processes
	KindShmSpin     Kind = "shm-spin"     // shared memory, busy poll
	KindShmDoorbell Kind = "shm-doorbell" // shared memory, eventfd wakeup

	// Role is the child process role that serves the frame protocol.
	Role = "transport-server"

	// DefaultRingSize is the shared-memory ring capacity in bytes.
	DefaultRingSize = 1 << 20

	// shmBackend is "memfd" or "file". Tests and the summary read it.
	shmBackend = "memfd"
)

// Kinds is the benchmark order.
func Kinds() []Kind {
	return []Kind{
		KindNetPipe, KindBufconn, KindTCP, KindUDS, KindPipe, KindShmSpin, KindShmDoorbell,
	}
}

// Config is sent to the child as JSON.
type Config struct {
	Kind     Kind   `json:"kind"`
	Addr     string `json:"addr,omitempty"`
	Channels int    `json:"channels"`
	RingSize int    `json:"ring_size"`
	Op       string `json:"op"`
	Mode     string `json:"mode,omitempty"` // frame (default), grpc, jsonrpc
	ParentID uint64 `json:"parent_id,omitempty"`
}

func (c Config) norm() (Config, error) {
	if c.Channels <= 0 {
		c.Channels = 1
	}
	if c.RingSize == 0 {
		c.RingSize = DefaultRingSize
	}
	if c.RingSize < 64 || c.RingSize&(c.RingSize-1) != 0 {
		return Config{}, fmt.Errorf("transport: ring size %d must be a power of two >= 64", c.RingSize)
	}
	if c.Op == "" {
		c.Op = "put"
	}
	if c.Mode == "" {
		c.Mode = "frame"
	}
	return c, nil
}

// SHMBackend reports how shared memory was created. It is "memfd" unless
// memfd is unavailable, in which case a file under /dev/shm is used.
func SHMBackend() string {
	s, _ := shmBackendName.Load().(string)
	return s
}

// atomic.Value holds a string. This Go release has no atomic.String.
var shmBackendName atomic.Value

func init() {
	shmBackendName.Store(shmBackend)
	child.Handle(Role, child.HandlerFunc(startChild))
}

type parentState struct {
	conns     []net.Conn
	childEnds []*os.File
	next      atomic.Int64
	cleanup   func()
}

var parents sync.Map // uint64 -> *parentState

var parentSeq atomic.Uint64

func putState(st *parentState) uint64 {
	id := parentSeq.Add(1)
	parents.Store(id, st)
	return id
}

func stateOf(id uint64) (*parentState, error) {
	v, ok := parents.Load(id)
	if !ok {
		return nil, fmt.Errorf("transport: unknown session %d", id)
	}
	return v.(*parentState), nil
}

// ChildSetup prepares sockets, pipes, or a shared mapping before the child starts.
// extra is passed to the child as fds 3 and up. childCfg is the JSON config.
// cleanup releases parent-side resources; it is safe to call more than once.
func ChildSetup(kind Kind, cfg Config) (extra []*os.File, childCfg Config, cleanup func(), err error) {
	cfg.Kind = kind
	cfg, err = cfg.norm()
	if err != nil {
		return nil, Config{}, nil, err
	}
	switch kind {
	case KindNetPipe, KindBufconn:
		return nil, Config{}, nil, fmt.Errorf("transport: %s stays in the parent process", kind)
	case KindTCP:
		cfg.ParentID = 0
		return nil, cfg, func() {}, nil
	case KindUDS:
		return setupUDS(cfg)
	case KindPipe:
		return setupPipe(cfg)
	case KindShmSpin:
		return setupSHM(cfg, false)
	case KindShmDoorbell:
		return setupSHM(cfg, true)
	default:
		return nil, Config{}, nil, fmt.Errorf("transport: unknown kind %q", kind)
	}
}

func setupUDS(cfg Config) ([]*os.File, Config, func(), error) {
	path := filepath.Join(os.TempDir(), fmt.Sprintf("brb-%d-%d", os.Getpid(), parentSeq.Add(1)))
	if len(path) >= 108 {
		return nil, Config{}, nil, fmt.Errorf("transport: uds path too long: %s", path)
	}
	cfg.Addr = path
	cleanup := func() { _ = os.Remove(path) }
	return nil, cfg, cleanup, nil
}

func setupPipe(cfg Config) ([]*os.File, Config, func(), error) {
	st := &parentState{}
	st.conns = make([]net.Conn, cfg.Channels)
	extra := make([]*os.File, 0, cfg.Channels*2)
	var closeAll func()
	closeAll = func() {
		for _, c := range st.conns {
			if c != nil {
				_ = c.Close()
			}
		}
		for _, f := range st.childEnds {
			if f != nil {
				_ = f.Close()
			}
		}
	}
	for i := 0; i < cfg.Channels; i++ {
		// Parent writes pw, child reads cr.
		cr, pw, err := os.Pipe()
		if err != nil {
			closeAll()
			return nil, Config{}, nil, err
		}
		// Child writes cw, parent reads pr.
		pr, cw, err := os.Pipe()
		if err != nil {
			_ = cr.Close()
			_ = pw.Close()
			closeAll()
			return nil, Config{}, nil, err
		}
		st.conns[i] = newDuplex(pr, pw, endpoint{"pipe", "parent"})
		extra = append(extra, cr, cw)
		st.childEnds = append(st.childEnds, cr, cw)
	}
	id := putState(st)
	cfg.ParentID = id
	st.cleanup = func() {
		closeAll()
		parents.Delete(id)
	}
	return extra, cfg, st.cleanup, nil
}

// ReleaseChildEnds closes pipe ends that belong to the child.
// Call it after the child has started so a later Close delivers EOF.
// Shared-memory descriptors stay open: both processes use them.
func ReleaseChildEnds(cfg Config) {
	if cfg.Kind != KindPipe || cfg.ParentID == 0 {
		return
	}
	st, err := stateOf(cfg.ParentID)
	if err != nil {
		return
	}
	for _, f := range st.childEnds {
		_ = f.Close()
	}
	st.childEnds = nil
}

// Dialer returns a function that opens the next channel.
// Pipe and shared memory hand out connections created by ChildSetup, in order.
func Dialer(kind Kind, cfg Config) func(ctx context.Context) (net.Conn, error) {
	return func(ctx context.Context) (net.Conn, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		switch kind {
		case KindTCP:
			var d net.Dialer
			c, err := d.DialContext(ctx, "tcp", cfg.Addr)
			if err != nil {
				return nil, err
			}
			if tc, ok := c.(*net.TCPConn); ok {
				_ = tc.SetNoDelay(true)
			}
			return c, nil
		case KindUDS:
			var d net.Dialer
			return d.DialContext(ctx, "unix", cfg.Addr)
		case KindPipe, KindShmSpin, KindShmDoorbell, KindNetPipe, KindBufconn:
			st, err := stateOf(cfg.ParentID)
			if err != nil {
				return nil, err
			}
			i := int(st.next.Add(1) - 1)
			if i >= len(st.conns) {
				return nil, fmt.Errorf("transport: channel %d of %d", i, len(st.conns))
			}
			return st.conns[i], nil
		default:
			return nil, fmt.Errorf("transport: dial %q", kind)
		}
	}
}

// Listen listens in the child. Pipe and shared memory return the inherited channels.
func Listen(kind Kind, cfg Config) (net.Listener, error) {
	var err error
	cfg, err = cfg.norm()
	if err != nil {
		return nil, err
	}
	switch kind {
	case KindTCP:
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		return ln, nil
	case KindUDS:
		_ = os.Remove(cfg.Addr)
		return net.Listen("unix", cfg.Addr)
	case KindPipe:
		return listenPipe(cfg)
	case KindShmSpin:
		return listenSHM(cfg, false)
	case KindShmDoorbell:
		return listenSHM(cfg, true)
	default:
		return nil, fmt.Errorf("transport: listen %q is in-process", kind)
	}
}

func listenPipe(cfg Config) (net.Listener, error) {
	conns := make([]net.Conn, cfg.Channels)
	for i := 0; i < cfg.Channels; i++ {
		r := os.NewFile(uintptr(3+2*i), "pipe-r")
		w := os.NewFile(uintptr(3+2*i+1), "pipe-w")
		conns[i] = newDuplex(r, w, endpoint{"pipe", "child"})
	}
	return newPreload(conns, endpoint{"pipe", "child"}), nil
}

// ListenLocal builds both ends in this process. The returned dialer yields client
// connections; Accept on the listener yields the matching server connections.
func ListenLocal(kind Kind, channels int) (net.Listener, func(context.Context) (net.Conn, error), func(), error) {
	cfg := Config{Kind: kind, Channels: channels, Op: "put"}
	cfg, err := cfg.norm()
	if err != nil {
		return nil, nil, nil, err
	}
	switch kind {
	case KindNetPipe:
		return listenNetPipe(cfg)
	case KindBufconn:
		return listenBuf(cfg)
	case KindTCP:
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, nil, nil, err
		}
		dial := func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			c, err := d.DialContext(ctx, "tcp", ln.Addr().String())
			if err != nil {
				return nil, err
			}
			if tc, ok := c.(*net.TCPConn); ok {
				_ = tc.SetNoDelay(true)
			}
			return c, nil
		}
		return ln, dial, func() { _ = ln.Close() }, nil
	case KindUDS:
		_, childCfg, cleanup, err := setupUDS(cfg)
		if err != nil {
			return nil, nil, nil, err
		}
		ln, err := net.Listen("unix", childCfg.Addr)
		if err != nil {
			cleanup()
			return nil, nil, nil, err
		}
		dial := func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", childCfg.Addr)
		}
		return ln, dial, func() { _ = ln.Close(); cleanup() }, nil
	case KindPipe:
		client, server, err := pipePairs(cfg.Channels)
		if err != nil {
			return nil, nil, nil, err
		}
		return preloadDial(client, server, endpoint{"pipe", "local"})
	case KindShmSpin:
		client, server, cleanup, err := shmPairs(cfg.Channels, cfg.RingSize, false)
		if err != nil {
			return nil, nil, nil, err
		}
		ln, dial, closeConns, err := preloadDial(client, server, endpoint{"shm", "local"})
		if err != nil {
			cleanup()
			return nil, nil, nil, err
		}
		return ln, dial, func() { closeConns(); cleanup() }, nil
	case KindShmDoorbell:
		client, server, cleanup, err := shmPairs(cfg.Channels, cfg.RingSize, true)
		if err != nil {
			return nil, nil, nil, err
		}
		ln, dial, closeConns, err := preloadDial(client, server, endpoint{"shm", "local"})
		if err != nil {
			cleanup()
			return nil, nil, nil, err
		}
		return ln, dial, func() { closeConns(); cleanup() }, nil
	default:
		return nil, nil, nil, fmt.Errorf("transport: local %q", kind)
	}
}

func listenBuf(cfg Config) (net.Listener, func(context.Context) (net.Conn, error), func(), error) {
	ln := bufconn.Listen(cfg.RingSize)
	dial := func(context.Context) (net.Conn, error) { return ln.Dial() }
	return ln, dial, func() { _ = ln.Close() }, nil
}

func listenNetPipe(cfg Config) (net.Listener, func(context.Context) (net.Conn, error), func(), error) {
	client := make([]net.Conn, cfg.Channels)
	server := make([]net.Conn, cfg.Channels)
	for i := 0; i < cfg.Channels; i++ {
		c, s := net.Pipe()
		client[i] = c
		server[i] = s
	}
	return preloadDial(client, server, endpoint{"netpipe", "local"})
}

func preloadDial(client, server []net.Conn, addr net.Addr) (net.Listener, func(context.Context) (net.Conn, error), func(), error) {
	st := &parentState{conns: client}
	id := putState(st)
	ln := newPreload(server, addr)
	dial := Dialer(KindNetPipe, Config{ParentID: id})
	cleanup := func() {
		_ = ln.Close()
		for _, c := range client {
			_ = c.Close()
		}
		for _, c := range server {
			_ = c.Close()
		}
		parents.Delete(id)
	}
	return ln, dial, cleanup, nil
}

func pipePairs(n int) (client, server []net.Conn, err error) {
	client = make([]net.Conn, n)
	server = make([]net.Conn, n)
	for i := 0; i < n; i++ {
		cr, pw, e := os.Pipe()
		if e != nil {
			err = e
			break
		}
		pr, cw, e := os.Pipe()
		if e != nil {
			_ = cr.Close()
			_ = pw.Close()
			err = e
			break
		}
		client[i] = newDuplex(pr, pw, endpoint{"pipe", "parent"})
		server[i] = newDuplex(cr, cw, endpoint{"pipe", "child"})
	}
	if err != nil {
		for _, c := range client {
			if c != nil {
				_ = c.Close()
			}
		}
		for _, c := range server {
			if c != nil {
				_ = c.Close()
			}
		}
		return nil, nil, err
	}
	return client, server, nil
}

func loadConfig() (Config, error) {
	var cfg Config
	if err := json.Unmarshal([]byte(os.Getenv(child.EnvConfig)), &cfg); err != nil {
		return Config{}, fmt.Errorf("transport: config: %w", err)
	}
	return cfg.norm()
}

// Open returns one client connection and one server connection in this process.
func Open(kind Kind) (net.Conn, net.Conn, func(), error) {
	ln, dial, release, err := ListenLocal(kind, 1)
	if err != nil {
		return nil, nil, nil, err
	}
	type dialed struct {
		c   net.Conn
		err error
	}
	errc := make(chan dialed, 1)
	go func() {
		c, e := dial(context.Background())
		errc <- dialed{c, e}
	}()
	srv, aerr := ln.Accept()
	d := <-errc
	if d.err != nil || aerr != nil {
		if d.c != nil {
			_ = d.c.Close()
		}
		if srv != nil {
			_ = srv.Close()
		}
		release()
		if d.err != nil {
			return nil, nil, nil, d.err
		}
		return nil, nil, nil, aerr
	}
	client := d.c
	return client, srv, func() {
		_ = client.Close()
		_ = srv.Close()
		release()
	}, nil
}

// memfd or a file in /dev/shm. The name is recorded for the summary.
func createSHMFile(size int) (*os.File, error) {
	fd, err := unix.MemfdCreate("rpcbench", unix.MFD_CLOEXEC)
	if err == nil {
		if err := unix.Ftruncate(fd, int64(size)); err != nil {
			_ = unix.Close(fd)
			return nil, err
		}
		shmBackendName.Store("memfd")
		return os.NewFile(uintptr(fd), "rpcbench"), nil
	}
	f, ferr := os.CreateTemp("/dev/shm", "rpcbench-*")
	if ferr != nil {
		return nil, fmt.Errorf("transport: memfd: %w; /dev/shm: %v", err, ferr)
	}
	if err := f.Truncate(int64(size)); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return nil, err
	}
	shmBackendName.Store("file:" + f.Name())
	return f, nil
}
