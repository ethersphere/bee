// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package chunkrpc_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/chunkrpc"
	"github.com/ethersphere/bee/v2/pkg/chunkrpc/chunkv1"
	"github.com/ethersphere/bee/v2/pkg/node"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

// fakeChunks is a node chunk service with canned answers. When entered is
// set, a call reports on it and then waits for its context to end.
type fakeChunks struct {
	chunk   swarm.Chunk
	getErr  error
	receipt *node.UploadReceipt
	putErr  error
	entered chan struct{}
	ended   chan struct{} // closed when a waiting call's context ends
}

func (f *fakeChunks) wait(ctx context.Context) error {
	if f.entered == nil {
		return nil
	}
	f.entered <- struct{}{}
	<-ctx.Done()
	close(f.ended)
	return ctx.Err()
}

func (f *fakeChunks) Get(ctx context.Context, _ swarm.Address) (swarm.Chunk, error) {
	if err := f.wait(ctx); err != nil {
		return nil, err
	}
	return f.chunk, f.getErr
}

func (f *fakeChunks) Put(ctx context.Context, _ swarm.Address, _, _ []byte) (*node.UploadReceipt, error) {
	if err := f.wait(ctx); err != nil {
		return nil, err
	}
	return f.receipt, f.putErr
}

// socketPath returns a socket path short enough for a unix socket, in a
// directory of its own.
func socketPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "crpc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "chunk.sock")
}

// serve starts the chunk RPC over chunks and returns a client of it.
func serve(t *testing.T, chunks node.Chunks) (chunkv1.ChunkServiceClient, string) {
	t.Helper()
	socket := socketPath(t)
	stop, err := chunkrpc.Serve(chunks, socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	conn, err := grpc.NewClient("unix://"+socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return chunkv1.NewChunkServiceClient(conn), socket
}

func TestGetReturnsTheChunk(t *testing.T) {
	t.Parallel()

	addr := swarm.RandAddress(t)
	data := []byte{8, 0, 0, 0, 0, 0, 0, 0, 'b', 'e', 'e'}
	client, _ := serve(t, &fakeChunks{chunk: swarm.NewChunk(addr, data)})

	resp, err := client.Get(t.Context(), &chunkv1.GetRequest{Address: addr.Bytes()})
	if err != nil {
		t.Fatal(err)
	}
	got := resp.GetChunk()
	if got == nil || !bytes.Equal(got.GetAddress(), addr.Bytes()) || !bytes.Equal(got.GetData(), data) {
		t.Fatalf("got %v, want the chunk %s with its data", resp.GetResult(), addr)
	}
}

// TestGetErrorIsAReply checks that a failed Get is a ChunkError in the reply,
// with the node's code, and not a gRPC status.
func TestGetErrorIsAReply(t *testing.T) {
	t.Parallel()

	addr := swarm.RandAddress(t)
	notFound := &node.ChunkError{Address: addr, Code: node.ChunkErrorNotFound, Err: errors.New("storage: not found")}
	client, _ := serve(t, &fakeChunks{getErr: notFound})

	resp, err := client.Get(t.Context(), &chunkv1.GetRequest{Address: addr.Bytes()})
	if err != nil {
		t.Fatalf("got the gRPC status %v, want a ChunkError reply", err)
	}
	got := resp.GetError()
	if got == nil || got.GetCode() != chunkv1.Code_CODE_NOT_FOUND || !bytes.Equal(got.GetAddress(), addr.Bytes()) {
		t.Fatalf("got %v, want a NOT_FOUND ChunkError for %s", resp.GetResult(), addr)
	}
}

// TestGetErrorWithoutCodeIsInternal checks that a node error that carries no
// code is INTERNAL, never CODE_UNSPECIFIED.
func TestGetErrorWithoutCodeIsInternal(t *testing.T) {
	t.Parallel()

	client, _ := serve(t, &fakeChunks{getErr: errors.New("disk on fire")})

	resp, err := client.Get(t.Context(), &chunkv1.GetRequest{Address: swarm.RandAddress(t).Bytes()})
	if err != nil {
		t.Fatal(err)
	}
	if got := resp.GetError().GetCode(); got != chunkv1.Code_CODE_INTERNAL {
		t.Fatalf("got code %v, want INTERNAL", got)
	}
}

func TestPutReturnsTheReceipt(t *testing.T) {
	t.Parallel()

	receipt := &node.UploadReceipt{
		Address:       swarm.RandAddress(t),
		Storer:        swarm.RandAddress(t),
		Signature:     bytes.Repeat([]byte{1}, 65),
		Nonce:         bytes.Repeat([]byte{2}, 32),
		StorageRadius: 9,
	}
	client, _ := serve(t, &fakeChunks{receipt: receipt})

	resp, err := client.Put(t.Context(), &chunkv1.PutRequest{Address: receipt.Address.Bytes(), Data: []byte{1}, Stamp: []byte{2}})
	if err != nil {
		t.Fatal(err)
	}
	got := resp.GetReceipt()
	if got == nil ||
		!bytes.Equal(got.GetAddress(), receipt.Address.Bytes()) ||
		!bytes.Equal(got.GetStorer(), receipt.Storer.Bytes()) ||
		!bytes.Equal(got.GetSignature(), receipt.Signature) ||
		!bytes.Equal(got.GetNonce(), receipt.Nonce) ||
		got.GetStorageRadius() != uint32(receipt.StorageRadius) {
		t.Fatalf("got %v, want every field of %+v", resp.GetResult(), receipt)
	}
}

// TestCancelReachesTheNode checks that a caller that gives up ends the
// node's call, and gets the cancel as a gRPC status, not as a ChunkError.
func TestCancelReachesTheNode(t *testing.T) {
	t.Parallel()

	fake := &fakeChunks{entered: make(chan struct{}), ended: make(chan struct{})}
	client, _ := serve(t, fake)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := client.Get(ctx, &chunkv1.GetRequest{Address: swarm.RandAddress(t).Bytes()})
		done <- err
	}()
	select {
	case <-fake.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the call did not reach the node")
	}
	cancel()
	// The client reports its own cancel whatever the server answers; the
	// server's answer is checked by TestEndedCallIsAStatus.
	if err := <-done; status.Code(err) != codes.Canceled {
		t.Fatalf("got %v, want the Canceled status", err)
	}
	select {
	case <-fake.ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the cancel did not reach the node's call")
	}
}

// TestStaleSocketIsReplaced checks that a socket left by a node that did not
// stop cleanly does not keep the chunk RPC from starting.
func TestStaleSocketIsReplaced(t *testing.T) {
	t.Parallel()

	socket := socketPath(t)
	stale, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	// Close the listener but keep the file, as a killed node leaves it.
	stale.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = stale.Close()

	stop, err := chunkrpc.Serve(&fakeChunks{}, socket)
	if err != nil {
		t.Fatalf("serve over a stale socket: %v", err)
	}
	stop()
}

// TestStopRemovesTheSocket checks that a clean stop leaves no socket behind.
func TestStopRemovesTheSocket(t *testing.T) {
	t.Parallel()

	socket := socketPath(t)
	stop, err := chunkrpc.Serve(&fakeChunks{}, socket)
	if err != nil {
		t.Fatal(err)
	}
	stop()
	if _, err := os.Lstat(socket); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("after the stop the socket is still there: %v", err)
	}
}

// TestRegularFileIsKept checks that a path taken by a regular file is
// refused and the file is left as it is.
func TestRegularFileIsKept(t *testing.T) {
	t.Parallel()

	path := socketPath(t)
	if err := os.WriteFile(path, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := chunkrpc.Serve(&fakeChunks{}, path); err == nil {
		t.Fatal("served on a path taken by a regular file")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "keep me" {
		t.Fatalf("the file was changed or removed: %q, %v", got, err)
	}
}
