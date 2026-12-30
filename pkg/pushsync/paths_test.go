// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pushsync_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethersphere/bee/v2/pkg/accounting"
	accountingmock "github.com/ethersphere/bee/v2/pkg/accounting/mock"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/p2p"
	"github.com/ethersphere/bee/v2/pkg/p2p/protobuf"
	"github.com/ethersphere/bee/v2/pkg/p2p/streamtest"
	pricermock "github.com/ethersphere/bee/v2/pkg/pricer/mock"
	"github.com/ethersphere/bee/v2/pkg/pushsync"
	"github.com/ethersphere/bee/v2/pkg/pushsync/pb"
	"github.com/ethersphere/bee/v2/pkg/soc"
	stabilmock "github.com/ethersphere/bee/v2/pkg/stabilization/mock"
	testingc "github.com/ethersphere/bee/v2/pkg/storage/testing"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/topology"
	"github.com/ethersphere/bee/v2/pkg/topology/mock"
)

// The tests in this file push one chunk, as an origin or as a forwarder,
// through a node whose dependencies are set by a pathConfig. The chunk has the
// address 7000..., so the node 0000... has proximity 1 to it.

var errPath = errors.New("test error")

type pathConfig struct {
	light       bool
	warmup      bool
	unreachable bool
	radius      func() (uint8, error) // nil is radius 0
	accounting  accounting.Interface
	recorder    *streamtest.Recorder
	topology    mock.Option
}

func fixedRadius(r uint8) func() (uint8, error) {
	return func() (uint8, error) { return r, nil }
}

// radiusError returns a radius function that gives an error from the given
// call on.
func radiusError(r uint8, from int32) func() (uint8, error) {
	var calls atomic.Int32
	return func() (uint8, error) {
		if calls.Add(1) >= from {
			return 0, errPath
		}
		return r, nil
	}
}

type unreachableTopology struct{ topology.Driver }

func (unreachableTopology) IsReachable() bool { return false }

func newPathNode(t *testing.T, c pathConfig) (*pushsync.PushSync, *testStorer) {
	t.Helper()

	storer := &testStorer{
		chunksPut:      make(map[string]swarm.Chunk),
		chunksReported: make(map[string]int),
	}
	if c.radius == nil {
		c.radius = fixedRadius(0)
	}
	if c.accounting == nil {
		c.accounting = accountingmock.NewAccounting()
	}
	if c.recorder == nil {
		c.recorder = streamtest.New()
	}
	var driver topology.Driver = mock.NewTopologyDriver(c.topology)
	if c.unreachable {
		driver = unreachableTopology{driver}
	}

	ps := pushsync.New(
		swarm.MustParseHexAddress("0000000000000000000000000000000000000000000000000000000000000000"),
		1, blockHash.Bytes(),
		streamtest.NewRecorderDisconnecter(c.recorder),
		storer,
		c.radius,
		driver,
		!c.light,
		func(swarm.Chunk) {},
		func(*soc.SOC) {},
		func(ch swarm.Chunk) (swarm.Chunk, error) { return ch, nil },
		log.Noop,
		c.accounting,
		pricermock.NewMockService(fixedPrice, fixedPrice),
		pathSigner(t),
		nil,
		stabilmock.NewSubscriber(!c.warmup),
	)
	t.Cleanup(func() { ps.Close() })

	return ps, storer
}

func pathSigner(t *testing.T) crypto.Signer {
	t.Helper()

	key, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}
	return crypto.NewDefaultSigner(key)
}

// receiptProtocol answers every delivery with a signed receipt. A receipt with
// the storage radius swarm.MaxPO is shallow, one with 0 is valid at radius 0.
func receiptProtocol(t *testing.T, storageRadius uint8) p2p.ProtocolSpec {
	t.Helper()

	return signedReceiptProtocol(pathSigner(t), storageRadius)
}

func signedReceiptProtocol(signer crypto.Signer, storageRadius uint8) p2p.ProtocolSpec {
	return p2p.ProtocolSpec{
		Name:    pushsync.ProtocolName,
		Version: pushsync.ProtocolVersion,
		StreamSpecs: []p2p.StreamSpec{{
			Name: pushsync.StreamName,
			Handler: func(_ context.Context, _ p2p.Peer, stream p2p.Stream) error {
				w, r := protobuf.NewWriterAndReader(stream)
				var delivery pb.Delivery
				if err := r.ReadMsg(&delivery); err != nil {
					return err
				}
				signature, err := signer.Sign(delivery.Address)
				if err != nil {
					return err
				}
				return w.WriteMsg(&pb.Receipt{
					Address:       delivery.Address,
					Signature:     signature,
					Nonce:         blockHash.Bytes(),
					StorageRadius: uint32(storageRadius),
				})
			},
		}},
	}
}

// refusingRecorder counts the streams that a node opens and refuses them, with
// the exception of the streams to the peers in protocols.
func refusingRecorder(protocols map[string]p2p.ProtocolSpec) (*streamtest.Recorder, *atomic.Int32) {
	var streams atomic.Int32
	return streamtest.New(
		streamtest.WithPeerProtocols(protocols),
		streamtest.WithStreamError(func(peer swarm.Address, _, _, _ string) error {
			streams.Add(1)
			if _, ok := protocols[peer.String()]; ok {
				return nil
			}
			return errPath
		}),
	), &streams
}

// pathPeers returns n peers that are closer to the chunk than the node, the
// closest first.
func pathPeers(chunk swarm.Address, n int) []swarm.Address {
	peers := make([]swarm.Address, n)
	for i := range peers {
		peer := chunk.Clone().Bytes()
		peer[1] ^= byte(i + 1)
		peers[i] = swarm.NewAddress(peer)
	}
	return peers
}

// pathStream is the stream of one delivery to a handler. It records what the
// handler writes and how it ends the stream.
type pathStream struct {
	p2p.Stream
	in, out  bytes.Buffer
	writeErr error
	reset    int
	closed   int
}

func (s *pathStream) Read(p []byte) (int, error) { return s.in.Read(p) }
func (s *pathStream) Reset() error               { s.reset++; return nil }
func (s *pathStream) FullClose() error           { s.closed++; return nil }
func (s *pathStream) Write(p []byte) (int, error) {
	if s.writeErr != nil {
		return 0, s.writeErr
	}
	return s.out.Write(p)
}

func (s *pathStream) receipts(t *testing.T) []*pb.Receipt {
	t.Helper()

	messages, err := protobuf.ReadMessages(bytes.NewReader(s.out.Bytes()), func() protobuf.Message { return new(pb.Receipt) })
	if err != nil {
		t.Fatal(err)
	}
	receipts := make([]*pb.Receipt, len(messages))
	for i, m := range messages {
		receipts[i] = m.(*pb.Receipt)
	}
	return receipts
}

// deliverTo calls the handler of the node with a delivery of the chunk from a
// light node.
func deliverTo(t *testing.T, ps *pushsync.PushSync, ch swarm.Chunk, writeErr error) (*pathStream, error) {
	t.Helper()

	return deliverToContext(context.Background(), t, ps, ch, writeErr)
}

func deliverToContext(ctx context.Context, t *testing.T, ps *pushsync.PushSync, ch swarm.Chunk, writeErr error) (*pathStream, error) {
	t.Helper()

	stamp, err := ch.Stamp().MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	stream := &pathStream{writeErr: writeErr}
	if err := protobuf.NewWriter(&stream.in).WriteMsg(&pb.Delivery{Address: ch.Address().Bytes(), Data: ch.Data(), Stamp: stamp}); err != nil {
		t.Fatal(err)
	}
	peer := p2p.Peer{Address: swarm.MustParseHexAddress("8000000000000000000000000000000000000000000000000000000000000000")}
	err = ps.Protocol().StreamSpecs[0].Handler(ctx, peer, stream)
	return stream, err
}

// wantRefusal checks that the handler answered with one error receipt that
// contains msg, and closed the stream.
func wantRefusal(t *testing.T, stream *pathStream, err error, msg string) {
	t.Helper()

	if err == nil || !strings.Contains(err.Error(), msg) {
		t.Fatalf("got error %v, want %q", err, msg)
	}
	receipts := stream.receipts(t)
	if len(receipts) != 1 || !strings.Contains(receipts[0].Err, msg) {
		t.Fatalf("got receipts %v, want one with the error %q", receipts, msg)
	}
	if stream.reset != 0 || stream.closed != 1 {
		t.Fatalf("got %d resets and %d closes, want the stream closed once", stream.reset, stream.closed)
	}
}

// TestOriginEndsWithError checks the errors that end a push of an origin.
func TestOriginEndsWithError(t *testing.T) {
	t.Parallel()

	chunk := testingc.FixtureChunk("7000")
	peers := pathPeers(chunk.Address(), 40)
	first := peers[0]

	for _, tc := range []struct {
		name        string
		config      func(*testing.T) (pathConfig, *atomic.Int32)
		wantErr     error
		wantStreams int32
		moreStreams int32 // depends on the order of the results
		wantReceipt bool
	}{
		{
			name: "warmup",
			config: func(*testing.T) (pathConfig, *atomic.Int32) {
				r, n := refusingRecorder(nil)
				return pathConfig{warmup: true, recorder: r, topology: mock.WithPeers(peers...)}, n
			},
			wantErr: pushsync.ErrWarmup,
		},
		{
			name: "radius before an attempt",
			config: func(*testing.T) (pathConfig, *atomic.Int32) {
				r, n := refusingRecorder(nil)
				return pathConfig{radius: radiusError(0, 1), recorder: r, topology: mock.WithPeers(peers...)}, n
			},
			wantErr: errPath,
		},
		{
			name: "radius at a result",
			config: func(t *testing.T) (pathConfig, *atomic.Int32) {
				t.Helper()
				r, n := refusingRecorder(map[string]p2p.ProtocolSpec{first.String(): receiptProtocol(t, 0)})
				return pathConfig{radius: radiusError(swarm.MaxPO, 2), recorder: r, topology: mock.WithPeers(first)}, n
			},
			wantErr:     errPath,
			wantStreams: 1,
		},
		{
			name: "topology with no push in flight",
			config: func(*testing.T) (pathConfig, *atomic.Int32) {
				r, n := refusingRecorder(nil)
				return pathConfig{recorder: r, topology: mock.WithClosestPeerErr(errPath)}, n
			},
			wantErr: errPath,
		},
		{
			name: "light node without peers",
			config: func(*testing.T) (pathConfig, *atomic.Int32) {
				r, n := refusingRecorder(nil)
				return pathConfig{light: true, recorder: r, topology: mock.WithPeers()}, n
			},
			wantErr: topology.ErrNotFound,
		},
		{
			name: "light node with a shallow receipt and no peers left",
			config: func(t *testing.T) (pathConfig, *atomic.Int32) {
				t.Helper()
				r, n := refusingRecorder(map[string]p2p.ProtocolSpec{first.String(): receiptProtocol(t, swarm.MaxPO)})
				return pathConfig{light: true, recorder: r, topology: mock.WithPeers(peers[:2]...)}, n
			},
			wantErr:     pushsync.ErrShallowReceipt,
			wantStreams: 2,
			wantReceipt: true,
		},
		{
			// The chunk is within the full node's own AOR (radius 0), yet an
			// existing shallow receipt must take precedence over ErrWantSelf.
			name: "full node within AOR prefers shallow receipt over self",
			config: func(t *testing.T) (pathConfig, *atomic.Int32) {
				t.Helper()
				r, n := refusingRecorder(map[string]p2p.ProtocolSpec{first.String(): receiptProtocol(t, swarm.MaxPO)})
				return pathConfig{recorder: r, topology: mock.WithPeers(peers[:2]...)}, n
			},
			wantErr:     pushsync.ErrShallowReceipt,
			wantStreams: 2,
			wantReceipt: true,
		},
		{
			name: "budget spent",
			config: func(*testing.T) (pathConfig, *atomic.Int32) {
				r, n := refusingRecorder(nil)
				return pathConfig{radius: fixedRadius(swarm.MaxPO), recorder: r, topology: mock.WithPeers(peers...)}, n
			},
			wantErr:     pushsync.ErrNoPush,
			wantStreams: 32,
		},
		{
			// The peers are in the neighborhood, so the two multiplexed
			// pushes add to the budget. The budget counts results, not
			// attempts: two more pushes can be in flight when it is spent.
			name: "budget spent with a shallow receipt",
			config: func(t *testing.T) (pathConfig, *atomic.Int32) {
				t.Helper()
				r, n := refusingRecorder(map[string]p2p.ProtocolSpec{first.String(): receiptProtocol(t, swarm.MaxPO)})
				return pathConfig{recorder: r, topology: mock.WithPeers(peers...)}, n
			},
			wantErr:     pushsync.ErrShallowReceipt,
			wantStreams: 34,
			moreStreams: 2,
			wantReceipt: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				config, streams := tc.config(t)
				ps, _ := newPathNode(t, config)

				receipt, err := ps.PushChunkToClosest(context.Background(), chunk)
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("got %v, want %v", err, tc.wantErr)
				}
				if got := receipt != nil; got != tc.wantReceipt {
					t.Fatalf("got receipt %v, want %v", got, tc.wantReceipt)
				}
				synctest.Wait()
				if got := streams.Load(); got < tc.wantStreams || got > tc.wantStreams+tc.moreStreams {
					t.Fatalf("got %d streams, want %d to %d", got, tc.wantStreams, tc.wantStreams+tc.moreStreams)
				}
			})
		})
	}
}

// TestOverdraftWait checks that a push whose only peers have no credit waits
// for the refresh of the overdraft and tries them again, and that the origin
// ends the wait with the error of its context.
func TestOverdraftWait(t *testing.T) {
	t.Parallel()

	const refresh = 600 * time.Millisecond

	chunk := testingc.FixtureChunk("7000")
	peer := pathPeers(chunk.Address(), 1)[0]

	newNode := func(t *testing.T, refusals int32, wantOriginated bool) *pushsync.PushSync {
		t.Helper()

		var (
			calls atomic.Int32
			acct  *accountingmock.Service
		)
		acct = accountingmock.NewAccounting(accountingmock.WithPrepareCreditFunc(func(peer swarm.Address, price uint64, originated bool) (accounting.Action, error) {
			if originated != wantOriginated {
				t.Errorf("got originated %v, want %v", originated, wantOriginated)
			}
			if calls.Add(1) <= refusals {
				return nil, accounting.ErrOverdraft
			}
			return acct.MakeCreditAction(peer, price), nil
		}))
		ps, _ := newPathNode(t, pathConfig{
			radius:     fixedRadius(2), // the node is outside of the neighborhood
			accounting: acct,
			recorder:   streamtest.New(streamtest.WithProtocols(receiptProtocol(t, 0))),
			topology:   mock.WithPeers(peer),
		})
		return ps
	}

	t.Run("origin", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			ps := newNode(t, 1, true)

			// the receipt can be shallow: only the wait matters
			start := time.Now()
			if _, err := ps.PushChunkToClosest(context.Background(), chunk); err != nil && !errors.Is(err, pushsync.ErrShallowReceipt) {
				t.Fatalf("got %v, want a receipt", err)
			}
			if got := time.Since(start); got != refresh {
				t.Fatalf("got a receipt after %v, want %v", got, refresh)
			}
		})
	})

	t.Run("origin canceled", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			ps := newNode(t, 1, true)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			time.AfterFunc(refresh/2, cancel)

			start := time.Now()
			if _, err := ps.PushChunkToClosest(ctx, chunk); !errors.Is(err, context.Canceled) {
				t.Fatalf("got %v, want %v", err, context.Canceled)
			}
			if got := time.Since(start); got != refresh/2 {
				t.Fatalf("returned after %v, want at the cancel after %v", got, refresh/2)
			}
		})
	})

	// The topology answers ErrWantSelf when the only closer peer is skipped.
	t.Run("forwarder", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			ps := newNode(t, 2, false)

			start := time.Now()
			stream, err := deliverTo(t, ps, chunk, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := time.Since(start); got != 2*refresh {
				t.Fatalf("got a receipt after %v, want %v", got, 2*refresh)
			}
			if receipts := stream.receipts(t); len(receipts) != 1 || receipts[0].Err != "" {
				t.Fatalf("got receipts %v, want one without an error", receipts)
			}
		})
	})

	t.Run("forwarder canceled", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			ps := newNode(t, 1, false)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			time.AfterFunc(refresh/2, cancel)

			start := time.Now()
			if _, err := deliverToContext(ctx, t, ps, chunk, nil); !errors.Is(err, context.Canceled) {
				t.Fatalf("got %v, want %v", err, context.Canceled)
			}
			if got := time.Since(start); got != refresh/2 {
				t.Fatalf("returned after %v, want at the cancel after %v", got, refresh/2)
			}
		})
	})
}

// TestForwarderEndsWithError checks the errors that end a push of a forwarder,
// and the number of peers that it tries.
func TestForwarderEndsWithError(t *testing.T) {
	t.Parallel()

	chunk := testingc.FixtureChunk("7000")
	peers := pathPeers(chunk.Address(), 10)

	for _, tc := range []struct {
		name        string
		config      pathConfig
		wantErr     string
		wantStreams int32
		moreStreams int32 // depends on the order of the results
	}{
		{
			name:    "warmup",
			config:  pathConfig{warmup: true, radius: fixedRadius(swarm.MaxPO), topology: mock.WithPeers(peers...)},
			wantErr: pushsync.ErrWarmup.Error(),
		},
		{
			name:    "radius before an attempt",
			config:  pathConfig{radius: radiusError(swarm.MaxPO, 2), topology: mock.WithPeers(peers...)},
			wantErr: errPath.Error(),
		},
		{
			name:    "topology with no push in flight",
			config:  pathConfig{radius: fixedRadius(swarm.MaxPO), topology: mock.WithClosestPeerErr(errPath)},
			wantErr: errPath.Error(),
		},
		{
			name:    "light node without peers",
			config:  pathConfig{light: true, radius: fixedRadius(swarm.MaxPO), topology: mock.WithPeers()},
			wantErr: topology.ErrNotFound.Error(),
		},
		{
			name:        "one attempt outside of the neighborhood",
			config:      pathConfig{radius: fixedRadius(swarm.MaxPO), topology: mock.WithPeers(peers...)},
			wantErr:     pushsync.ErrNoPush.Error(),
			wantStreams: 1,
		},
		{
			// the results of three pushes end the forward, and each of the
			// first two can start another push
			name:        "three results from the neighborhood",
			config:      pathConfig{radius: fixedRadius(2), topology: mock.WithPeers(peers...)},
			wantErr:     pushsync.ErrNoPush.Error(),
			wantStreams: 3,
			moreStreams: 2,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				recorder, streams := refusingRecorder(nil)
				tc.config.recorder = recorder
				ps, _ := newPathNode(t, tc.config)

				stream, err := deliverTo(t, ps, chunk, nil)
				wantRefusal(t, stream, err, tc.wantErr)
				synctest.Wait()
				if got := streams.Load(); got < tc.wantStreams || got > tc.wantStreams+tc.moreStreams {
					t.Fatalf("got %d streams, want %d to %d", got, tc.wantStreams, tc.wantStreams+tc.moreStreams)
				}
				if got := ps.InflightLen(); got != 0 {
					t.Fatalf("got %d inflight keys, want 0", got)
				}
			})
		})
	}
}

// TestHandlerStoresWhenUnreachable checks that a node that is not reachable
// does not store a chunk of its neighborhood at once, but does when no peer is
// closer.
func TestHandlerStoresWhenUnreachable(t *testing.T) {
	t.Parallel()

	chunk := testingc.FixtureChunk("7000")
	ps, storer := newPathNode(t, pathConfig{unreachable: true, topology: mock.WithClosestPeerErr(topology.ErrWantSelf)})

	stream, err := deliverTo(t, ps, chunk, nil)
	if err != nil {
		t.Fatal(err)
	}
	if receipts := stream.receipts(t); len(receipts) != 1 || receipts[0].Err != "" {
		t.Fatalf("got receipts %v, want one without an error", receipts)
	}
	if !storer.hasChunk(t, chunk.Address()) {
		t.Fatal("chunk not stored")
	}
}

type errorAction struct{}

func (errorAction) Apply() error { return errPath }
func (errorAction) Cleanup()     {}

// TestHandlerReceiptWrite checks how a handler that has a receipt, of its own
// or of another node, ends the stream when it cannot debit the peer or cannot
// write. Only an error before the write of the receipt is sent to the peer.
func TestHandlerReceiptWrite(t *testing.T) {
	t.Parallel()

	chunk := testingc.FixtureChunk("7000")
	peer := pathPeers(chunk.Address(), 1)[0]

	for _, role := range []struct {
		name   string
		radius uint8
	}{
		{name: "storer", radius: 0},
		{name: "forwarder", radius: 2},
	} {
		newNode := func(t *testing.T, debit accounting.Action, debitErr error) *pushsync.PushSync {
			t.Helper()

			ps, _ := newPathNode(t, pathConfig{
				radius: fixedRadius(role.radius),
				accounting: accountingmock.NewAccounting(accountingmock.WithPrepareDebitFunc(func(swarm.Address, uint64) (accounting.Action, error) {
					return debit, debitErr
				})),
				recorder: streamtest.New(streamtest.WithProtocols(receiptProtocol(t, 0))),
				topology: mock.WithPeers(peer),
			})
			return ps
		}

		t.Run(role.name+" prepare debit", func(t *testing.T) {
			t.Parallel()

			stream, err := deliverTo(t, newNode(t, nil, errPath), chunk, nil)
			wantRefusal(t, stream, err, "prepare debit to peer")
		})

		t.Run(role.name+" write", func(t *testing.T) {
			t.Parallel()

			stream, err := deliverTo(t, newNode(t, errorAction{}, nil), chunk, errors.New("write error"))
			if err == nil || !strings.Contains(err.Error(), "send receipt to peer") {
				t.Fatalf("got %v, want the error of the write", err)
			}
			if stream.reset != 1 || stream.closed != 0 {
				t.Fatalf("got %d resets and %d closes, want one reset", stream.reset, stream.closed)
			}
		})

		t.Run(role.name+" apply debit", func(t *testing.T) {
			t.Parallel()

			stream, err := deliverTo(t, newNode(t, errorAction{}, nil), chunk, nil)
			if !errors.Is(err, errPath) {
				t.Fatalf("got %v, want %v", err, errPath)
			}
			if receipts := stream.receipts(t); len(receipts) != 1 || receipts[0].Err != "" {
				t.Fatalf("got receipts %v, want only the receipt without an error", receipts)
			}
			if stream.reset != 1 || stream.closed != 0 {
				t.Fatalf("got %d resets and %d closes, want one reset", stream.reset, stream.closed)
			}
		})
	}
}

// TestSearchIncludesSelf checks that only a forwarder that is a full node
// counts itself among the candidates for the chunk.
func TestSearchIncludesSelf(t *testing.T) {
	t.Parallel()

	chunk := testingc.FixtureChunk("7000")

	for _, tc := range []struct {
		name  string
		light bool
		push  func(*testing.T, *pushsync.PushSync)
		want  bool
	}{
		{name: "origin", push: pushFrom(chunk)},
		{name: "light origin", light: true, push: pushFrom(chunk)},
		{name: "forwarder", push: pushThrough(chunk), want: true},
		{name: "light forwarder", light: true, push: pushThrough(chunk)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var searches atomic.Int32
			ps, _ := newPathNode(t, pathConfig{
				light:  tc.light,
				radius: fixedRadius(swarm.MaxPO),
				topology: mock.WithClosestPeerFunc(func(_ swarm.Address, includeSelf bool, _ topology.Select, _ ...swarm.Address) (swarm.Address, error) {
					searches.Add(1)
					if includeSelf != tc.want {
						t.Errorf("got search with self %v, want %v", includeSelf, tc.want)
					}
					return swarm.ZeroAddress, errPath
				}),
			})
			tc.push(t, ps)
			if searches.Load() == 0 {
				t.Fatal("got no search for a peer")
			}
		})
	}
}

func pushFrom(ch swarm.Chunk) func(*testing.T, *pushsync.PushSync) {
	return func(t *testing.T, ps *pushsync.PushSync) {
		t.Helper()
		if _, err := ps.PushChunkToClosest(context.Background(), ch); !errors.Is(err, errPath) {
			t.Fatalf("got %v, want %v", err, errPath)
		}
	}
}

func pushThrough(ch swarm.Chunk) func(*testing.T, *pushsync.PushSync) {
	return func(t *testing.T, ps *pushsync.PushSync) {
		t.Helper()
		if _, err := deliverTo(t, ps, ch, nil); !errors.Is(err, errPath) {
			t.Fatalf("got %v, want %v", err, errPath)
		}
	}
}

// TestInflightKeyOutlivesHandler checks that a multiplexed push that is still
// on its way holds the inflight key after the handler has returned.
func TestInflightKeyOutlivesHandler(t *testing.T) {
	t.Parallel()

	const delay = 5 * time.Second

	chunk := testingc.FixtureChunk("7000")
	peers := pathPeers(chunk.Address(), 2)

	synctest.Test(t, func(t *testing.T) {
		ps, _ := newPathNode(t, pathConfig{
			radius: fixedRadius(2),
			recorder: streamtest.New(streamtest.WithPeerProtocols(map[string]p2p.ProtocolSpec{
				peers[0].String(): delayedProtocol(receiptProtocol(t, 0), delay/5),
				peers[1].String(): delayedProtocol(receiptProtocol(t, 0), delay),
			})),
			topology: mock.WithPeers(peers...),
		})

		if _, err := deliverTo(t, ps, chunk, nil); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if got := ps.InflightLen(); got != 1 {
			t.Fatalf("got %d inflight keys after the handler, want 1", got)
		}

		time.Sleep(delay)
		synctest.Wait()
		if got := ps.InflightLen(); got != 0 {
			t.Fatalf("got %d inflight keys after the last push, want 0", got)
		}
	})
}

// TestOriginKeepsDeepestShallowReceipt checks that an origin without a valid
// receipt returns the shallow one of the storer closest to the chunk, in
// whichever order the receipts arrive.
func TestOriginKeepsDeepestShallowReceipt(t *testing.T) {
	t.Parallel()

	chunk := testingc.FixtureChunk("7000")
	peers := pathPeers(chunk.Address(), 2)

	// signerAt returns a signer whose overlay has the proximity po to the chunk
	signerAt := func(po uint8) crypto.Signer {
		for {
			signer := pathSigner(t)
			pubKey, err := signer.PublicKey()
			if err != nil {
				t.Fatal(err)
			}
			overlay, err := crypto.NewOverlayAddress(*pubKey, 1, blockHash.Bytes())
			if err != nil {
				t.Fatal(err)
			}
			if swarm.Proximity(overlay.Bytes(), chunk.Address().Bytes()) == po {
				return signer
			}
		}
	}
	shallow, deep := signerAt(0), signerAt(2)

	for _, tc := range []struct {
		name          string
		first, second crypto.Signer
	}{
		{name: "deepest first", first: deep, second: shallow},
		{name: "deepest last", first: shallow, second: deep},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				ps, _ := newPathNode(t, pathConfig{
					light: true,
					recorder: streamtest.New(streamtest.WithPeerProtocols(map[string]p2p.ProtocolSpec{
						peers[0].String(): signedReceiptProtocol(tc.first, swarm.MaxPO),
						peers[1].String(): delayedProtocol(signedReceiptProtocol(tc.second, swarm.MaxPO), time.Second),
					})),
					topology: mock.WithPeers(peers...),
				})

				receipt, err := ps.PushChunkToClosest(context.Background(), chunk)
				if !errors.Is(err, pushsync.ErrShallowReceipt) {
					t.Fatalf("got %v, want %v", err, pushsync.ErrShallowReceipt)
				}
				want, err := deep.Sign(chunk.Address().Bytes())
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(receipt.Signature, want) {
					t.Fatal("got the receipt of the farther storer, want the one of the closer storer")
				}
			})
		})
	}
}

// TestSearchErrorWithPendingPush checks that when a multiplexed peer search
// ends with an error (or ErrWantSelf) while an earlier push is already in
// flight, both origin and forwarder keep waiting for the pending push instead
// of aborting or storing early.
func TestSearchErrorWithPendingPush(t *testing.T) {
	t.Parallel()

	chunk := testingc.FixtureChunk("7000")
	peer := pathPeers(chunk.Address(), 1)[0]

	t.Run("origin", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			var searches atomic.Int32
			ps, _ := newPathNode(t, pathConfig{
				recorder: streamtest.New(streamtest.WithPeerProtocols(map[string]p2p.ProtocolSpec{
					peer.String(): delayedProtocol(receiptProtocol(t, 0), time.Second),
				})),
				topology: mock.WithClosestPeerFunc(func(_ swarm.Address, _ bool, _ topology.Select, skip ...swarm.Address) (swarm.Address, error) {
					if searches.Add(1) == 1 && len(skip) == 0 {
						return peer, nil
					}
					return swarm.ZeroAddress, errPath
				}),
			})

			receipt, err := ps.PushChunkToClosest(context.Background(), chunk)
			if err != nil {
				t.Fatalf("got %v, want valid receipt from pending push", err)
			}
			if !receipt.Address.Equal(chunk.Address()) {
				t.Fatalf("got receipt for %s, want %s", receipt.Address, chunk.Address())
			}
		})
	})

	t.Run("forwarder", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			// With radius 2 the node (PO 1) forwards into the neighborhood (PO >= 8),
			// which triggers multiplexed searches; with the only closer peer skipped,
			// ClosestPeer returns ErrWantSelf while the first push is pending.
			ps, storer := newPathNode(t, pathConfig{
				radius: fixedRadius(2),
				recorder: streamtest.New(streamtest.WithPeerProtocols(map[string]p2p.ProtocolSpec{
					peer.String(): delayedProtocol(receiptProtocol(t, 0), time.Second),
				})),
				topology: mock.WithPeers(peer),
			})

			stream, err := deliverTo(t, ps, chunk, nil)
			if err != nil {
				t.Fatal(err)
			}
			if receipts := stream.receipts(t); len(receipts) != 1 || receipts[0].Err != "" {
				t.Fatalf("got receipts %v, want forwarded receipt without error", receipts)
			}
			if storer.hasChunk(t, chunk.Address()) {
				t.Fatal("chunk stored locally while a closer peer push was pending")
			}
		})
	})
}

// TestForwarderDoesNotWaitForPendingAfterBudget checks that once a forwarder's
// budget is exhausted by failed results, it returns ErrNoPush immediately even
// if a slow multiplexed push is still in flight, while keeping the inflight
// key held until that slow push finishes.
func TestForwarderDoesNotWaitForPendingAfterBudget(t *testing.T) {
	t.Parallel()

	const slowDelay = 10 * time.Second

	chunk := testingc.FixtureChunk("7000")
	peers := pathPeers(chunk.Address(), 4)

	synctest.Test(t, func(t *testing.T) {
		recorder, _ := refusingRecorder(map[string]p2p.ProtocolSpec{
			peers[0].String(): delayedProtocol(receiptProtocol(t, 0), slowDelay),
		})
		ps, _ := newPathNode(t, pathConfig{
			radius:   fixedRadius(2),
			recorder: recorder,
			topology: mock.WithPeers(peers...),
		})

		start := time.Now()
		stream, err := deliverTo(t, ps, chunk, nil)
		wantRefusal(t, stream, err, pushsync.ErrNoPush.Error())
		if elapsed := time.Since(start); elapsed >= slowDelay {
			t.Fatalf("handler waited %v for slow push after budget was spent", elapsed)
		}

		synctest.Wait()
		if got := ps.InflightLen(); got != 1 {
			t.Fatalf("got %d inflight keys while slow push is still running, want 1", got)
		}

		time.Sleep(slowDelay)
		synctest.Wait()
		if got := ps.InflightLen(); got != 0 {
			t.Fatalf("got %d inflight keys after slow push finished, want 0", got)
		}
	})
}
