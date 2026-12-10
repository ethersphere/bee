// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package rpc

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/rpc"
	"net/rpc/jsonrpc"
	"os"
	"runtime/pprof"
	"sync"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/grpc"

	"github.com/ethersphere/bee-diet/rpc-bench/internal/child"
	"github.com/ethersphere/bee-diet/rpc-bench/internal/fixture"
	"github.com/ethersphere/bee-diet/rpc-bench/internal/harness"
	"github.com/ethersphere/bee-diet/rpc-bench/internal/store"
	"github.com/ethersphere/bee-diet/rpc-bench/pb"
	"github.com/ethersphere/bee-diet/rpc-bench/pb/pbconnect"
	"github.com/ethersphere/bee-diet/rpc-bench/transport"
)

const (
	FWDefault     = "grpc-default"
	FWTuned       = "grpc-tuned"
	FWVT          = "grpc-vt"
	FWUnsafe      = "grpc-vt-unsafe"
	FWRef         = "grpc-vt-ref"
	FWConnect     = "connect-proto"
	FWConnectGRPC = "connect-grpc"
	FWJSON        = "jsonrpc"
	FWRaw         = "raw"
	FWDefault32   = "grpc-default-32conn"

	// Role is the child process that serves ChunkService.
	Role = "rpc-server"

	// PreloadN is the number of chunks a Get server stores before ready.
	PreloadN = 10_000

	getSeed     = 0x67657401
	readySeed   = 0x7265616479
	warmupN     = 1000
	readyWait   = 15 * time.Second
	dialTimeout = 15 * time.Second
)

// Frameworks is the benchmark order. grpc-vt-unsafe is a negative control and
// is measured by TestInterleavedVerify, not by the speed bench.
// grpc-vt-ref is reported for uds only. grpc-default-32conn is the same
// server as grpc-default with one connection per worker.
func Frameworks() []string {
	return []string{
		FWDefault, FWTuned, FWVT, FWRef, FWConnect, FWConnectGRPC, FWJSON, FWRaw, FWDefault32,
	}
}

// Transports is the layer 2 matrix for one framework.
// shm-spin is included for grpc-default and raw because layer 1 showed it
// well ahead of shm-doorbell. bufconn is the in-process grpc-default row.
func Transports(fw string) []transport.Kind {
	base := []transport.Kind{transport.KindTCP, transport.KindUDS, transport.KindShmDoorbell}
	switch fw {
	case FWDefault:
		return append(base, transport.KindShmSpin, transport.KindBufconn)
	case FWRaw:
		return append(base, transport.KindShmSpin)
	case FWRef:
		return []transport.Kind{transport.KindUDS}
	default:
		return base
	}
}

// Concurrencies is c for a framework. The 32-connection row is only c=32.
func Concurrencies(fw string) []int {
	if fw == FWDefault32 {
		return []int{32}
	}
	return []int{1, 32}
}

// ConnCount is how many connections the framework opens.
// gRPC, Connect and JSON-RPC multiplex on one connection.
// raw and grpc-default-32conn use one connection per worker.
func ConnCount(fw string, workers int) int {
	if fw == FWRaw || fw == FWDefault32 {
		return workers
	}
	return 1
}

func serverFW(fw string) string {
	if fw == FWDefault32 {
		return FWDefault
	}
	return fw
}

type serverConfig struct {
	FW           string `json:"fw"`
	StaticWindow bool   `json:"static_window"`
	transport.Config
}

// Session is one client plus its server. Close quits the child.
type Session struct {
	proc    *child.Proc
	stop    func()
	release func()
	op      string
	call    caller
	once    sync.Once
}

// Child is the server process, or nil when the server is in this process.
func (s *Session) Child() *child.Proc { return s.proc }

// Put stores one chunk through the framework.
func (s *Session) Put(ctx context.Context, worker int, addr, data []byte) error {
	return s.call.Put(ctx, worker, addr, data)
}

// Get fetches one chunk. release frees a zero-copy buffer and is nil when
// the returned slices are already owned by the caller. Call release after
// the bytes have been read.
func (s *Session) Get(ctx context.Context, worker int, addr []byte) (gotAddr, gotData []byte, release func(), err error) {
	return s.call.Get(ctx, worker, addr)
}

// Close stops the client and the server. It is safe to call more than once.
func (s *Session) Close() {
	s.once.Do(func() {
		if s.call != nil {
			_ = s.call.Close()
		}
		if s.stop != nil {
			s.stop()
		}
		if s.proc != nil {
			_ = s.proc.Quit()
		}
		if s.release != nil {
			s.release()
		}
	})
}

// Open starts a server and a client. staticWindow disables gRPC's BDP
// estimator so tests can run under the race detector.
func Open(fw string, kind transport.Kind, op string, workers int, staticWindow bool) (*Session, error) {
	if workers < 1 {
		return nil, fmt.Errorf("rpc: workers %d", workers)
	}
	n := ConnCount(fw, workers)
	sess, err := start(fw, kind, op, n, staticWindow)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), readyWait)
	defer cancel()
	if err := sess.waitReady(ctx); err != nil {
		sess.Close()
		return nil, err
	}
	return sess, nil
}

func start(fw string, kind transport.Kind, op string, conns int, static bool) (*Session, error) {
	if kind == transport.KindBufconn || kind == transport.KindNetPipe {
		return startLocal(fw, kind, op, conns, static)
	}
	return startChild(fw, kind, op, conns, static)
}

func startLocal(fw string, kind transport.Kind, op string, conns int, static bool) (*Session, error) {
	ln, dial, release, err := transport.ListenLocal(kind, conns)
	if err != nil {
		return nil, err
	}
	st := newStore(serverFW(fw), op)
	stop, err := Serve(serverFW(fw), st, ln, static)
	if err != nil {
		release()
		return nil, err
	}
	call, err := newCaller(fw, dial, conns, static)
	if err != nil {
		stop()
		release()
		return nil, err
	}
	return &Session{stop: stop, release: release, op: op, call: call}, nil
}

func startChild(fw string, kind transport.Kind, op string, conns int, static bool) (*Session, error) {
	tcfg := transport.Config{Kind: kind, Channels: conns, Op: op}
	extra, childCfg, release, err := transport.ChildSetup(kind, tcfg)
	if err != nil {
		return nil, err
	}
	cfg := serverConfig{FW: serverFW(fw), StaticWindow: static, Config: childCfg}
	proc, err := child.Start(Role, cfg, extra)
	if err != nil {
		if release != nil {
			release()
		}
		return nil, err
	}
	transport.ReleaseChildEnds(childCfg)
	if childCfg.Addr == "" {
		childCfg.Addr = proc.Addr()
	}
	dial := transport.Dialer(kind, childCfg)
	call, err := newCaller(fw, dial, conns, static)
	if err != nil {
		_ = proc.Quit()
		if release != nil {
			release()
		}
		return nil, err
	}
	return &Session{proc: proc, release: release, op: op, call: call}, nil
}

func newStore(fw, op string) *store.MemStore {
	st := &store.MemStore{CopyOnPut: fw == FWRef}
	if op == "get" {
		st.Preload(getSeed, PreloadN)
	}
	return st
}

type caller interface {
	Put(ctx context.Context, worker int, addr, data []byte) error
	Get(ctx context.Context, worker int, addr []byte) (gotAddr, gotData []byte, release func(), err error)
	Close() error
}

// Caller is the client side of one framework.
type Caller = caller

// NewCaller dials fw. conns is the number of connections the client opens.
func NewCaller(fw string, dial func(context.Context) (net.Conn, error), conns int, static bool) (Caller, error) {
	return newCaller(fw, dial, conns, static)
}

func newCaller(fw string, dial func(context.Context) (net.Conn, error), conns int, static bool) (caller, error) {
	ctx, cancel := context.WithTimeout(context.Background(), dialTimeout)
	defer cancel()
	switch fw {
	case FWDefault, FWTuned, FWVT, FWUnsafe, FWRef, FWDefault32:
		return newGRPCCaller(fw, dial, conns, static)
	case FWConnect, FWConnectGRPC:
		return newConnectCaller(fw, dial), nil
	case FWJSON:
		return newJSONCaller(ctx, dial)
	case FWRaw:
		return newRawCaller(ctx, dial, conns)
	default:
		return nil, fmt.Errorf("rpc: unknown framework %q", fw)
	}
}

func (s *Session) waitReady(ctx context.Context) error {
	var addr [fixture.AddressSize]byte
	data := make([]byte, fixture.DataSize)
	var err error
	for ctx.Err() == nil {
		if s.op == "get" {
			fixture.FillAddress(&addr, getSeed, permAt(0))
			_, _, release, getErr := s.Get(ctx, 0, addr[:])
			if release != nil {
				release()
			}
			err = getErr
		} else {
			fixture.FillAddress(&addr, readySeed, 0)
			fixture.FillData(data, readySeed, 0)
			err = s.Put(ctx, 0, addr[:], data)
		}
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("rpc: server not ready: %w", err)
		case <-time.After(20 * time.Millisecond):
		}
	}
	return fmt.Errorf("rpc: server not ready: %w", err)
}

type grpcCaller struct {
	conns []*grpc.ClientConn
	stubs []pb.ChunkServiceClient
	rel   *refCodec
}

func newGRPCCaller(fw string, dial func(context.Context) (net.Conn, error), conns int, static bool) (*grpcCaller, error) {
	var rel *refCodec
	if fw == FWRef {
		rel = newRefCodec()
	}
	opts := grpcDialOpts(fw, dial, rel, static)
	c := &grpcCaller{rel: rel}
	for range conns {
		cc, err := grpc.NewClient("passthrough:///bench", opts...)
		if err != nil {
			_ = c.Close()
			return nil, err
		}
		cc.Connect()
		c.conns = append(c.conns, cc)
		c.stubs = append(c.stubs, pb.NewChunkServiceClient(cc))
	}
	return c, nil
}

func (c *grpcCaller) stub(worker int) pb.ChunkServiceClient {
	if len(c.stubs) == 1 {
		return c.stubs[0]
	}
	return c.stubs[worker]
}

func (c *grpcCaller) Put(ctx context.Context, worker int, addr, data []byte) error {
	resp, err := c.stub(worker).Put(ctx, &pb.PutRequest{Address: addr, Data: data})
	c.release(resp)
	return err
}

func (c *grpcCaller) Get(ctx context.Context, worker int, addr []byte) ([]byte, []byte, func(), error) {
	resp, err := c.stub(worker).Get(ctx, &pb.GetRequest{Address: addr})
	if err != nil {
		c.release(resp)
		return nil, nil, nil, err
	}
	rel := func() { c.release(resp) }
	if c.rel == nil {
		rel = nil
	}
	return resp.GetAddress(), resp.GetData(), rel, nil
}

func (c *grpcCaller) release(v any) {
	if c.rel != nil {
		c.rel.Release(v)
	}
}

func (c *grpcCaller) Close() error {
	var err error
	for _, cc := range c.conns {
		if e := cc.Close(); e != nil && err == nil {
			err = e
		}
	}
	return err
}

type connectCaller struct {
	client pbconnect.ChunkServiceClient
	http   *http.Client
}

func newConnectCaller(fw string, dial func(context.Context) (net.Conn, error)) *connectCaller {
	tr := &http.Transport{
		Protocols:           unencryptedHTTP2(),
		MaxConnsPerHost:     1,
		MaxIdleConns:        1,
		MaxIdleConnsPerHost: 1,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dial(ctx)
		},
	}
	var opts []connect.ClientOption
	opts = append(opts, connect.WithAcceptCompression("gzip", nil, nil))
	if fw == FWConnectGRPC {
		opts = append(opts, connect.WithGRPC())
	}
	httpc := &http.Client{Transport: tr}
	return &connectCaller{
		client: pbconnect.NewChunkServiceClient(httpc, "http://bench", opts...),
		http:   httpc,
	}
}

func (c *connectCaller) Put(ctx context.Context, _ int, addr, data []byte) error {
	_, err := c.client.Put(ctx, connect.NewRequest(&pb.PutRequest{Address: addr, Data: data}))
	return err
}

func (c *connectCaller) Get(ctx context.Context, _ int, addr []byte) ([]byte, []byte, func(), error) {
	resp, err := c.client.Get(ctx, connect.NewRequest(&pb.GetRequest{Address: addr}))
	if err != nil {
		return nil, nil, nil, err
	}
	return resp.Msg.GetAddress(), resp.Msg.GetData(), nil, nil
}

func (c *connectCaller) Close() error {
	c.http.CloseIdleConnections()
	return nil
}

type jsonCaller struct {
	client *rpc.Client
	conn   net.Conn
}

func newJSONCaller(ctx context.Context, dial func(context.Context) (net.Conn, error)) (*jsonCaller, error) {
	conn, err := dial(ctx)
	if err != nil {
		return nil, err
	}
	return &jsonCaller{
		client: rpc.NewClientWithCodec(jsonrpc.NewClientCodec(conn)),
		conn:   conn,
	}, nil
}

func (c *jsonCaller) Put(ctx context.Context, _ int, addr, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.client.Call(jsonRPCService+".Put", &PutArgs{Address: addr, Data: data}, &PutReply{})
}

func (c *jsonCaller) Get(ctx context.Context, _ int, addr []byte) ([]byte, []byte, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, err
	}
	var reply GetReply
	if err := c.client.Call(jsonRPCService+".Get", &GetArgs{Address: addr}, &reply); err != nil {
		return nil, nil, nil, err
	}
	return reply.Address, reply.Data, nil, nil
}

func (c *jsonCaller) Close() error {
	err := c.client.Close()
	_ = c.conn.Close()
	return err
}

type rawCaller struct {
	conns []*rawConn
}

type rawConn struct {
	c    net.Conn
	read []byte
	body []byte
}

func newRawCaller(ctx context.Context, dial func(context.Context) (net.Conn, error), conns int) (*rawCaller, error) {
	c := &rawCaller{}
	for range conns {
		conn, err := dial(ctx)
		if err != nil {
			_ = c.Close()
			return nil, err
		}
		c.conns = append(c.conns, &rawConn{
			c:    conn,
			read: make([]byte, rawMaxFrame),
			body: make([]byte, rawMaxFrame),
		})
	}
	return c, nil
}

func (c *rawCaller) conn(worker int) *rawConn {
	if len(c.conns) == 1 {
		return c.conns[0]
	}
	return c.conns[worker]
}

func (c *rawCaller) Put(ctx context.Context, worker int, addr, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.conn(worker).put(addr, data)
}

func (c *rawCaller) Get(ctx context.Context, worker int, addr []byte) ([]byte, []byte, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, err
	}
	gotAddr, gotData, err := c.conn(worker).get(addr)
	return gotAddr, gotData, nil, err
}

func (c *rawCaller) Close() error {
	var err error
	for _, cn := range c.conns {
		if cn == nil {
			continue
		}
		if e := cn.c.Close(); e != nil && err == nil {
			err = e
		}
	}
	return err
}

func (r *rawConn) put(addr, data []byte) error {
	body := r.body[:fixture.AddressSize+4+len(data)]
	copy(body, addr)
	binary.LittleEndian.PutUint32(body[fixture.AddressSize:fixture.AddressSize+4], uint32(len(data)))
	copy(body[fixture.AddressSize+4:], data)
	if err := writeFrame(r.c, body); err != nil {
		return err
	}
	resp, err := readFrame(r.c, r.read)
	if err != nil {
		return err
	}
	if len(resp) != 1 || resp[0] != 0 {
		if len(resp) == 0 {
			return errors.New("rpc: empty put response")
		}
		return errors.New(string(resp))
	}
	return nil
}

func (r *rawConn) get(addr []byte) ([]byte, []byte, error) {
	if err := writeFrame(r.c, addr); err != nil {
		return nil, nil, err
	}
	resp, err := readFrame(r.c, r.read)
	if err != nil {
		return nil, nil, err
	}
	if len(resp) == 0 || resp[0] != 0 {
		if len(resp) == 0 {
			return nil, nil, errors.New("rpc: empty get response")
		}
		return nil, nil, errors.New(string(resp))
	}
	wire := resp[1:]
	if len(wire) != fixture.AddressSize+4+fixture.DataSize {
		return nil, nil, fmt.Errorf("rpc: raw response size %d", len(wire))
	}
	n := binary.LittleEndian.Uint32(wire[fixture.AddressSize : fixture.AddressSize+4])
	if int(n) != fixture.DataSize {
		return nil, nil, fmt.Errorf("rpc: raw data length %d", n)
	}
	gotAddr := append([]byte(nil), wire[:fixture.AddressSize]...)
	gotData := append([]byte(nil), wire[fixture.AddressSize+4:]...)
	return gotAddr, gotData, nil
}

var (
	permOnce sync.Once
	getPerm  [PreloadN]uint64
)

// GetSeed is the seed of chunks a Get server preloads.
func GetSeed() uint64 { return getSeed }

// Perm is the deterministic index permutation used by Get.
func Perm(i int) uint64 { return permAt(i) }

func permAt(i int) uint64 {
	permOnce.Do(func() {
		for n := range getPerm {
			getPerm[n] = uint64(n)
		}
		var s uint64 = 0x123456789abcdef
		for n := len(getPerm) - 1; n > 0; n-- {
			s = s*6364136223846793005 + 1
			j := int(s % uint64(n+1))
			getPerm[n], getPerm[j] = getPerm[j], getPerm[n]
		}
	})
	if i < 0 {
		i = 0
	}
	return getPerm[i%len(getPerm)]
}

// server is the child role. One process serves one session.
type server struct {
	st *store.MemStore
	op string
}

func (s *server) Start() (string, error) {
	var cfg serverConfig
	if err := json.Unmarshal([]byte(os.Getenv(child.EnvConfig)), &cfg); err != nil {
		return "", fmt.Errorf("rpc: config: %w", err)
	}
	s.op = cfg.Op
	s.st = newStore(cfg.FW, cfg.Op)
	ln, err := transport.Listen(cfg.Kind, cfg.Config)
	if err != nil {
		return "", err
	}
	if _, err := Serve(cfg.FW, s.st, ln, cfg.StaticWindow); err != nil {
		_ = ln.Close()
		return "", err
	}
	if ln.Addr() == nil {
		return "", nil
	}
	return ln.Addr().String(), nil
}

func (s *server) Snapshot() harness.Snapshot { return harness.TakeSnapshot() }

func (s *server) Reset() error {
	if s.st == nil {
		return nil
	}
	s.st.Reset()
	if s.op == "get" {
		s.st.Preload(getSeed, PreloadN)
	}
	return nil
}

func (s *server) MemProfile(path string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return pprof.Lookup("allocs").WriteTo(f, 0)
}

func init() {
	// The re-executed test binary must see the role before main.
	child.Handle(Role, &server{})
}
