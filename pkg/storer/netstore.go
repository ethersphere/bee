// Copyright 2023 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storer

import (
	"context"
	"errors"
	"time"

	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/pusher"
	"github.com/ethersphere/bee/v2/pkg/pushsync"
	"github.com/ethersphere/bee/v2/pkg/safe"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/topology"
	"github.com/ethersphere/bee/v2/pkg/tracing"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sync/errgroup"
)

// directUploadRetryDelay is the time a direct upload waits for peers before
// it submits the chunk to the pusher again.
const directUploadRetryDelay = 5 * time.Second

// inFlightRetryDelay is the time DirectUploadChunk waits before it submits a
// chunk again that the pusher skipped because the same chunk was already
// being pushed.
const inFlightRetryDelay = 250 * time.Millisecond

// DirectUpload is the implementation of the NetStore.DirectUpload method.
func (db *DB) DirectUpload() PutterSession {
	// egCtx will allow early exit of Put operations if we have
	// already encountered error.
	eg, egCtx := errgroup.WithContext(context.Background())

	return &putterSession{
		Putter: putterWithMetrics{
			storage.PutterFunc(func(ctx context.Context, ch swarm.Chunk) error {
				db.directUploadLimiter <- struct{}{}
				eg.Go(safe.RunFunc(db.logger, "storer-netstore-direct-upload", func() (err error) {
					defer func() { <-db.directUploadLimiter }()

					span, logger, ctx := db.tracer.FollowSpanFromContext(ctx, "put-direct-upload", db.logger)
					span.SetAttributes(attribute.String("swarm.chunk.address", ch.Address().String()))
					defer func() {
						if err != nil {
							tracing.RecordError(span, err)
						}
						span.End()
					}()

					_, err = db.pushDirect(ctx, egCtx, logger, span, ch, true)
					return err
				}))
				return nil
			}),
			db.metrics,
			"netstore",
		},
		done:    func(swarm.Address) error { return eg.Wait() },
		cleanup: func() error { _ = eg.Wait(); return nil },
	}
}

// DirectUploadResult is the outcome of a direct upload of one chunk.
type DirectUploadResult struct {
	// Receipt is the receipt of the storer that took the chunk. It is nil
	// when the node kept the chunk itself (Stored).
	Receipt *pushsync.Receipt
	// Stored is true when the node is the closest node to the chunk and put
	// it in its own reserve instead of pushing it.
	Stored bool
}

// DirectUploadChunk pushes one chunk to the network, like a DirectUpload
// session, and returns the result of the push: the storer's receipt, or that
// the node kept the chunk itself. It returns only when the push is over.
//
// A DirectUpload session counts a chunk the pusher skips because the same
// chunk is already being pushed as done. DirectUploadChunk reports a result
// of its own push instead: it waits and submits the chunk again until the
// pusher takes it.
//
// Unlike a DirectUpload session, it does not wait for peers: when the node
// has none to push to, it returns topology.ErrNotFound, so the caller decides
// whether and when to try again.
//
// Its calls and their duration, the whole push, are in the netstore metrics
// as method DirectUploadChunk.
func (db *DB) DirectUploadChunk(ctx context.Context, ch swarm.Chunk) (_ DirectUploadResult, err error) {
	dur := captureDuration(time.Now())
	defer func() {
		db.metrics.MethodCallsDuration.WithLabelValues("netstore", "DirectUploadChunk").Observe(dur())
		status := "success"
		if err != nil {
			status = "failure"
		}
		db.metrics.MethodCalls.WithLabelValues("netstore", "DirectUploadChunk", status).Inc()
	}()

	select {
	case db.directUploadLimiter <- struct{}{}:
	case <-ctx.Done():
		return DirectUploadResult{}, ctx.Err()
	case <-db.quit:
		return DirectUploadResult{}, ErrDBQuit
	}
	defer func() { <-db.directUploadLimiter }()

	span, logger, ctx := db.tracer.FollowSpanFromContext(ctx, "put-direct-upload", db.logger)
	defer span.End()
	span.SetAttributes(attribute.String("swarm.chunk.address", ch.Address().String()))
	for {
		op, err := db.pushDirect(ctx, context.Background(), logger, span, ch, false)
		if err != nil {
			tracing.RecordError(span, err)
			return DirectUploadResult{}, err
		}
		if !op.InFlight {
			return DirectUploadResult{Receipt: op.Receipt, Stored: op.Stored}, nil
		}
		logger.Debug("direct upload: chunk already being pushed, retrying", "chunk", ch.Address())
		select {
		case <-time.After(inFlightRetryDelay):
		case <-ctx.Done():
			tracing.RecordError(span, ctx.Err())
			return DirectUploadResult{}, ctx.Err()
		case <-db.quit:
			return DirectUploadResult{}, ErrDBQuit
		}
	}
}

// pushDirect hands ch to the pusher and waits for the result. It submits the
// chunk again after a shallow receipt and, with waitForPeers, after a delay
// while no peer is available; without it, no peer is topology.ErrNotFound.
// It returns the last operation, which carries the push result. Both ctx and
// stop end the wait.
func (db *DB) pushDirect(ctx, stop context.Context, logger log.Logger, span trace.Span, ch swarm.Chunk, waitForPeers bool) (*pusher.Op, error) {
	for {
		op := &pusher.Op{Chunk: ch, Err: make(chan error, 1), Direct: true, Span: span}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-stop.Done():
			return nil, stop.Err()
		case <-db.quit:
			return nil, ErrDBQuit
		case db.pusherFeed <- op:
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-stop.Done():
				return nil, stop.Err()
			case <-db.quit:
				return nil, ErrDBQuit
			case err := <-op.Err:
				switch {
				case errors.Is(err, pushsync.ErrShallowReceipt):
					logger.Debug("direct upload: shallow receipt received, retrying", "chunk", ch.Address())
				case errors.Is(err, topology.ErrNotFound) && !waitForPeers:
					return nil, err
				case errors.Is(err, topology.ErrNotFound):
					logger.Debug("direct upload: no peers available, retrying", "chunk", ch.Address())
					// wait for peers instead of resubmitting in a tight loop
					select {
					case <-time.After(directUploadRetryDelay):
					case <-ctx.Done():
						return nil, ctx.Err()
					case <-stop.Done():
						return nil, stop.Err()
					case <-db.quit:
						return nil, ErrDBQuit
					}
				case err != nil:
					return nil, err
				default:
					return op, nil
				}
			}
		}
	}
}

// Download is the implementation of the NetStore.Download method.
func (db *DB) Download(cache bool) storage.Getter {
	return getterWithMetrics{
		storage.GetterFunc(func(ctx context.Context, address swarm.Address) (ch swarm.Chunk, err error) {
			span, logger, ctx := db.tracer.StartSpanFromContext(ctx, "get-chunk", db.logger)
			span.SetAttributes(attribute.String("swarm.chunk.address", address.String()))
			defer func() {
				if err != nil {
					tracing.RecordError(span, err)
				} else {
					span.SetAttributes(attribute.Bool("swarm.operation.success", true))
				}
				span.End()
			}()

			ch, err = db.Lookup().Get(ctx, address)
			switch {
			case err == nil:
				span.AddEvent("chunk found locally")
				return ch, nil
			case errors.Is(err, storage.ErrNotFound):
				span.AddEvent("retrieve chunk from network")
				if db.retrieval != nil {
					// if chunk is not found locally, retrieve it from the network
					ch, err = db.retrieval.RetrieveChunk(ctx, address, swarm.ZeroAddress)
					if err == nil && cache {
						select {
						case <-ctx.Done():
						case <-db.quit:
						case db.cacheLimiter.sem <- struct{}{}:
							db.cacheLimiter.wg.Add(1)
							go func() {
								defer func() {
									<-db.cacheLimiter.sem
									db.cacheLimiter.wg.Done()
								}()

								err := db.Cache().Put(db.cacheLimiter.ctx, ch)
								if err != nil {
									logger.Debug("putting chunk to cache failed", "error", err, "chunk_address", ch.Address())
								}
							}()
						}
					}
				}
			}
			if err != nil {
				return nil, err
			}
			return ch, nil
		}),
		db.metrics,
		"netstore",
	}
}

// PusherFeed is the implementation of the NetStore.PusherFeed method.
func (db *DB) PusherFeed() <-chan *pusher.Op {
	return db.pusherFeed
}
