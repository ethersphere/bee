// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pushsync

import (
	"context"
	"fmt"
	"time"

	"github.com/ethersphere/bee/v2/pkg/cac"
	"github.com/ethersphere/bee/v2/pkg/p2p"
	"github.com/ethersphere/bee/v2/pkg/p2p/protobuf"
	"github.com/ethersphere/bee/v2/pkg/postage"
	"github.com/ethersphere/bee/v2/pkg/pushsync/pb"
	"github.com/ethersphere/bee/v2/pkg/safe"
	"github.com/ethersphere/bee/v2/pkg/soc"
	"github.com/ethersphere/bee/v2/pkg/swarm"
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
