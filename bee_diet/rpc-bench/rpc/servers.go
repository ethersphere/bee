// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package rpc

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/rpc"
	"net/rpc/jsonrpc"

	"connectrpc.com/connect"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/ethersphere/bee-diet/rpc-bench/internal/fixture"
	"github.com/ethersphere/bee-diet/rpc-bench/internal/store"
	"github.com/ethersphere/bee-diet/rpc-bench/pb"
	"github.com/ethersphere/bee-diet/rpc-bench/pb/pbconnect"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

const (
	// Tuned windows are the starting point from the layer 2 plan.
	// gRPC 1.82 already shares the write buffer by default; the option is set
	// so the configuration matches that plan.
	tunedStreamWindow = 1 << 20
	tunedConnWindow   = 1 << 22
	tunedIOBuffer     = 64 << 10

	// staticWindow is large enough for one chunk and disables the BDP
	// estimator, which races with itself under the race detector.
	staticWindow = 64 << 10

	jsonRPCService = "API"
	rawMaxFrame    = 8 << 10
)

// Serve runs the framework on ln. st is the storage seam: layer 2 passes a
// MemStore, layer 3 passes the on-disk storer. The returned function stops
// the server.
func Serve(fw string, st store.Store, ln net.Listener, static bool) (func(), error) {
	switch fw {
	case FWDefault, FWTuned, FWVT, FWUnsafe, FWRef, FWDefault32:
		gs, err := newGRPCServer(fw, st, static)
		if err != nil {
			return nil, err
		}
		go func() { _ = gs.Serve(ln) }()
		return gs.Stop, nil
	case FWConnect, FWConnectGRPC:
		srv := newConnectServer(st)
		go func() { _ = srv.Serve(ln) }()
		return func() { _ = srv.Close() }, nil
	case FWJSON:
		if err := serveJSON(ln, st); err != nil {
			return nil, err
		}
		return func() { _ = ln.Close() }, nil
	case FWRaw:
		go serveRaw(ln, st)
		return func() { _ = ln.Close() }, nil
	default:
		return nil, fmt.Errorf("rpc: unknown framework %q", fw)
	}
}

func newGRPCServer(fw string, st store.Store, static bool) (*grpc.Server, error) {
	opts := grpcServerOpts(fw, static)
	var release func(any)
	switch fw {
	case FWVT:
		opts = append(opts, grpc.ForceServerCodecV2(vtCodec{}))
	case FWUnsafe:
		opts = append(opts, grpc.ForceServerCodecV2(unsafeCodec{}))
	case FWRef:
		codec := newRefCodec()
		release = codec.Release
		opts = append(opts, grpc.ForceServerCodecV2(codec))
	}
	gs := grpc.NewServer(opts...)
	pb.RegisterChunkServiceServer(gs, &grpcSvc{st: st, release: release})
	return gs, nil
}

func grpcServerOpts(fw string, static bool) []grpc.ServerOption {
	var opts []grpc.ServerOption
	if fw == FWTuned {
		opts = append(opts,
			grpc.InitialWindowSize(tunedStreamWindow),
			grpc.InitialConnWindowSize(tunedConnWindow),
			grpc.SharedWriteBuffer(true),
		)
	}
	if static {
		opts = append(opts,
			grpc.StaticStreamWindowSize(staticWindow),
			grpc.StaticConnWindowSize(staticWindow),
		)
	}
	return opts
}

func grpcDialOpts(fw string, dial func(context.Context) (net.Conn, error), codec *refCodec, static bool) []grpc.DialOption {
	opts := []grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return dial(ctx)
		}),
	}
	if fw == FWTuned {
		opts = append(opts,
			grpc.WithInitialWindowSize(tunedStreamWindow),
			grpc.WithInitialConnWindowSize(tunedConnWindow),
			grpc.WithSharedWriteBuffer(true),
			grpc.WithWriteBufferSize(tunedIOBuffer),
			grpc.WithReadBufferSize(tunedIOBuffer),
		)
	}
	if static {
		opts = append(opts,
			grpc.WithStaticStreamWindowSize(staticWindow),
			grpc.WithStaticConnWindowSize(staticWindow),
		)
	}
	switch fw {
	case FWVT:
		opts = append(opts, grpc.WithDefaultCallOptions(grpc.ForceCodecV2(vtCodec{})))
	case FWUnsafe:
		opts = append(opts, grpc.WithDefaultCallOptions(grpc.ForceCodecV2(unsafeCodec{})))
	case FWRef:
		opts = append(opts, grpc.WithDefaultCallOptions(grpc.ForceCodecV2(codec)))
	}
	return opts
}

type grpcSvc struct {
	pb.UnimplementedChunkServiceServer
	st      store.Store
	release func(any)
}

func (s *grpcSvc) Put(ctx context.Context, req *pb.PutRequest) (*pb.PutResponse, error) {
	defer s.done(req)
	ch, err := chunkOf(req.GetAddress(), req.GetData())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if err := s.st.Put(ctx, ch); err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return &pb.PutResponse{}, nil
}

func (s *grpcSvc) Get(ctx context.Context, req *pb.GetRequest) (*pb.GetResponse, error) {
	defer s.done(req)
	if len(req.GetAddress()) != fixture.AddressSize {
		return nil, status.Error(codes.InvalidArgument, "rpc: address size")
	}
	ch, err := s.st.Get(ctx, swarm.NewAddress(req.GetAddress()))
	if err != nil {
		return nil, status.Error(codes.NotFound, err.Error())
	}
	return &pb.GetResponse{Address: ch.Address().Bytes(), Data: ch.Data()}, nil
}

func (s *grpcSvc) done(v any) {
	if s.release != nil {
		s.release(v)
	}
}

type connectSvc struct {
	st store.Store
}

func (s *connectSvc) Put(ctx context.Context, req *connect.Request[pb.PutRequest]) (*connect.Response[pb.PutResponse], error) {
	ch, err := chunkOf(req.Msg.GetAddress(), req.Msg.GetData())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	if err := s.st.Put(ctx, ch); err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	return connect.NewResponse(&pb.PutResponse{}), nil
}

func (s *connectSvc) Get(ctx context.Context, req *connect.Request[pb.GetRequest]) (*connect.Response[pb.GetResponse], error) {
	if len(req.Msg.GetAddress()) != fixture.AddressSize {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("rpc: address size"))
	}
	ch, err := s.st.Get(ctx, swarm.NewAddress(req.Msg.GetAddress()))
	if err != nil {
		return nil, connect.NewError(connect.CodeNotFound, err)
	}
	return connect.NewResponse(&pb.GetResponse{Address: ch.Address().Bytes(), Data: ch.Data()}), nil
}

func newConnectServer(st store.Store) *http.Server {
	_, h := pbconnect.NewChunkServiceHandler(&connectSvc{st: st},
		connect.WithCompression("gzip", nil, nil),
	)
	return &http.Server{
		Handler:   h,
		Protocols: unencryptedHTTP2(),
	}
}

func unencryptedHTTP2() *http.Protocols {
	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true)
	return p
}

// API is the JSON-RPC service. net/rpc requires an exported type.
// []byte fields travel as base64.
type API struct {
	st store.Store
}

func (a *API) Put(args *PutArgs, _ *PutReply) error {
	ch, err := chunkOf(args.Address, args.Data)
	if err != nil {
		return err
	}
	return a.st.Put(context.Background(), ch)
}

func (a *API) Get(args *GetArgs, reply *GetReply) error {
	if len(args.Address) != fixture.AddressSize {
		return errors.New("rpc: address size")
	}
	ch, err := a.st.Get(context.Background(), swarm.NewAddress(args.Address))
	if err != nil {
		return err
	}
	reply.Address = ch.Address().Bytes()
	reply.Data = ch.Data()
	return nil
}

// PutArgs is the JSON-RPC Put request.
type PutArgs struct {
	Address []byte
	Data    []byte
}

// PutReply is the JSON-RPC Put response.
type PutReply struct{}

// GetArgs is the JSON-RPC Get request.
type GetArgs struct {
	Address []byte
}

// GetReply is the JSON-RPC Get response.
type GetReply struct {
	Address []byte
	Data    []byte
}

func serveJSON(ln net.Listener, st store.Store) error {
	srv := rpc.NewServer()
	if err := srv.Register(&API{st: st}); err != nil {
		return fmt.Errorf("rpc: jsonrpc register: %w", err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go srv.ServeCodec(jsonrpc.NewServerCodec(c))
		}
	}()
	return nil
}

func serveRaw(ln net.Listener, st store.Store) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go serveRawConn(c, st)
	}
}

func serveRawConn(c net.Conn, st store.Store) {
	defer c.Close()
	buf := make([]byte, rawMaxFrame)
	for {
		frame, err := readFrame(c, buf)
		if err != nil {
			return
		}
		if len(frame) == fixture.AddressSize {
			if err := writeRawGet(c, st, frame); err != nil {
				return
			}
			continue
		}
		if err := writeRawPut(c, st, frame); err != nil {
			return
		}
	}
}

func writeRawPut(c net.Conn, st store.Store, frame []byte) error {
	if len(frame) != fixture.AddressSize+4+fixture.DataSize {
		return writeFrame(c, []byte("rpc: bad put frame"))
	}
	n := binary.LittleEndian.Uint32(frame[fixture.AddressSize : fixture.AddressSize+4])
	if int(n) != fixture.DataSize {
		return writeFrame(c, []byte("rpc: bad put length"))
	}
	// Copy out of the read buffer before the next frame reuses it.
	addr := append([]byte(nil), frame[:fixture.AddressSize]...)
	data := append([]byte(nil), frame[fixture.AddressSize+4:]...)
	ch, err := chunkOf(addr, data)
	if err != nil {
		return writeFrame(c, []byte(err.Error()))
	}
	if err := st.Put(context.Background(), ch); err != nil {
		return writeFrame(c, []byte(err.Error()))
	}
	return writeFrame(c, []byte{0})
}

func writeRawGet(c net.Conn, st store.Store, addr []byte) error {
	ch, err := st.Get(context.Background(), swarm.NewAddress(addr))
	if err != nil {
		return writeFrame(c, []byte(err.Error()))
	}
	var lenbuf [4]byte
	binary.LittleEndian.PutUint32(lenbuf[:], uint32(len(ch.Data())))
	return writeFrame(c, []byte{0}, ch.Address().Bytes(), lenbuf[:], ch.Data())
}

func chunkOf(addr, data []byte) (swarm.Chunk, error) {
	if len(addr) != fixture.AddressSize || len(data) != fixture.DataSize {
		return nil, fmt.Errorf("rpc: chunk size addr=%d data=%d", len(addr), len(data))
	}
	return swarm.NewChunk(swarm.NewAddress(addr), data), nil
}

func writeFrame(w io.Writer, parts ...[]byte) error {
	n := 0
	for _, p := range parts {
		n += len(p)
	}
	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], uint32(n))
	if err := writeFull(w, hdr[:]); err != nil {
		return err
	}
	for _, p := range parts {
		if err := writeFull(w, p); err != nil {
			return err
		}
	}
	return nil
}

func writeFull(w io.Writer, p []byte) error {
	for len(p) > 0 {
		n, err := w.Write(p)
		p = p[n:]
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}

func readFrame(r io.Reader, buf []byte) ([]byte, error) {
	var nbuf [4]byte
	if _, err := io.ReadFull(r, nbuf[:]); err != nil {
		return nil, err
	}
	n := int(binary.LittleEndian.Uint32(nbuf[:]))
	if n > cap(buf) {
		return nil, fmt.Errorf("rpc: frame %d exceeds %d", n, cap(buf))
	}
	buf = buf[:n]
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}
