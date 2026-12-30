// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pushsync

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ethersphere/bee/v2/pkg/accounting"
	"github.com/ethersphere/bee/v2/pkg/p2p"
	"github.com/ethersphere/bee/v2/pkg/p2p/protobuf"
	"github.com/ethersphere/bee/v2/pkg/pushsync/pb"
	"github.com/ethersphere/bee/v2/pkg/safe"
	"github.com/ethersphere/bee/v2/pkg/skippeers"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/topology"
	"github.com/ethersphere/bee/v2/pkg/tracing"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

type receiptResult struct {
	pushTime time.Time
	peer     swarm.Address
	receipt  *pb.Receipt
	err      error
}

// pushRun is the state of one chunk push that the loops of an origin and of a
// forwarder share: the peers tried, the budget and the pending pushes. Only
// the goroutine of the loop accesses it.
type pushRun struct {
	ps          *PushSync
	ctx         context.Context
	cancel      context.CancelFunc
	ch          swarm.Chunk
	idAddress   swarm.Address
	originated  bool               // tells accounting that the chunk originates on this node
	inflightKey string             // held by each spawned push until done; empty if none
	skip        *skippeers.List    // peers tried, and peers without credit
	retryC      chan struct{}      // a signal to start another push
	results     chan receiptResult // of the pending pushes
	budget      int                // pushes that can still fail before the run ends
	pending     int                // pushes started and not yet returned
	multiplex   int                // extra pushes left to start within the neighborhood
}

// newOriginRun returns a pushRun configured for an origin push. The caller must
// close it.
func (ps *PushSync) newOriginRun(ctx context.Context, ch swarm.Chunk) (*pushRun, error) {
	return ps.newPushRun(ctx, ch, maxPushErrors, true, "")
}

// newForwardRun returns a pushRun configured for a forwarder push. The caller
// must close it.
func (ps *PushSync) newForwardRun(ctx context.Context, ch swarm.Chunk, inflightKey string) (*pushRun, error) {
	return ps.newPushRun(ctx, ch, 1, false, inflightKey)
}

func (ps *PushSync) newPushRun(ctx context.Context, ch swarm.Chunk, budget int, originated bool, inflightKey string) (*pushRun, error) {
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
		originated:  originated,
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

// close ends the run. The pending pushes go on, without a reader of their
// results.
func (r *pushRun) close() {
	r.skip.Close()
	r.cancel()
}

// retry signals the loop to start another push. The signal is dropped when the
// loop has enough of them.
func (r *pushRun) retry() {
	select {
	case r.retryC <- struct{}{}:
	case <-r.ctx.Done():
	default:
	}
}

// skipped returns the peers that must not get the chunk now: the ones that this
// run tried, and the ones that gave an error for the chunk a short time ago.
func (r *pushRun) skipped() []swarm.Address {
	return append(r.skip.ChunkPeers(r.idAddress), r.ps.errSkip.ChunkPeers(r.idAddress)...)
}

// send starts a push to the peer. The first peer within the neighborhood of
// the chunk also adds the multiplexed pushes, which go to other peers in
// parallel. A peer that gives no credit is skipped until its overdraft can be
// refreshed.
func (r *pushRun) send(peer swarm.Address, rad uint8) {
	ps := r.ps

	if swarm.Proximity(peer.Bytes(), r.ch.Address().Bytes()) >= rad {
		for ; r.multiplex > 0; r.multiplex-- {
			r.retry()
			r.budget++
		}
	}

	action, err := ps.accounting.PrepareCredit(r.ctx, peer, ps.pricer.PeerPrice(peer, r.ch.Address()), r.originated)
	if err != nil {
		r.retry()
		r.skip.Add(r.idAddress, peer, overDraftRefresh)
		return
	}
	r.skip.Forever(r.idAddress, peer)

	ps.metrics.TotalSendAttempts.Inc()
	r.pending++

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

// received must be called for each result, before anything else is done with it.
func (r *pushRun) received(result receiptResult) {
	r.pending--
	r.ps.measurePushPeer(result.pushTime, result.err)
}

// failed takes a push without a valid receipt from the budget. Its peer is
// skipped for the chunk, also in later runs, and another push can start.
func (r *pushRun) failed(peer swarm.Address, err error) {
	r.ps.metrics.TotalFailedSendAttempts.Inc()
	r.ps.logger.Debug("could not push to peer", "chunk_address", r.ch.Address(), "id_address", r.idAddress, "peer_address", peer, "error", err)

	r.budget--
	r.ps.errSkip.Add(r.idAddress, peer, skiplistDur)

	r.retry()
}

// refreshOverdrafts clears peers skipped for an overdraft when a search ended
// without a peer, waits until their balance can be refreshed, and signals
// another push. It reports whether it refreshed any overdrafts, or the error of
// the context if canceled while waiting.
func (r *pushRun) refreshOverdrafts(searchErr error) (bool, error) {
	if !noPeer(searchErr) || r.skip.PruneExpiresAfter(r.idAddress, overDraftRefresh) == 0 {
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

// noPeer reports whether a search ended without a peer. With this node included
// in the search, ErrWantSelf says that no peer which passed the filter and is
// not skipped is closer than this node.
func noPeer(err error) bool {
	return errors.Is(err, topology.ErrNotFound) || errors.Is(err, topology.ErrWantSelf)
}

// findPeer returns the peer closest to the chunk that is not in skipList.
// Healthy and reachable peers come first. A closer peer that is merely
// unhealthy or unreachable is still a better destination than this node, so the
// search is widened to these peers also when it ends with ErrWantSelf.
func (ps *PushSync) findPeer(chunkAddress swarm.Address, includeSelf bool, skipList []swarm.Address) (swarm.Address, error) {
	peer, err := ps.topologyDriver.ClosestPeer(chunkAddress, includeSelf, topology.Select{Reachable: true, Healthy: true}, skipList...)
	if noPeer(err) {
		peer, err = ps.topologyDriver.ClosestPeer(chunkAddress, includeSelf, topology.Select{Reachable: true}, skipList...)
	}
	if noPeer(err) {
		peer, err = ps.topologyDriver.ClosestPeer(chunkAddress, includeSelf, topology.Select{}, skipList...)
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

func (ps *PushSync) measurePushPeer(t time.Time, err error) {
	var status string
	if err != nil {
		status = "failure"
	} else {
		status = "success"
	}
	ps.metrics.PushToPeerTime.WithLabelValues(status).Observe(time.Since(t).Seconds())
}
