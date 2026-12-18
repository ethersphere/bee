// Copyright 2025 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/accesscontrol"
	"github.com/ethersphere/bee/v2/pkg/api"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/node"
)

func TestValidatePublicAddress(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name   string
		addr   string
		expErr bool
	}{
		{
			name:   "empty host",
			addr:   ":1635",
			expErr: true,
		},
		{
			name:   "localhost",
			addr:   "localhost:1635",
			expErr: true,
		},
		{
			name:   "loopback",
			addr:   "127.0.0.1:1635",
			expErr: true,
		},
		{
			name:   "loopback ipv6",
			addr:   "[::1]:1635",
			expErr: true,
		},
		{
			name:   "missing port",
			addr:   "1.2.3.4",
			expErr: true,
		},
		{
			name:   "empty port",
			addr:   "1.2.3.4:",
			expErr: true,
		},
		{
			name:   "invalid port number",
			addr:   "1.2.3.4:abc",
			expErr: true,
		},
		{
			name:   "valid",
			addr:   "1.2.3.4:1635",
			expErr: false,
		},
		{
			name:   "valid ipv6",
			addr:   "[2001:db8::1]:1635",
			expErr: false,
		},
		{
			name:   "empty",
			addr:   "",
			expErr: false,
		},
		{
			name:   "valid hostname",
			addr:   "example.com:8080",
			expErr: false,
		},
		{
			name:   "valid hostname with hyphen",
			addr:   "test-example.com:8080",
			expErr: false,
		},
		{
			name:   "private IP",
			addr:   "192.168.1.1:8080",
			expErr: true,
		},
		{
			name:   "invalid hostname format",
			addr:   "invalid..hostname:8080",
			expErr: true,
		},
		{
			name:   "hostname starts with hyphen",
			addr:   "-test.com:8080",
			expErr: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			err := node.ValidatePublicAddress(tc.addr)
			if tc.expErr && err == nil {
				t.Fatal("expected error, but got none")
			}
			if !tc.expErr && err != nil {
				t.Fatalf("expected no error, but got: %v", err)
			}
		})
	}
}

// Network IDs as the node sees them (mainnetNetworkID in node.go).
const (
	mainnet = uint64(1)
	testnet = uint64(10)
)

func TestUseEmbeddedSnapshot(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name             string
		skip             bool
		batchStoreExists bool
		resync           bool
		networkID        uint64
		mode             api.BeeNodeMode
		want             bool
	}{
		{name: "first boot on mainnet", networkID: mainnet, mode: api.FullMode, want: true},
		{name: "existing store, no resync", batchStoreExists: true, networkID: mainnet, mode: api.FullMode, want: false},
		{name: "resync on a fresh store", resync: true, networkID: mainnet, mode: api.FullMode, want: true},
		// New behavior: resync rebuilds from the snapshot even with a store present.
		{name: "resync on an existing store uses the snapshot", batchStoreExists: true, resync: true, networkID: mainnet, mode: api.FullMode, want: true},
		{name: "resync with skip syncs from the chain", batchStoreExists: true, resync: true, skip: true, networkID: mainnet, mode: api.FullMode, want: false},
		{name: "skip on first boot", skip: true, networkID: mainnet, mode: api.FullMode, want: false},
		{name: "light node uses the snapshot", networkID: mainnet, mode: api.LightMode, want: true},
		{name: "ultra-light never uses the snapshot", resync: true, networkID: mainnet, mode: api.UltraLightMode, want: false},
		{name: "non-mainnet never uses the snapshot", resync: true, networkID: testnet, mode: api.FullMode, want: false},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := node.UseEmbeddedSnapshot(tc.skip, tc.batchStoreExists, tc.resync, tc.networkID, tc.mode)
			if got != tc.want {
				t.Fatalf("UseEmbeddedSnapshot = %v, want %v", got, tc.want)
			}
		})
	}
}

// trackingCloser records whether Close was called.
type trackingCloser struct{ closed bool }

func (c *trackingCloser) Close() error {
	c.closed = true
	return nil
}

// TestShutdownRegistersPushSyncAndRetrieval is a regression test for LEAK-02
// and LEAK-03: the push-sync and retrieval closers were never added to the
// Shutdown closer fan-out, so their background prune workers leaked on every
// node stop. Both must be registered so Shutdown joins them.
func TestShutdownRegistersPushSyncAndRetrieval(t *testing.T) {
	t.Parallel()

	pushSync := &trackingCloser{}
	retrieval := &trackingCloser{}

	b := node.NewTestBeeWithClosers(pushSync, retrieval)
	closers := b.ShutdownClosersByName()

	for name, want := range map[string]*trackingCloser{
		"push sync": pushSync,
		"retrieval": retrieval,
	} {
		got, ok := closers[name]
		if !ok {
			t.Fatalf("closer %q not registered in Shutdown fan-out", name)
		}
		if got != want {
			t.Fatalf("closer %q registered with the wrong instance", name)
		}
	}
}

func TestIsChainEnabled(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		mode node.NodeMode
		want bool
	}{
		{mode: node.FullMode, want: true},
		{mode: node.LightMode, want: true},
		{mode: node.UltraLightMode, want: false},
		{mode: "", want: false},
		{mode: "unknown", want: false},
	} {
		if got := node.IsChainEnabled(&node.Options{NodeMode: tc.mode}, log.Noop); got != tc.want {
			t.Errorf("node mode %q: got %t, want %t", tc.mode, got, tc.want)
		}
	}
}

// orderedCloser records its name in order when closed and returns err.
type orderedCloser struct {
	name  string
	order *[]string
	err   error
}

func (c *orderedCloser) Close() error {
	*c.order = append(*c.order, c.name)
	return c.err
}

// orderedServer is an API server that records its calls in order.
type orderedServer struct {
	order       *[]string
	shutdownErr error
}

func (s *orderedServer) Shutdown(context.Context) error {
	*s.order = append(*s.order, "server shutdown")
	return s.shutdownErr
}

func (s *orderedServer) Close() error {
	*s.order = append(*s.order, "server close")
	return nil
}

// Shutdown must close the API service, not only its http.Server: hijacked
// websocket connections outlive the server, and only the service tells their
// handlers to send a close frame and return. The server then shuts down
// gracefully, without being closed first.
func TestShutdownClosesAPIService(t *testing.T) {
	t.Parallel()

	var order []string
	server := &orderedServer{order: &order}
	service := &orderedCloser{name: "service", order: &order, err: errors.New("open websockets")}

	err := node.NewTestBeeWithAPI(server, service).Shutdown()

	if want := []string{"service", "server shutdown"}; !slices.Equal(order, want) {
		t.Fatalf("called %v, want %v", order, want)
	}
	if err == nil || !strings.Contains(err.Error(), "api service: open websockets") {
		t.Fatalf("expected the api service close error in the shutdown error, got %v", err)
	}
}

// When requests are still running at the end of the graceful shutdown
// timeout, Shutdown closes their connections and reports the timeout.
func TestShutdownClosesAPIServerAfterTimeout(t *testing.T) {
	t.Parallel()

	var order []string
	server := &orderedServer{order: &order, shutdownErr: context.DeadlineExceeded}
	service := &orderedCloser{name: "service", order: &order}

	err := node.NewTestBeeWithAPI(server, service).Shutdown()

	if want := []string{"service", "server shutdown", "server close"}; !slices.Equal(order, want) {
		t.Fatalf("called %v, want %v", order, want)
	}
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "api server") {
		t.Fatalf("expected the api server timeout in the shutdown error, got %v", err)
	}
}

// signalCloser closes closed when it is closed.
type signalCloser struct {
	closed chan struct{}
}

func (c *signalCloser) Close() error {
	close(c.closed)
	return nil
}

// A response that is still being written when the node shuts down, such as a
// download, must be sent in full and not cut off.
func TestShutdownLetsAPIRequestsFinish(t *testing.T) {
	t.Parallel()

	const half = "first half,"
	const rest = "second half"

	shuttingDown := &signalCloser{closed: make(chan struct{})}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(half+rest)))
		_, _ = w.Write([]byte(half))
		w.(http.Flusher).Flush()
		<-shuttingDown.closed
		_, _ = w.Write([]byte(rest))
	})

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: time.Second}
	go func() { _ = server.Serve(listener) }()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+listener.Addr().String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	// The first half is read before the shutdown starts, so the request is
	// in progress when it does.
	buf := make([]byte, len(half))
	if _, err := io.ReadFull(resp.Body, buf); err != nil {
		t.Fatal(err)
	}

	shutdownErr := make(chan error, 1)
	go func() { shutdownErr <- node.NewTestBeeWithAPI(server, shuttingDown).Shutdown() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("response cut off by shutdown: %v", err)
	}
	if string(body) != rest {
		t.Fatalf("got body rest %q, want %q", body, rest)
	}
	if err := <-shutdownErr; err != nil {
		t.Fatalf("shutdown: %v", err)
	}
}

// A node whose startup fails before the API service is configured must still
// shut down cleanly: the service's quit channel only exists once Configure has
// run, so it must not be closed before then.
func TestNewBeeStartupFailureBeforeAPIConfigure(t *testing.T) {
	t.Parallel()

	key, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}
	libp2pKey, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}
	pssKey, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}

	_, err = node.NewBee(
		context.Background(),
		"127.0.0.1:0",
		&key.PublicKey,
		crypto.NewDefaultSigner(key),
		1,
		log.Noop,
		libp2pKey,
		pssKey,
		accesscontrol.NewDefaultSession(key),
		&node.Options{
			DataDir:                 t.TempDir(),
			StatestoreCacheCapacity: 1000,
			APIAddr:                 "127.0.0.1:0",
			PaymentThreshold:        "1", // rejected after the API service is created
		},
	)
	if err == nil || !strings.Contains(err.Error(), "payment threshold below minimum") {
		t.Fatalf("expected the payment threshold error, got %v", err)
	}
}

func TestSnapshotSkipReason(t *testing.T) {
	t.Parallel()

	const (
		reasonUltraLight = "ultra-light node does not sync postage data"
		reasonStore      = "batch store already exists; use --resync to rebuild it from the snapshot"
	)

	testCases := []struct {
		name             string
		batchStoreExists bool
		resync           bool
		mode             api.BeeNodeMode
		want             string // "" when the snapshot applies
	}{
		{name: "fresh store", mode: api.FullMode},
		{name: "resync on an existing store", batchStoreExists: true, resync: true, mode: api.FullMode},
		{name: "existing store without resync", batchStoreExists: true, mode: api.FullMode, want: reasonStore},
		{name: "light node applies", mode: api.LightMode},
		{name: "ultra-light", mode: api.UltraLightMode, want: reasonUltraLight},
		{name: "ultra-light takes precedence over an existing store", batchStoreExists: true, mode: api.UltraLightMode, want: reasonUltraLight},
		{name: "ultra-light with resync", batchStoreExists: true, resync: true, mode: api.UltraLightMode, want: reasonUltraLight},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := node.SnapshotSkipReason(tc.batchStoreExists, tc.resync, tc.mode); got != tc.want {
				t.Fatalf("SnapshotSkipReason = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestChooseSnapshotSource(t *testing.T) {
	t.Parallel()

	const file = "/data/snapshot.ndjson.gz"

	testCases := []struct {
		name             string
		file             string
		skip             bool
		batchStoreExists bool
		resync           bool
		networkID        uint64
		mode             api.BeeNodeMode
		wantSource       string // "" for none
		wantSkipReason   string
	}{
		{name: "file on a fresh store", file: file, networkID: mainnet, mode: api.FullMode, wantSource: "file"},
		{name: "file works on any network", file: file, networkID: testnet, mode: api.LightMode, wantSource: "file"},
		{name: "file with resync on an existing store", file: file, batchStoreExists: true, resync: true, networkID: testnet, mode: api.FullMode, wantSource: "file"},
		{name: "file on an existing store is not used", file: file, batchStoreExists: true, networkID: mainnet, mode: api.FullMode, wantSkipReason: "batch store already exists; use --resync to rebuild it from the snapshot"},
		{name: "file on an ultra-light node is not used", file: file, networkID: mainnet, mode: api.UltraLightMode, wantSkipReason: "ultra-light node does not sync postage data"},
		{name: "embedded on a fresh mainnet store", networkID: mainnet, mode: api.FullMode, wantSource: "embedded"},
		{name: "embedded is skipped when asked", skip: true, networkID: mainnet, mode: api.FullMode},
		{name: "no embedded snapshot off mainnet", networkID: testnet, mode: api.FullMode},
		{name: "no embedded snapshot on an existing store", batchStoreExists: true, networkID: mainnet, mode: api.FullMode},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			src, skipReason := node.ChooseSnapshotSource(tc.file, tc.skip, tc.batchStoreExists, tc.resync, tc.networkID, tc.mode)

			gotSource := ""
			if src != nil {
				gotSource = src.Name()
			}
			if gotSource != tc.wantSource {
				t.Fatalf("source = %q, want %q", gotSource, tc.wantSource)
			}
			if skipReason != tc.wantSkipReason {
				t.Fatalf("skip reason = %q, want %q", skipReason, tc.wantSkipReason)
			}
		})
	}
}
