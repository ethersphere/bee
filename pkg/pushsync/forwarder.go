// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pushsync

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/ethersphere/bee/v2/pkg/pushsync/pb"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/topology"
)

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
// which breaks forwarding loops. A node with no peer closer to the chunk will
// not forward it (storing it within its AOR or refusing it outside), so it
// cannot be in a loop and takes no key: a copy arriving by another route is
// handled as usual. ClosestPeer without filters or skipped peers is the widest
// search pushAsForwarder can make, so ErrWantSelf here means pushAsForwarder
// finds no peer either.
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

	run, err := ps.newForwardRun(ctx, ch, inflightKey)
	if err != nil {
		return nil, err
	}
	defer run.close()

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
			refreshed, refreshErr := run.refreshOverdrafts(err)
			if refreshErr != nil {
				return nil, refreshErr
			}
			if refreshed {
				continue
			}

			switch {
			case err == nil:
				run.send(peer, rad)
			case run.pending > 0:
				// wait for the result of the push in flight
				if !errors.Is(err, topology.ErrNotFound) {
					ps.logger.Debug("next peer", "chunk_address", ch.Address(), "error", err)
				}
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
