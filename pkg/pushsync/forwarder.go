// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pushsync

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/ethersphere/bee/v2/pkg/cac"
	"github.com/ethersphere/bee/v2/pkg/p2p"
	"github.com/ethersphere/bee/v2/pkg/p2p/protobuf"
	"github.com/ethersphere/bee/v2/pkg/postage"
	"github.com/ethersphere/bee/v2/pkg/pushsync/pb"
	"github.com/ethersphere/bee/v2/pkg/safe"
	"github.com/ethersphere/bee/v2/pkg/soc"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/topology"
	"github.com/ethersphere/bee/v2/pkg/tracing"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// handler handles chunk delivery from other node and forwards to its destination node.
// If the current node is the destination, it stores in the local store and sends a receipt.
func (ps *PushSync) handler(ctx context.Context, p p2p.Peer, stream p2p.Stream) (err error) {
	now := time.Now()

	w, r := protobuf.NewWriterAndReader(stream)
	d := &delivery{ps: ps, peer: p, w: w}

	ctx, cancel := context.WithTimeout(ctx, defaultTTL)
	defer cancel()

	defer func() {
		if err != nil {
			ps.metrics.TotalHandlerTime.WithLabelValues("failure").Observe(time.Since(now).Seconds())
			ps.metrics.TotalHandlerErrors.Inc()
			if !d.attemptedWrite {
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

	var msg pb.Delivery
	if err = r.ReadMsgWithContext(ctx, &msg); err != nil {
		return fmt.Errorf("pushsync read delivery: %w", err)
	}

	ps.metrics.TotalReceived.Inc()

	d.chunk = swarm.NewChunk(swarm.NewAddress(msg.Address), msg.Data)

	span, _, ctx := ps.tracer.StartSpanFromContext(ctx, "pushsync-handler", ps.logger, trace.WithSpanKind(trace.SpanKindServer), trace.WithAttributes(
		attribute.String("swarm.chunk.address", d.chunk.Address().String()),
		attribute.Int64("swarm.tag.id", int64(d.chunk.TagID())),
		attribute.String("swarm.peer.address", p.Address.String()),
	))
	defer func() { d.endSpan(span, err) }()

	if err := d.validate(msg.Stamp); err != nil {
		return err
	}

	d.price = ps.pricer.Price(d.chunk.Address())

	d.radius, err = ps.radius()
	if err != nil {
		return fmt.Errorf("pushsync: storage radius: %w", err)
	}

	if ps.topologyDriver.IsReachable() && d.withinAOR() {
		return d.store(ctx, "is within AOR")
	}

	return d.forward(ctx)
}

// delivery is a chunk that a peer pushed to this node, and what the handler
// knows about it.
type delivery struct {
	ps       *PushSync
	peer     p2p.Peer
	w        protobuf.Writer
	chunk    swarm.Chunk
	soc      *soc.SOC // nil if the chunk is not a single owner chunk
	rawStamp []byte
	price    uint64
	radius   uint8

	attemptedWrite bool   // the write of the receipt has started
	storeReason    string // why this node stores the chunk; empty if it does not
}

// validate checks the chunk and sets its stamp. The stamp itself is checked
// only by a node that stores the chunk.
func (d *delivery) validate(rawStamp []byte) error {
	stamp := new(postage.Stamp)
	if err := stamp.UnmarshalBinary(rawStamp); err != nil {
		return fmt.Errorf("pushsync stamp unmarshall: %w", err)
	}
	d.rawStamp = rawStamp
	d.chunk.WithStamp(stamp)

	if !cac.Valid(d.chunk) {
		sch, err := soc.FromChunkValidate(d.chunk)
		if err != nil {
			return swarm.ErrInvalidChunk
		}
		d.soc = sch
	}
	return nil
}

// store puts the chunk into the reserve and answers with a receipt that this
// node signs.
func (d *delivery) store(ctx context.Context, reason string) error {
	ps := d.ps
	d.storeReason = reason

	ps.metrics.Storer.Inc()

	chunkToPut, err := ps.validStamp(d.chunk)
	if err != nil {
		return fmt.Errorf("invalid stamp: %w", err)
	}

	err = ps.store.ReservePutter().Put(ctx, chunkToPut)
	if err != nil {
		return fmt.Errorf("reserve put: %w", err)
	}

	if d.soc != nil {
		ps.logger.Debug("handle gsoc", "peer_address", d.peer.Address, "chunk_address", d.chunk.Address(), "wrapped_chunk_address", d.soc.WrappedChunk().Address())
		ps.gsocHandler(d.soc)
	} else {
		safe.Go(ps.logger, "pushsync-unwrap-chunk", func() {
			ps.unwrap(chunkToPut)
		})
	}

	signature, err := ps.signer.Sign(chunkToPut.Address().Bytes())
	if err != nil {
		return fmt.Errorf("receipt signature: %w", err)
	}

	return d.reply(ctx, &pb.Receipt{Address: chunkToPut.Address().Bytes(), Signature: signature, Nonce: ps.nonce, StorageRadius: uint32(d.radius)})
}

// forward pushes the chunk to a closer peer and passes the receipt of that
// peer back. When no peer is closer, this node stores the chunk, but only
// within its AOR.
func (d *delivery) forward(ctx context.Context) error {
	ps := d.ps

	if d.peer.FullNode {
		closer, err := d.peer.Address.Closer(d.chunk.Address(), ps.address)
		if err != nil {
			return fmt.Errorf("closer: %w", err)
		}
		// peer is closer to the chunk than us, it tried to forward away.
		if closer {
			ps.metrics.FwdOut.Inc()
			return ErrFwdOut
		}
	}

	inflightKey, err := d.takeInflightKey()
	if err != nil {
		return err
	}
	if inflightKey != "" {
		defer ps.inflightChunks.del(inflightKey)
	}

	switch receipt, err := ps.pushAsForwarder(ctx, d.chunk, inflightKey); {
	case errors.Is(err, topology.ErrWantSelf):
		// Out-of-AOR chunks are unreachable via retrieval even when not
		// evicted; let the origin try the next peer instead.
		if !d.withinAOR() {
			ps.metrics.OutOfDepthStoring.Inc()
			return ErrOutOfDepthStoring
		}
		return d.store(ctx, "want self")
	case err == nil:
		ps.metrics.Forwarder.Inc()
		return d.reply(ctx, receipt)
	default:
		ps.metrics.Forwarder.Inc()
		return fmt.Errorf("handler: push to closest chunk %s: %w", d.chunk.Address(), err)
	}
}

// takeInflightKey takes the inflight key of the chunk. The caller must release
// the returned key, unless it is empty.
//
// A node that forwards the chunk holds its key until the handler and every
// forward it started are done; a copy that arrives meanwhile is rejected,
// which breaks forwarding loops. A node with no peer closer to the chunk
// will store it and never forward, so it cannot be in a loop and takes no
// key: a copy arriving by another route is stored as usual. ClosestPeer
// without filters or skipped peers is the widest search pushAsForwarder can
// make, so ErrWantSelf here means pushAsForwarder finds no peer either.
//
// The key is the identity address and the raw stamp, which are forwarded
// unchanged, so a looping copy matches, while different SOC payloads or
// the same chunk under another stamp do not.
func (d *delivery) takeInflightKey() (string, error) {
	ps := d.ps

	if _, err := ps.topologyDriver.ClosestPeer(d.chunk.Address(), ps.fullNode, topology.Select{}); errors.Is(err, topology.ErrWantSelf) {
		return "", nil
	}

	idAddress := d.chunk.Address()
	if d.soc != nil {
		var err error
		if idAddress, err = storage.IdentityAddress(d.chunk); err != nil {
			return "", fmt.Errorf("pushsync identity address: %w", err)
		}
	}

	key := idAddress.ByteString() + string(d.rawStamp)
	if ps.inflightChunks.add(key) {
		ps.metrics.InflightRejected.Inc()
		return "", ErrChunkInflight
	}
	return key, nil
}

// reply sends the receipt to the peer and debits it.
func (d *delivery) reply(ctx context.Context, receipt *pb.Receipt) error {
	debit, err := d.ps.accounting.PrepareDebit(ctx, d.peer.Address, d.price)
	if err != nil {
		return fmt.Errorf("prepare debit to peer %s before writeback: %w", d.peer.Address.String(), err)
	}
	defer debit.Cleanup()

	d.attemptedWrite = true

	if err := d.w.WriteMsgWithContext(ctx, receipt); err != nil {
		return fmt.Errorf("send receipt to peer %s: %w", d.peer.Address.String(), err)
	}

	return debit.Apply()
}

func (d *delivery) withinAOR() bool {
	return swarm.Proximity(d.ps.address.Bytes(), d.chunk.Address().Bytes()) >= d.radius
}

// endSpan ends the span of the handler with its result.
func (d *delivery) endSpan(span trace.Span, err error) {
	if err != nil {
		tracing.RecordError(span, err)
	} else {
		attrs := []attribute.KeyValue{attribute.Bool("swarm.operation.success", true)}
		if d.storeReason != "" {
			attrs = append(attrs,
				attribute.Bool("swarm.chunk.stored", true),
				attribute.String("swarm.chunk.store_reason", d.storeReason),
			)
		}
		span.SetAttributes(attrs...)
	}
	span.End()
}

// pushAsForwarder pushes a chunk of another node to a peer that is closer to
// the chunk, and returns the receipt of that peer. It does not check the
// receipt: the origin does.
//
// It ends at the first receipt or the first failed push, because retries are
// left to the origin. Once it reaches into the neighborhood of the chunk, it
// pushes to several peers there and ends at the first receipt, or after
// maxMultiplexForwards more failed pushes.
//
// It returns topology.ErrWantSelf when no peer is closer than this full node.
//
// A non-empty inflightKey must already be held by the caller; every push
// started here holds it too, so the key outlives the caller while pushes are
// running.
func (ps *PushSync) pushAsForwarder(ctx context.Context, ch swarm.Chunk, inflightKey string) (*pb.Receipt, error) {
	if !ps.stabilizer.IsStabilized() {
		return nil, ErrWarmup
	}

	ps.metrics.TotalRequests.Inc()

	run, err := ps.newPushRun(ctx, ch, 1)
	if err != nil {
		return nil, err
	}
	defer run.close()
	run.inflightKey = inflightKey

	for run.budget > 0 {
		select {
		case <-run.ctx.Done():
			return nil, ErrNoPush

		case <-run.retryC:
			// The radius can change between two attempts of one push.
			rad, err := ps.radius()
			if err != nil {
				return nil, fmt.Errorf("pushsync: storage radius: %w", err)
			}

			peer, err := ps.findPeer(ch.Address(), ps.fullNode, run.skipped())

			// ErrWantSelf can mean closer peers exist but are overdraft-skipped;
			// wait for refresh before falling back to self.
			if noPeer(err) && run.clearOverdrafts() {
				if err := run.awaitOverdraftRefresh(); err != nil {
					return nil, err
				}
				continue
			}

			switch {
			case err == nil:
				run.send(peer, rad)
			case run.inflight > 0:
				// wait for the result of the push in flight
				run.logSearchError(err)
			case !errors.Is(err, topology.ErrNotFound):
				return nil, err
			case ps.fullNode:
				return nil, topology.ErrWantSelf
			default:
				ps.logger.Debug("no peers left", "chunk_address", ch.Address(), "error", err)
				return nil, err
			}

		case result := <-run.results:
			run.received(result)
			if result.err == nil {
				return result.receipt, nil
			}
			run.failed(result.peer, result.err)
		}
	}

	return nil, ErrNoPush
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
