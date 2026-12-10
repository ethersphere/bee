// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package transport_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"io"
	"math/rand/v2"
	"net"
	"net/rpc"
	"net/rpc/jsonrpc"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/ethersphere/bee-diet/rpc-bench/internal/fixture"
	"github.com/ethersphere/bee-diet/rpc-bench/pb"
	"github.com/ethersphere/bee-diet/rpc-bench/transport"
)

func TestTransportConnSemantics(t *testing.T) {
	for _, kind := range transport.Kinds() {
		t.Run(string(kind), func(t *testing.T) {
			t.Run("partial", func(t *testing.T) { testPartial(t, kind) })
			t.Run("close", func(t *testing.T) { testCloseEOF(t, kind) })
			t.Run("bulk", func(t *testing.T) { testBulk(t, kind) })
			if kind == transport.KindShmSpin || kind == transport.KindShmDoorbell {
				t.Run("oversize", func(t *testing.T) { testOversize(t, kind) })
			}
		})
	}
}

func testPartial(t *testing.T, kind transport.Kind) {
	t.Helper()
	client, server, cleanup, err := transport.Open(kind)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	payload := bytes.Repeat([]byte("abc"), 50)
	errc := make(chan error, 1)
	go func() {
		_, err := client.Write(payload)
		errc <- err
	}()
	got := make([]byte, 0, len(payload))
	one := make([]byte, 1)
	deadline := time.After(5 * time.Second)
	for len(got) < len(payload) {
		select {
		case <-deadline:
			t.Fatal("partial read timed out")
		default:
		}
		_ = server.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, err := server.Read(one)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, one[:n]...)
	}
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("partial mismatch")
	}
}

func testCloseEOF(t *testing.T, kind transport.Kind) {
	t.Helper()
	client, server, cleanup, err := transport.Open(kind)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	errc := make(chan error, 1)
	go func() {
		_, werr := client.Write([]byte("hello"))
		if werr == nil {
			werr = client.Close()
		}
		errc <- werr
	}()
	got, err := readAllTimeout(server, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	if string(got) != "hello" {
		t.Fatalf("got %q", got)
	}
}

func testBulk(t *testing.T, kind transport.Kind) {
	t.Helper()
	client, server, cleanup, err := transport.Open(kind)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	const n = 10 << 20
	type result struct {
		sum [32]byte
		err error
	}
	write := func(conn net.Conn, seed byte) result {
		buf := make([]byte, 32<<10)
		h := sha256.New()
		left := n
		for left > 0 {
			chunk := buf
			if left < len(chunk) {
				chunk = chunk[:left]
			}
			for i := range chunk {
				chunk[i] = seed + byte(i)
			}
			if _, err := h.Write(chunk); err != nil {
				return result{err: err}
			}
			if _, err := conn.Write(chunk); err != nil {
				return result{err: err}
			}
			left -= len(chunk)
			seed++
		}
		var sum [32]byte
		copy(sum[:], h.Sum(nil))
		return result{sum: sum}
	}
	read := func(conn net.Conn) result {
		h := sha256.New()
		if _, err := io.CopyN(h, conn, n); err != nil {
			return result{err: err}
		}
		var sum [32]byte
		copy(sum[:], h.Sum(nil))
		return result{sum: sum}
	}

	c2sW := make(chan result, 1)
	s2cW := make(chan result, 1)
	c2sR := make(chan result, 1)
	s2cR := make(chan result, 1)
	go func() { c2sW <- write(client, 1) }()
	go func() { s2cW <- write(server, 9) }()
	go func() { c2sR <- read(server) }()
	go func() { s2cR <- read(client) }()

	timeout := time.After(30 * time.Second)
	var wr, ww, rr, rw result
	for range 4 {
		select {
		case wr = <-c2sW:
		case ww = <-s2cW:
		case rr = <-c2sR:
		case rw = <-s2cR:
		case <-timeout:
			_ = client.Close()
			_ = server.Close()
			t.Fatal("bulk copy timed out")
		}
	}
	for _, r := range []result{wr, ww, rr, rw} {
		if r.err != nil {
			t.Fatal(r.err)
		}
	}
	if wr.sum != rr.sum {
		t.Fatal("client to server hash mismatch")
	}
	if ww.sum != rw.sum {
		t.Fatal("server to client hash mismatch")
	}
}

func testOversize(t *testing.T, kind transport.Kind) {
	t.Helper()
	client, server, cleanup, err := transport.Open(kind)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	n := transport.DefaultRingSize + 4096
	payload := bytes.Repeat([]byte{0x5a}, n)
	got := make([]byte, n)
	errc := make(chan error, 2)
	go func() {
		_, err := io.ReadFull(server, got)
		errc <- err
	}()
	go func() {
		_, err := client.Write(payload)
		errc <- err
	}()
	timeout := time.After(15 * time.Second)
	for range 2 {
		select {
		case err := <-errc:
			if err != nil {
				t.Fatal(err)
			}
		case <-timeout:
			_ = client.Close()
			_ = server.Close()
			t.Fatal("oversize write timed out")
		}
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("oversize payload mismatch")
	}
}

func TestShmDoorbellNoLostWakeup(t *testing.T) {
	client, server, cleanup, err := transport.Open(transport.KindShmDoorbell)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	// A million time.Sleep calls of 0–50µs do not finish in 60s on this kernel:
	// the timer slack rounds each sleep up. A busy wait is a real gap of that
	// length, which is what makes the empty-ring race possible.
	n := doorbellFrames
	errc := make(chan error, 2)
	go func() {
		var buf [8]byte
		for i := range n {
			buf[0] = byte(i)
			buf[1] = byte(i >> 8)
			buf[2] = byte(i >> 16)
			buf[3] = byte(i >> 24)
			if _, err := client.Write(buf[:8]); err != nil {
				errc <- err
				return
			}
			pauseUpTo(50 * time.Microsecond)
		}
		errc <- nil
	}()
	go func() {
		var buf [8]byte
		for i := range n {
			if _, err := io.ReadFull(server, buf[:]); err != nil {
				errc <- err
				return
			}
			got := uint32(buf[0]) | uint32(buf[1])<<8 | uint32(buf[2])<<16 | uint32(buf[3])<<24
			if got != uint32(i) {
				errc <- errSeq(i, int(got))
				return
			}
		}
		errc <- nil
	}()

	timeout := time.After(60 * time.Second)
	for range 2 {
		select {
		case err := <-errc:
			if err != nil {
				_ = client.Close()
				_ = server.Close()
				t.Fatal(err)
			}
		case <-timeout:
			_ = client.Close()
			_ = server.Close()
			t.Fatal("doorbell wakeup timed out")
		}
	}
}

type seqErr struct{ i, got int }

func (e seqErr) Error() string { return "seq mismatch" }
func errSeq(i, got int) error  { return seqErr{i, got} }

func TestProtocol(t *testing.T) {
	for _, kind := range transport.Kinds() {
		for _, op := range []string{"put", "get"} {
			t.Run(string(kind)+"/"+op, func(t *testing.T) {
				dial, cleanup := startOp(t, kind, op, 1, "frame")
				defer cleanup()
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				conn, err := dial(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				req := make([]byte, transport.FrameCap())
				resp := make([]byte, transport.FrameCap())
				for i := range uint64(8) {
					if err := transport.Exchange(conn, op, i, i, req, resp); err != nil {
						t.Fatal(err)
					}
				}
			})
		}
	}
}

func TestPlugGRPC(t *testing.T) {
	for _, kind := range transport.Kinds() {
		t.Run(string(kind), func(t *testing.T) {
			dial, cleanup := startOp(t, kind, "put", 1, "grpc")
			defer cleanup()
			cc, err := grpc.NewClient("passthrough:///bench",
				grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
					return dial(ctx)
				}),
				grpc.WithTransportCredentials(insecure.NewCredentials()),
				// Dynamic flow control races inside grpc's BDP estimator.
				// A static window keeps this smoke test on our connection.
				grpc.WithStaticStreamWindowSize(64<<10),
			)
			if err != nil {
				t.Fatal(err)
			}
			defer cc.Close()
			var addr [fixture.AddressSize]byte
			data := make([]byte, fixture.DataSize)
			fixture.FillAddress(&addr, 1, 2)
			fixture.FillData(data, 1, 2)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, err = pb.NewChunkServiceClient(cc).Put(ctx, &pb.PutRequest{Address: addr[:], Data: data})
			if err != nil {
				t.Fatalf("grpc put: %v", err)
			}
		})
	}
}

func TestPlugJSONRPC(t *testing.T) {
	for _, kind := range transport.Kinds() {
		t.Run(string(kind), func(t *testing.T) {
			dial, cleanup := startOp(t, kind, "put", 1, "jsonrpc")
			defer cleanup()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			conn, err := dial(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			client := rpc.NewClientWithCodec(jsonrpc.NewClientCodec(conn))
			defer client.Close()
			data := bytes.Repeat([]byte{7}, fixture.DataSize)
			var out struct{ N int }
			if err := client.Call(transport.JSONRPCMethod, struct{ Data []byte }{Data: data}, &out); err != nil {
				t.Fatal(err)
			}
			if out.N != len(data) {
				t.Fatalf("echo %d", out.N)
			}
		})
	}
}

func TestSHMBackend(t *testing.T) {
	_, _, cleanup, err := transport.Open(transport.KindShmSpin)
	if err != nil {
		t.Fatal(err)
	}
	cleanup()
	t.Logf("shm backend: %s", transport.SHMBackend())
	if transport.SHMBackend() == "" {
		t.Fatal("empty shm backend")
	}
}

func startOp(t *testing.T, kind transport.Kind, op string, channels int, mode string) (func(context.Context) (net.Conn, error), func()) {
	t.Helper()
	if kind == transport.KindNetPipe || kind == transport.KindBufconn {
		if mode != "frame" {
			ln, dial, cleanup, err := transport.ListenLocal(kind, channels)
			if err != nil {
				t.Fatal(err)
			}
			go transport.ServeMode(ln, mode, channels)
			return dial, cleanup
		}
		dial, cleanup, err := transport.StartLocal(kind, op, channels)
		if err != nil {
			t.Fatal(err)
		}
		return dial, cleanup
	}
	_, dial, cleanup, err := transport.StartChild(transport.Config{
		Kind: kind, Op: op, Channels: channels, Mode: mode,
	})
	if err != nil {
		t.Fatal(err)
	}
	return dial, cleanup
}

func pauseUpTo(max time.Duration) {
	n := rand.IntN(int(max) + 1)
	if n == 0 {
		return
	}
	deadline := time.Now().Add(time.Duration(n))
	for time.Now().Before(deadline) {
	}
}

func readAllTimeout(r io.Reader, d time.Duration) ([]byte, error) {
	type res struct {
		b   []byte
		err error
	}
	ch := make(chan res, 1)
	go func() {
		b, err := io.ReadAll(r)
		ch <- res{b, err}
	}()
	select {
	case r := <-ch:
		return r.b, r.err
	case <-time.After(d):
		return nil, context.DeadlineExceeded
	}
}
