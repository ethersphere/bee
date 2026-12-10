// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package transport

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/rpc"
	"net/rpc/jsonrpc"
	"os"

	"google.golang.org/grpc"

	"github.com/ethersphere/bee-diet/rpc-bench/internal/child"
	"github.com/ethersphere/bee-diet/rpc-bench/internal/fixture"
	"github.com/ethersphere/bee-diet/rpc-bench/pb"
)

const (
	putSeed  = 0x70757401
	getSeed  = 0x67657401
	getSlots = 1024
)

// FrameCap is the largest frame the benchmark writes, including the length prefix.
func FrameCap() int {
	return 4 + 8 + fixture.AddressSize + fixture.DataSize
}

// StartChild runs the server in a re-executed test binary.
// cleanup quits the child and releases sockets and mappings.
func StartChild(cfg Config) (proc *child.Proc, dial func(context.Context) (net.Conn, error), cleanup func(), err error) {
	cfg, err = cfg.norm()
	if err != nil {
		return nil, nil, nil, err
	}
	extra, childCfg, release, err := ChildSetup(cfg.Kind, cfg)
	if err != nil {
		return nil, nil, nil, err
	}
	proc, err = child.Start(Role, childCfg, extra)
	if err != nil {
		if release != nil {
			release()
		}
		return nil, nil, nil, err
	}
	ReleaseChildEnds(childCfg)
	if childCfg.Addr == "" {
		childCfg.Addr = proc.Addr()
	}
	dial = Dialer(cfg.Kind, childCfg)
	cleanup = func() {
		_ = proc.Quit()
		if release != nil {
			release()
		}
	}
	return proc, dial, cleanup, nil
}

// StartLocal runs the frame server in this process. Used for net.Pipe and bufconn.
func StartLocal(kind Kind, op string, channels int) (func(context.Context) (net.Conn, error), func(), error) {
	ln, dial, cleanup, err := ListenLocal(kind, channels)
	if err != nil {
		return nil, nil, err
	}
	go serveFrames(ln, Config{Op: op, Channels: channels})
	return dial, cleanup, nil
}

func startChild() (string, error) {
	cfg, err := loadConfig()
	if err != nil {
		return "", err
	}
	ln, err := Listen(cfg.Kind, cfg)
	if err != nil {
		return "", err
	}
	switch cfg.Mode {
	case "grpc":
		go serveGRPC(ln)
	case "jsonrpc":
		go serveJSONRPC(ln, cfg.Channels)
	default:
		go serveFrames(ln, cfg)
	}
	if ln.Addr() == nil {
		return "", nil
	}
	return ln.Addr().String(), nil
}

func serveFrames(ln net.Listener, cfg Config) {
	for range cfg.Channels {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go serveConn(conn, cfg.Op)
	}
}

// serveConn reads frames into one reused buffer. It must not allocate per frame.
func serveConn(conn net.Conn, op string) {
	defer conn.Close()
	var lenBuf [4]byte
	payload := make([]byte, 8+fixture.AddressSize+fixture.DataSize)
	var reply [12]byte
	var seqBuf [8]byte
	var bodies [][]byte
	if op == "get" {
		bodies = make([][]byte, getSlots)
		for i := range bodies {
			body := make([]byte, fixture.AddressSize+fixture.DataSize)
			var addr [fixture.AddressSize]byte
			fixture.FillAddress(&addr, getSeed, uint64(i))
			copy(body, addr[:])
			fixture.FillData(body[fixture.AddressSize:], getSeed, uint64(i))
			bodies[i] = body
		}
	}
	var expect uint64
	for {
		if _, err := io.ReadFull(conn, lenBuf[:]); err != nil {
			return
		}
		n := binary.LittleEndian.Uint32(lenBuf[:])
		if n < 8 || int(n) > len(payload) {
			fmt.Fprintf(os.Stderr, "transport: bad frame %d\n", n)
			return
		}
		if _, err := io.ReadFull(conn, payload[:n]); err != nil {
			return
		}
		seq := binary.LittleEndian.Uint64(payload[:8])
		if seq != expect {
			fmt.Fprintf(os.Stderr, "transport: seq %d want %d\n", seq, expect)
			return
		}
		expect++
		if op == "put" {
			if int(n) != 8+fixture.AddressSize+fixture.DataSize {
				fmt.Fprintf(os.Stderr, "transport: put len %d\n", n)
				return
			}
			binary.LittleEndian.PutUint32(reply[:4], 8)
			binary.LittleEndian.PutUint64(reply[4:], seq)
			if _, err := conn.Write(reply[:]); err != nil {
				return
			}
			continue
		}
		if int(n) != 8+fixture.AddressSize {
			fmt.Fprintf(os.Stderr, "transport: get len %d\n", n)
			return
		}
		binary.LittleEndian.PutUint32(lenBuf[:], uint32(8+fixture.AddressSize+fixture.DataSize))
		binary.LittleEndian.PutUint64(seqBuf[:], seq)
		if _, err := conn.Write(lenBuf[:]); err != nil {
			return
		}
		if _, err := conn.Write(seqBuf[:]); err != nil {
			return
		}
		if _, err := conn.Write(bodies[seq%getSlots]); err != nil {
			return
		}
	}
}

// Exchange writes one put or get and checks the response.
// req and resp must each hold FrameCap bytes. index selects the put fixture.
// A get response is chunk (getSeed, seq%1024).
func Exchange(conn net.Conn, op string, seq, index uint64, req, resp []byte) error {
	if len(req) < FrameCap() || len(resp) < FrameCap() {
		return fmt.Errorf("transport: frame buffer")
	}
	var payload int
	if op == "put" {
		payload = 8 + fixture.AddressSize + fixture.DataSize
		binary.LittleEndian.PutUint64(req[4:12], seq)
		var addr [fixture.AddressSize]byte
		fixture.FillAddress(&addr, putSeed, index)
		copy(req[12:12+fixture.AddressSize], addr[:])
		fixture.FillData(req[12+fixture.AddressSize:12+fixture.AddressSize+fixture.DataSize], putSeed, index)
	} else if op == "get" {
		payload = 8 + fixture.AddressSize
		binary.LittleEndian.PutUint64(req[4:12], seq)
		var addr [fixture.AddressSize]byte
		fixture.FillAddress(&addr, getSeed, seq%getSlots)
		copy(req[12:12+fixture.AddressSize], addr[:])
	} else {
		return fmt.Errorf("transport: op %q", op)
	}
	binary.LittleEndian.PutUint32(req[:4], uint32(payload))
	if _, err := conn.Write(req[:4+payload]); err != nil {
		return err
	}
	if _, err := io.ReadFull(conn, resp[:4]); err != nil {
		return err
	}
	n := binary.LittleEndian.Uint32(resp[:4])
	if int(n) > len(resp)-4 {
		return fmt.Errorf("transport: response %d", n)
	}
	if _, err := io.ReadFull(conn, resp[4:4+n]); err != nil {
		return err
	}
	got := binary.LittleEndian.Uint64(resp[4:12])
	if got != seq {
		return fmt.Errorf("transport: response seq %d want %d", got, seq)
	}
	if op == "get" {
		if int(n) != 8+fixture.AddressSize+fixture.DataSize {
			return fmt.Errorf("transport: get response %d", n)
		}
		addr := resp[12 : 12+fixture.AddressSize]
		data := resp[12+fixture.AddressSize : 12+fixture.AddressSize+fixture.DataSize]
		if err := fixture.VerifyRaw(addr, data, getSeed, seq%getSlots); err != nil {
			return err
		}
	}
	return nil
}

type chunkSrv struct {
	pb.UnimplementedChunkServiceServer
}

func (chunkSrv) Put(_ context.Context, req *pb.PutRequest) (*pb.PutResponse, error) {
	if len(req.GetAddress()) != fixture.AddressSize || len(req.GetData()) != fixture.DataSize {
		return nil, fmt.Errorf("transport: grpc put size")
	}
	return &pb.PutResponse{}, nil
}

func serveGRPC(ln net.Listener) {
	gs := grpc.NewServer()
	pb.RegisterChunkServiceServer(gs, chunkSrv{})
	_ = gs.Serve(ln)
}

// JSONRPCMethod is served by a child started with Mode "jsonrpc".
const JSONRPCMethod = "Echo.Echo"

// Echo is the JSON-RPC service used to prove a transport accepts net/rpc.
type Echo struct{}

// EchoArgs is the JSON-RPC argument. []byte is encoded as base64.
type EchoArgs struct {
	Data []byte
}

// EchoReply is the JSON-RPC result.
type EchoReply struct {
	N int
}

// ServeMode accepts connections and serves mode until the listener closes.
// mode is "grpc", "jsonrpc", or "frame". Frame uses op "put".
func ServeMode(ln net.Listener, mode string, channels int) {
	switch mode {
	case "grpc":
		serveGRPC(ln)
	case "jsonrpc":
		serveJSONRPC(ln, channels)
	default:
		serveFrames(ln, Config{Op: "put", Channels: channels})
	}
}

func (Echo) Echo(in EchoArgs, out *EchoReply) error {
	out.N = len(in.Data)
	return nil
}

func serveJSONRPC(ln net.Listener, channels int) {
	for range channels {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go func(c net.Conn) {
			srv := rpc.NewServer()
			if err := srv.Register(Echo{}); err != nil {
				fmt.Fprintf(os.Stderr, "transport: jsonrpc: %v\n", err)
				_ = c.Close()
				return
			}
			srv.ServeCodec(jsonrpc.NewServerCodec(c))
		}(conn)
	}
}
