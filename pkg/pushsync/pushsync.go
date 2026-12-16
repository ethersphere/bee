// Copyright 2020 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package pushsync provides the pushsync protocol
// implementation.
package pushsync

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/ethersphere/bee/v2/pkg/accounting"
	"github.com/ethersphere/bee/v2/pkg/cac"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/p2p"
	"github.com/ethersphere/bee/v2/pkg/p2p/protobuf"
	"github.com/ethersphere/bee/v2/pkg/postage"
	"github.com/ethersphere/bee/v2/pkg/pricer"
	"github.com/ethersphere/bee/v2/pkg/pushsync/internal/firsthop"
	"github.com/ethersphere/bee/v2/pkg/pushsync/pb"
	"github.com/ethersphere/bee/v2/pkg/safe"
	"github.com/ethersphere/bee/v2/pkg/skippeers"
	"github.com/ethersphere/bee/v2/pkg/soc"
	"github.com/ethersphere/bee/v2/pkg/stabilization"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/topology"
	"github.com/ethersphere/bee/v2/pkg/tracing"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/time/rate"
)

// loggerName is the tree path name of the logger for this package.
const loggerName = "pushsync"

const (
	protocolName    = "pushsync"
	protocolVersion = "1.3.1"
	streamName      = "pushsync"
)

const (
	defaultTTL         = 30 * time.Second // request time to live
	preemptiveInterval = 5 * time.Second  // P90 request time to live
	skiplistDur        = 5 * time.Minute
	overDraftRefresh   = time.Millisecond * 600
)

const (
	maxMultiplexForwards = 2 // number of extra peers to forward the request from the multiplex node
	maxPushErrors        = 32
)

var (
	ErrNoPush            = errors.New("could not push chunk")
	ErrOutOfDepthStoring = errors.New("storing outside of the neighborhood")
	ErrWarmup            = errors.New("node warmup time not complete")
	ErrShallowReceipt    = errors.New("shallow receipt")
	ErrFwdOut            = errors.New("chunk forwarded out")
	ErrChunkInflight     = errors.New("chunk already inflight")
)

type PushSyncer interface {
	PushChunkToClosest(ctx context.Context, ch swarm.Chunk) (*Receipt, error)
}

type Receipt struct {
	Address   swarm.Address
	Signature []byte
	Nonce     []byte
}

type Storer interface {
	storage.PushReporter
	ReservePutter() storage.Putter
}

type PushSync struct {
	address                 swarm.Address
	networkID               uint64
	radius                  func() (uint8, error)
	nonce                   []byte
	streamer                p2p.StreamerDisconnecter
	store                   Storer
	topologyDriver          topology.Driver
	unwrap                  func(swarm.Chunk)
	gsocHandler             func(*soc.SOC)
	logger                  log.Logger
	accounting              accounting.Interface
	pricer                  pricer.Interface
	metrics                 metrics
	tracer                  *tracing.Tracer
	validStamp              postage.ValidStampFn
	signer                  crypto.Signer
	fullNode                bool
	errSkip                 *skippeers.List
	firstHops               *firsthop.Memory // receipt results of the first hops of an origin
	stabilizer              stabilization.Subscriber
	overDraftRefreshLimiter *rate.Limiter
	inflightChunks          *inflight
}

type receiptResult struct {
	pushTime time.Time
	peer     swarm.Address
	receipt  *pb.Receipt
	err      error
}

func New(
	address swarm.Address,
	networkID uint64,
	nonce []byte,
	streamer p2p.StreamerDisconnecter,
	store Storer,
	radius func() (uint8, error),
	topology topology.Driver,
	fullNode bool,
	unwrap func(swarm.Chunk),
	gsocHandler func(*soc.SOC),
	validStamp postage.ValidStampFn,
	logger log.Logger,
	accounting accounting.Interface,
	pricer pricer.Interface,
	signer crypto.Signer,
	tracer *tracing.Tracer,
	stabilizer stabilization.Subscriber,
) *PushSync {
	firstHops := firsthop.New(time.Now)
	ps := &PushSync{
		address:                 address,
		radius:                  radius,
		networkID:               networkID,
		nonce:                   nonce,
		streamer:                streamer,
		store:                   store,
		topologyDriver:          topology,
		fullNode:                fullNode,
		unwrap:                  unwrap,
		gsocHandler:             gsocHandler,
		logger:                  logger.WithName(loggerName).Register(),
		accounting:              accounting,
		pricer:                  pricer,
		metrics:                 newMetrics(firstHops.Size),
		tracer:                  tracer,
		signer:                  signer,
		errSkip:                 skippeers.NewList(time.Minute),
		firstHops:               firstHops,
		stabilizer:              stabilizer,
		overDraftRefreshLimiter: rate.NewLimiter(rate.Every(time.Second), 1),
		inflightChunks:          newInflight(),
	}

	ps.validStamp = ps.validStampWrapper(validStamp)
	return ps
}

func (s *PushSync) Protocol() p2p.ProtocolSpec {
	return p2p.ProtocolSpec{
		Name:    protocolName,
		Version: protocolVersion,
		StreamSpecs: []p2p.StreamSpec{
			{
				Name:    streamName,
				Handler: s.handler,
			},
		},
	}
}

// handler handles chunk delivery from other node and forwards to its destination node.
// If the current node is the destination, it stores in the local store and sends a receipt.
func (ps *PushSync) handler(ctx context.Context, p p2p.Peer, stream p2p.Stream) (err error) {
	now := time.Now()

	w, r := protobuf.NewWriterAndReader(stream)
	var attemptedWrite bool

	ctx, cancel := context.WithTimeout(ctx, defaultTTL)
	defer cancel()

	defer func() {
		if err != nil {
			ps.metrics.TotalHandlerTime.WithLabelValues("failure").Observe(time.Since(now).Seconds())
			ps.metrics.TotalHandlerErrors.Inc()
			if !attemptedWrite {
				if writeErr := w.WriteMsgWithContext(ctx, &pb.Receipt{Err: err.Error()}); writeErr == nil {
					_ = stream.FullClose()
					return
				}
			}
			_ = stream.Reset()
		} else {
			ps.metrics.TotalHandlerTime.WithLabelValues("success").Observe(time.Since(now).Seconds())
			_ = stream.FullClose()
		}
	}()

	var ch pb.Delivery
	if err = r.ReadMsgWithContext(ctx, &ch); err != nil {
		return fmt.Errorf("pushsync read delivery: %w", err)
	}

	ps.metrics.TotalReceived.Inc()

	chunk := swarm.NewChunk(swarm.NewAddress(ch.Address), ch.Data)
	chunkAddress := chunk.Address()

	span, _, ctx := ps.tracer.StartSpanFromContext(ctx, "pushsync-handler", ps.logger, trace.WithSpanKind(trace.SpanKindServer), trace.WithAttributes(
		attribute.String("swarm.chunk.address", chunkAddress.String()),
		attribute.Int64("swarm.tag.id", int64(chunk.TagID())),
		attribute.String("swarm.peer.address", p.Address.String()),
	))

	var (
		stored bool
		reason string
	)

	defer func() {
		if err != nil {
			tracing.RecordError(span, err)
		} else {
			attrs := []attribute.KeyValue{attribute.Bool("swarm.operation.success", true)}
			if stored {
				attrs = append(attrs,
					attribute.Bool("swarm.chunk.stored", true),
					attribute.String("swarm.chunk.store_reason", reason),
				)
			}
			span.SetAttributes(attrs...)
		}
		span.End()
	}()

	stamp := new(postage.Stamp)
	err = stamp.UnmarshalBinary(ch.Stamp)
	if err != nil {
		return fmt.Errorf("pushsync stamp unmarshall: %w", err)
	}
	chunk.WithStamp(stamp)

	var sch *soc.SOC
	if !cac.Valid(chunk) {
		sch, err = soc.FromChunkValidate(chunk)
		if err != nil {
			return swarm.ErrInvalidChunk
		}
	}

	price := ps.pricer.Price(chunkAddress)

	rad, err := ps.radius()
	if err != nil {
		return fmt.Errorf("pushsync: storage radius: %w", err)
	}

	store := func(ctx context.Context) error {
		ps.metrics.Storer.Inc()

		chunkToPut, err := ps.validStamp(chunk)
		if err != nil {
			return fmt.Errorf("invalid stamp: %w", err)
		}

		err = ps.store.ReservePutter().Put(ctx, chunkToPut)
		if err != nil {
			return fmt.Errorf("reserve put: %w", err)
		}

		if sch != nil {
			ps.logger.Debug("handle gsoc", "peer_address", p.Address, "chunk_address", chunkAddress, "wrapped_chunk_address", sch.WrappedChunk().Address())
			ps.gsocHandler(sch)
		} else {
			safe.Go(ps.logger, "pushsync-unwrap-chunk", func() {
				ps.unwrap(chunkToPut)
			})
		}

		signature, err := ps.signer.Sign(chunkToPut.Address().Bytes())
		if err != nil {
			return fmt.Errorf("receipt signature: %w", err)
		}

		// return back receipt
		debit, err := ps.accounting.PrepareDebit(ctx, p.Address, price)
		if err != nil {
			return fmt.Errorf("prepare debit to peer %s before writeback: %w", p.Address.String(), err)
		}
		defer debit.Cleanup()

		attemptedWrite = true

		receipt := pb.Receipt{Address: chunkToPut.Address().Bytes(), Signature: signature, Nonce: ps.nonce, StorageRadius: uint32(rad)}
		if err := w.WriteMsgWithContext(ctx, &receipt); err != nil {
			return fmt.Errorf("send receipt to peer %s: %w", p.Address.String(), err)
		}

		return debit.Apply()
	}

	if ps.topologyDriver.IsReachable() && swarm.Proximity(ps.address.Bytes(), chunkAddress.Bytes()) >= rad {
		stored, reason = true, "is within AOR"
		return store(ctx)
	}

	if p.FullNode {
		closer, err := p.Address.Closer(chunk.Address(), ps.address)
		if err != nil {
			return fmt.Errorf("closer: %w", err)
		}
		// peer is closer to the chunk than us, it tried to forward away.
		if closer {
			ps.metrics.FwdOut.Inc()
			return ErrFwdOut
		}
	}

	// A node that forwards the chunk holds its key until the handler and every
	// forward it started are done; a copy that arrives meanwhile is rejected,
	// which breaks forwarding loops. A node with no peer closer to the chunk
	// will store it and never forward, so it cannot be in a loop and takes no
	// key: a copy arriving by another route is stored as usual. ClosestPeer
	// without filters or skipped peers is the widest search forward can make,
	// so ErrWantSelf here means forward finds no peer either.
	//
	// The key is the identity address and the raw stamp, which are forwarded
	// unchanged, so a looping copy matches, while different SOC payloads or
	// the same chunk under another stamp do not.
	var inflightKey string
	if _, errClosest := ps.topologyDriver.ClosestPeer(chunkAddress, ps.fullNode, topology.Select{}); !errors.Is(errClosest, topology.ErrWantSelf) {
		idAddress := chunkAddress
		if sch != nil {
			if idAddress, err = storage.IdentityAddress(chunk); err != nil {
				return fmt.Errorf("pushsync identity address: %w", err)
			}
		}
		inflightKey = idAddress.ByteString() + string(ch.Stamp)

		if ps.inflightChunks.add(inflightKey) {
			ps.metrics.InflightRejected.Inc()
			return ErrChunkInflight
		}
		defer ps.inflightChunks.del(inflightKey)
	}

	switch receipt, err := ps.forward(ctx, chunk, inflightKey); {
	case errors.Is(err, topology.ErrWantSelf):
		// Out-of-AOR chunks are unreachable via retrieval even when not
		// evicted; let the origin try the next peer instead.
		if swarm.Proximity(ps.address.Bytes(), chunkAddress.Bytes()) < rad {
			ps.metrics.OutOfDepthStoring.Inc()
			return ErrOutOfDepthStoring
		}
		stored, reason = true, "want self"
		return store(ctx)
	case err == nil:
		ps.metrics.Forwarder.Inc()

		debit, err := ps.accounting.PrepareDebit(ctx, p.Address, price)
		if err != nil {
			return fmt.Errorf("prepare debit to peer %s before writeback: %w", p.Address.String(), err)
		}
		defer debit.Cleanup()

		attemptedWrite = true

		// pass back the receipt
		if err := w.WriteMsgWithContext(ctx, receipt); err != nil {
			return fmt.Errorf("send receipt to peer %s: %w", p.Address.String(), err)
		}

		return debit.Apply()
	default:
		ps.metrics.Forwarder.Inc()
		return fmt.Errorf("handler: push to closest chunk %s: %w", chunkAddress, err)

	}
}

// PushChunkToClosest sends chunk to the closest peer by opening a stream. It then waits for
// a receipt from that peer and returns error or nil based on the receiving and
// the validity of the receipt.
func (ps *PushSync) PushChunkToClosest(ctx context.Context, ch swarm.Chunk) (*Receipt, error) {
	ps.metrics.TotalOutgoing.Inc()
	r, err := ps.pushAsOrigin(ctx, ch)
	if errors.Is(err, ErrShallowReceipt) {
		return &Receipt{
			Address:   swarm.NewAddress(r.Address),
			Signature: r.Signature,
			Nonce:     r.Nonce,
		}, err
	}
	if err != nil {
		return nil, err
	}

	return &Receipt{
		Address:   swarm.NewAddress(r.Address),
		Signature: r.Signature,
		Nonce:     r.Nonce,
	}, nil
}

// pushAsOrigin pushes a chunk of this node into the network and returns a
// receipt from a storer within the neighborhood of the chunk. It spends a
// budget of maxPushErrors failed pushes, picks its first hops with the
// first-hop memory, and starts another push every preemptiveInterval while one
// is slow. An origin does not store the chunk first, so that it always reaches
// the network; it returns topology.ErrWantSelf, which tells the caller to store
// the chunk, only when no peer is left and the chunk is within its own AOR.
func (ps *PushSync) pushAsOrigin(ctx context.Context, ch swarm.Chunk) (*pb.Receipt, error) {
	if !ps.stabilizer.IsStabilized() {
		return nil, ErrWarmup
	}

	ps.metrics.TotalRequests.Inc()

	run, err := ps.newPushRun(ctx, ch, true, "", maxPushErrors)
	if err != nil {
		return nil, err
	}
	defer run.close()

	op := ps.newOriginPush(ch.Address())

	ticker := time.NewTicker(preemptiveInterval)
	defer ticker.Stop()

	var (
		shallowReceipt   *pb.Receipt
		shallowReceiptPO uint8
	)

	// An origin whose budget is spent still waits for the pushes in flight:
	// they run on their own timeout and are paid for when their receipt
	// arrives, so dropping their result would waste a valid receipt.
	for run.budget > 0 || run.inflight > 0 {
		select {
		case <-run.ctx.Done():
			return nil, ErrNoPush
		case <-ticker.C:
			if run.budget > 0 {
				run.retry()
			}
		case <-run.retryC:
			if run.budget <= 0 {
				continue
			}

			// The radius can change between two attempts of one push.
			rad, err := ps.radius()
			if err != nil {
				return nil, fmt.Errorf("pushsync: storage radius: %w", err)
			}

			skipped := run.skipped()
			peer, err := op.next(rad, skipped)

			if waited, err := run.awaitOverdraft(err); err != nil {
				return nil, err
			} else if waited {
				continue
			}

			if errors.Is(err, topology.ErrNotFound) {
				if run.inflight > 0 {
					continue // wait for the result of the push in flight
				}
				// prefer a shallow peer over self-store when one exists
				if shallowReceipt != nil {
					return shallowReceipt, ErrShallowReceipt
				}
				if ps.fullNode {
					// An origin stores the chunk itself only within its AOR;
					// outside of it the chunk would be as good as lost.
					if swarm.Proximity(ps.address.Bytes(), ch.Address().Bytes()) >= rad {
						return nil, topology.ErrWantSelf
					}
					// Peers were tried and none of them took the chunk,
					// or they are all skipped for now: retrying right away
					// cannot succeed, unlike the case of a node that has
					// no peers at all.
					if len(skipped) > 0 {
						ps.metrics.OriginNoPeersLeft.Inc()
						return nil, ErrOutOfDepthStoring
					}
				}
				ps.logger.Debug("no peers left", "chunk_address", ch.Address(), "error", err)
				return nil, err
			}

			if err != nil {
				if run.inflight == 0 {
					return nil, err
				}
				ps.logger.Debug("next peer", "chunk_address", ch.Address(), "error", err)
				continue // wait for the result of the push in flight
			}

			run.send(peer, rad)

		case result := <-run.results:
			run.received(result)

			// The receipt is checked and recorded at the same radius.
			rad, err := ps.radius()
			if err != nil {
				return nil, fmt.Errorf("pushsync: storage radius: %w", err)
			}

			if result.err == nil {
				// Cache the best (highest-PO) shallow receipt and exhaust the
				// budget; surface ErrShallowReceipt only when nothing better lands.
				po, err := ps.checkReceipt(result.receipt, result.peer, rad)
				if err == nil {
					op.record(rad, result.peer, nil)
					return result.receipt, nil
				}
				if errors.Is(err, ErrShallowReceipt) && (shallowReceipt == nil || po > shallowReceiptPO) {
					shallowReceipt = result.receipt
					shallowReceiptPO = po
				}
				result.err = err
			}

			// A shallow receipt starts a pause of the first hop. An error
			// does too, or only removes its valid record.
			op.record(rad, result.peer, result.err)
			run.failed(result)
		}
	}

	if shallowReceipt != nil {
		return shallowReceipt, ErrShallowReceipt
	}
	return nil, ErrNoPush
}

// forward pushes a chunk received from a peer to a peer closer to the chunk
// and returns the receipt it gets back unchecked; the origin checks it. A
// forwarder makes one attempt, plus maxMultiplexForwards parallel ones once it
// reaches into the neighborhood of the chunk; retries are left to the origin.
// It returns topology.ErrWantSelf when no peer is closer than this full node,
// and the caller decides whether to store the chunk.
//
// A non-empty inflightKey must already be held by the caller; every push
// spawned here holds it too, so the key outlives the caller while pushes are
// running.
func (ps *PushSync) forward(ctx context.Context, ch swarm.Chunk, inflightKey string) (*pb.Receipt, error) {
	if !ps.stabilizer.IsStabilized() {
		return nil, ErrWarmup
	}

	ps.metrics.TotalRequests.Inc()

	run, err := ps.newPushRun(ctx, ch, false, inflightKey, 1)
	if err != nil {
		return nil, err
	}
	defer run.close()

	for run.budget > 0 {
		select {
		case <-run.ctx.Done():
			return nil, ErrNoPush
		case <-run.retryC:
			rad, err := ps.radius()
			if err != nil {
				return nil, fmt.Errorf("pushsync: storage radius: %w", err)
			}

			peer, err := ps.closestPeer(ch.Address(), false, run.skipped())

			if waited, err := run.awaitOverdraft(err); err != nil {
				return nil, err
			} else if waited {
				continue
			}

			if errors.Is(err, topology.ErrNotFound) {
				if run.inflight > 0 {
					continue // wait for the result of the push in flight
				}
				if ps.fullNode {
					return nil, topology.ErrWantSelf
				}
				ps.logger.Debug("no peers left", "chunk_address", ch.Address(), "error", err)
				return nil, err
			}

			if err != nil {
				if run.inflight == 0 {
					return nil, err
				}
				ps.logger.Debug("next peer", "chunk_address", ch.Address(), "error", err)
				continue // wait for the result of the push in flight
			}

			run.send(peer, rad)

		case result := <-run.results:
			run.received(result)
			if result.err == nil {
				return result.receipt, nil
			}
			run.failed(result)
		}
	}

	return nil, ErrNoPush
}

// pushRun is the state of one push that the origin and forwarder loops share:
// the peers tried, the attempt budget and the pushes in flight.
type pushRun struct {
	ps          *PushSync
	ctx         context.Context
	cancel      context.CancelFunc
	ch          swarm.Chunk
	idAddress   swarm.Address
	origin      bool
	inflightKey string // held by every push in flight, if not empty
	skip        *skippeers.List
	retryC      chan struct{} // a signal to start another push
	results     chan receiptResult
	budget      int // pushes that may still fail; multiplexing adds to it
	inflight    int // pushes started and not yet returned
	multiplex   int // parallel pushes left to start within the neighborhood
}

func (ps *PushSync) newPushRun(ctx context.Context, ch swarm.Chunk, origin bool, inflightKey string, budget int) (*pushRun, error) {
	idAddress, err := storage.IdentityAddress(ch)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithCancel(ctx)
	run := &pushRun{
		ps:          ps,
		ctx:         ctx,
		cancel:      cancel,
		ch:          ch,
		idAddress:   idAddress,
		origin:      origin,
		inflightKey: inflightKey,
		skip:        skippeers.NewList(0),
		retryC:      make(chan struct{}, max(1, maxMultiplexForwards)),
		results:     make(chan receiptResult),
		budget:      budget,
		multiplex:   maxMultiplexForwards,
	}
	run.retry()
	return run, nil
}

func (r *pushRun) close() {
	r.cancel()
	r.skip.Close()
}

// retry signals the loop to start another push, unless a signal is pending.
func (r *pushRun) retry() {
	select {
	case r.retryC <- struct{}{}:
	case <-r.ctx.Done():
	default:
	}
}

// skipped returns the peers not to push to: those tried by this push and
// those that recently failed for the chunk.
func (r *pushRun) skipped() []swarm.Address {
	return append(r.skip.ChunkPeers(r.idAddress), r.ps.errSkip.ChunkPeers(r.idAddress)...)
}

// awaitOverdraft waits for the overdraft of skipped peers to refresh when no
// peer was found, and signals a retry. ErrWantSelf on a forwarder can mean that
// closer peers exist but are overdraft-skipped, so it waits before falling back
// to self too. It reports whether it waited, or the error of the context.
func (r *pushRun) awaitOverdraft(err error) (bool, error) {
	if !errors.Is(err, topology.ErrNotFound) && !errors.Is(err, topology.ErrWantSelf) {
		return false, nil
	}
	if r.skip.PruneExpiresAfter(r.idAddress, overDraftRefresh) == 0 {
		return false, nil
	}

	r.ps.metrics.OverdraftRefresh.Inc()
	if r.ps.overDraftRefreshLimiter.Allow() {
		r.ps.logger.Debug("sleeping to refresh overdraft balance")
	}

	select {
	case <-time.After(overDraftRefresh):
		r.retry()
		return true, nil
	case <-r.ctx.Done():
		return false, r.ctx.Err()
	}
}

// send starts a push to the peer. Once the peer is within the neighborhood of
// the chunk, the run also starts the multiplexed pushes to other peers there.
// A peer whose credit cannot be reserved is skipped until its overdraft
// refreshes.
func (r *pushRun) send(peer swarm.Address, rad uint8) {
	ps := r.ps

	if swarm.Proximity(peer.Bytes(), r.ch.Address().Bytes()) >= rad {
		for ; r.multiplex > 0; r.multiplex-- {
			r.retry()
			r.budget++
		}
	}

	action, err := ps.prepareCredit(r.ctx, peer, r.ch, r.origin)
	if err != nil {
		r.retry()
		r.skip.Add(r.idAddress, peer, overDraftRefresh)
		return
	}
	r.skip.Forever(r.idAddress, peer)

	ps.metrics.TotalSendAttempts.Inc()
	r.inflight++

	key := r.inflightKey
	if key != "" {
		ps.inflightChunks.inc(key)
	}

	ctx, results, ch := r.ctx, r.results, r.ch
	safe.Go(ps.logger, "pushsync-push", func() {
		if key != "" {
			defer ps.inflightChunks.del(key)
		}
		ps.push(ctx, results, peer, ch, action)
	})
}

// received accounts for a push that returned.
func (r *pushRun) received(result receiptResult) {
	r.inflight--
	r.ps.measurePushPeer(result.pushTime, result.err)
}

// failed spends the budget on a push that did not bring a valid receipt,
// skips its peer for the chunk and signals a retry.
func (r *pushRun) failed(result receiptResult) {
	r.ps.metrics.TotalFailedSendAttempts.Inc()
	r.ps.logger.Debug("could not push to peer", "chunk_address", r.ch.Address(), "id_address", r.idAddress, "peer_address", result.peer, "error", result.err)

	r.budget--
	r.ps.errSkip.Add(r.idAddress, result.peer, skiplistDur)

	r.retry()
}

func (ps *PushSync) closestPeer(chunkAddress swarm.Address, origin bool, skipList []swarm.Address) (swarm.Address, error) {
	includeSelf := ps.fullNode && !origin

	// With self included, ErrWantSelf only says that no peer passing the
	// filter is closer than this node. A closer peer that is merely unhealthy
	// or unreachable is still a better destination than this node, so the
	// search is widened in that case as well.
	widen := func(err error) bool {
		return errors.Is(err, topology.ErrNotFound) || errors.Is(err, topology.ErrWantSelf)
	}

	peer, err := ps.topologyDriver.ClosestPeer(chunkAddress, includeSelf, topology.Select{Reachable: true, Healthy: true}, skipList...)
	if widen(err) {
		peer, err := ps.topologyDriver.ClosestPeer(chunkAddress, includeSelf, topology.Select{Reachable: true}, skipList...)
		if widen(err) {
			return ps.topologyDriver.ClosestPeer(chunkAddress, includeSelf, topology.Select{}, skipList...)
		}
		return peer, err
	}

	return peer, err
}

func (ps *PushSync) push(parentCtx context.Context, resultChan chan<- receiptResult, peer swarm.Address, ch swarm.Chunk, action accounting.Action) {
	// here we use a background timeout context because we do not want another push attempt to cancel this one
	ctx, cancel := context.WithTimeout(context.Background(), defaultTTL)
	defer cancel()

	var (
		err     error
		receipt *pb.Receipt
	)

	now := time.Now()

	spanInner, _, _ := ps.tracer.FollowSpanFromContext(context.WithoutCancel(parentCtx), "push-chunk-async", ps.logger, trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(
		attribute.String("swarm.chunk.address", ch.Address().String()),
	))

	defer func() {
		if err != nil {
			tracing.RecordError(spanInner, err)
		} else {
			spanInner.SetAttributes(attribute.Bool("swarm.operation.success", true))
		}
		spanInner.End()
		select {
		case resultChan <- receiptResult{pushTime: now, peer: peer, err: err, receipt: receipt}:
		case <-parentCtx.Done():
		}
	}()

	defer action.Cleanup()

	spanInner.SetAttributes(attribute.String("swarm.peer.address", peer.String()))

	receipt, err = ps.pushChunkToPeer(tracing.WithContext(ctx, spanInner.SpanContext()), peer, ch)
	if err != nil {
		return
	}

	ps.metrics.TotalSent.Inc()

	err = action.Apply()
}

// checkReceipt validates the receipt and returns the storer-to-chunk PO so
// callers can rank shallow receipts; PO is zero on signature errors. Strict
// po >= r: a chunk is not synced until it lands within the AOR.
func (ps *PushSync) checkReceipt(receipt *pb.Receipt, firstHop swarm.Address, r uint8) (uint8, error) {
	addr := swarm.NewAddress(receipt.Address)

	publicKey, err := crypto.Recover(receipt.Signature, addr.Bytes())
	if err != nil {
		return 0, fmt.Errorf("pushsync: receipt recover: %w", err)
	}

	peer, err := crypto.NewOverlayAddress(*publicKey, ps.networkID, receipt.Nonce)
	if err != nil {
		return 0, fmt.Errorf("pushsync: receipt storer address: %w", err)
	}

	po := swarm.Proximity(addr.Bytes(), peer.Bytes())

	if po < r || uint32(po) < receipt.StorageRadius {
		ps.metrics.ShallowReceiptDepth.WithLabelValues(strconv.Itoa(int(po))).Inc()
		ps.metrics.ShallowReceipt.Inc()
		ps.logger.Debug("shallow receipt", "chunk_address", addr, "peer_address", peer, "proximity_order", po, "peer_radius", receipt.StorageRadius, "self_radius", r, "first_hop", firstHop)
		return po, ErrShallowReceipt
	}

	ps.metrics.ReceiptDepth.WithLabelValues(strconv.Itoa(int(po))).Inc()
	ps.logger.Debug("chunk pushed", "chunk_address", addr, "peer_address", peer, "proximity_order", po, "first_hop", firstHop)

	return po, nil
}

func (ps *PushSync) pushChunkToPeer(ctx context.Context, peer swarm.Address, ch swarm.Chunk) (receipt *pb.Receipt, err error) {
	streamer, err := ps.streamer.NewStream(ctx, peer, nil, protocolName, protocolVersion, streamName)
	if err != nil {
		return nil, fmt.Errorf("new stream for peer %s: %w", peer.String(), err)
	}

	defer func() {
		if err != nil {
			_ = streamer.Reset()
		} else {
			_ = streamer.FullClose()
		}
	}()

	w, r := protobuf.NewWriterAndReader(streamer)
	stamp, err := ch.Stamp().MarshalBinary()
	if err != nil {
		return nil, err
	}
	err = w.WriteMsgWithContext(ctx, &pb.Delivery{
		Address: ch.Address().Bytes(),
		Data:    ch.Data(),
		Stamp:   stamp,
	})
	if err != nil {
		return nil, err
	}

	// if the chunk has a tag, then it's from a local deferred upload
	if ch.TagID() != 0 {
		err = ps.store.Report(ctx, ch, storage.ChunkSent)
		if err != nil && !errors.Is(err, storage.ErrNotFound) {
			err = fmt.Errorf("tag %d increment: %w", ch.TagID(), err)
			return
		}
	}

	var rec pb.Receipt
	if err = r.ReadMsgWithContext(ctx, &rec); err != nil {
		return nil, err
	}
	if rec.Err != "" {
		return nil, p2p.NewChunkDeliveryError(rec.Err)
	}

	if !ch.Address().Equal(swarm.NewAddress(rec.Address)) {
		return nil, fmt.Errorf("invalid receipt. chunk %s, peer %s", ch.Address(), peer)
	}

	return &rec, nil
}

func (ps *PushSync) prepareCredit(ctx context.Context, peer swarm.Address, ch swarm.Chunk, origin bool) (accounting.Action, error) {
	creditAction, err := ps.accounting.PrepareCredit(ctx, peer, ps.pricer.PeerPrice(peer, ch.Address()), origin)
	if err != nil {
		return nil, err
	}

	return creditAction, nil
}

func (ps *PushSync) measurePushPeer(t time.Time, err error) {
	var status string
	if err != nil {
		status = "failure"
	} else {
		status = "success"
	}
	ps.metrics.PushToPeerTime.WithLabelValues(status).Observe(time.Since(t).Seconds())
}

func (ps *PushSync) validStampWrapper(f postage.ValidStampFn) postage.ValidStampFn {
	return func(c swarm.Chunk) (swarm.Chunk, error) {
		t := time.Now()
		chunk, err := f(c)
		if err != nil {
			ps.metrics.InvalidStampErrors.Inc()
			ps.metrics.StampValidationTime.WithLabelValues("failure").Observe(time.Since(t).Seconds())
		} else {
			ps.metrics.StampValidationTime.WithLabelValues("success").Observe(time.Since(t).Seconds())
		}
		return chunk, err
	}
}

func (s *PushSync) Close() error {
	return s.errSkip.Close()
}

// inflight counts, per key, the holders of a chunk being forwarded: the
// handler that received it and each push it spawned. Pushes run on their own
// timeout and can outlive the handler, so the key is released only when the
// last holder is done.
type inflight struct {
	mu  sync.Mutex
	cur map[string]int
}

func newInflight() *inflight {
	return &inflight{
		cur: make(map[string]int),
	}
}

// add takes the key if it is free and reports whether it was already held.
func (s *inflight) add(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cur[id] > 0 {
		return true
	}
	s.cur[id] = 1
	return false
}

// inc adds a holder to a key that the caller already holds.
func (s *inflight) inc(id string) {
	s.mu.Lock()
	s.cur[id]++
	s.mu.Unlock()
}

// del releases one holder and removes the key when none is left.
func (s *inflight) del(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cur[id] <= 1 {
		delete(s.cur, id)
		return
	}
	s.cur[id]--
}
