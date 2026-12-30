// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pushsync

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/pushsync/pb"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/topology"
)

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

// pushAsOrigin pushes a chunk of this node into the network and returns a valid
// receipt: one of a storer within the neighborhood of the chunk.
//
// It goes on after errors and shallow receipts, until its budget of
// maxPushErrors failed pushes (plus maxMultiplexForwards within the
// neighborhood) is spent. It also starts another push every preemptiveInterval
// while the others are slow. The first-hop memory picks the peers.
//
// An origin does not store the chunk first, so that the chunk always goes into
// the network. It returns topology.ErrWantSelf, which tells the caller to store
// the chunk, only when no peer is left and the chunk is within its own AOR.
// Without a valid receipt it returns the best shallow one with
// ErrShallowReceipt.
func (ps *PushSync) pushAsOrigin(ctx context.Context, ch swarm.Chunk) (*pb.Receipt, error) {
	if !ps.stabilizer.IsStabilized() {
		return nil, ErrWarmup
	}

	ps.metrics.TotalRequests.Inc()

	run, err := ps.newOriginRun(ctx, ch)
	if err != nil {
		return nil, err
	}
	defer run.close()

	ticker := time.NewTicker(preemptiveInterval)
	defer ticker.Stop()

	var (
		hops             = ps.newOriginPush(ch.Address())
		shallowReceipt   *pb.Receipt // the one with the highest PO
		shallowReceiptPO uint8
	)

	// An origin whose budget is spent still waits for the pushes in flight:
	// they run on their own timeout and are paid for when their receipt
	// arrives, so dropping their result would waste a valid receipt.
	for run.budget > 0 || run.pending > 0 {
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
			peer, err := hops.next(rad, skipped)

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
			case shallowReceipt != nil:
				// prefer a shallow peer over self-store when one exists
				return shallowReceipt, ErrShallowReceipt
			default:
				return nil, ps.originNoPeersLeft(ch.Address(), rad, len(skipped) > 0, err)
			}

		case result := <-run.results:
			run.received(result)

			// The receipt is checked and recorded at the same radius.
			rad, err := ps.radius()
			if err != nil {
				return nil, fmt.Errorf("pushsync: storage radius: %w", err)
			}

			err = result.err
			if err == nil {
				var po uint8
				po, err = ps.checkReceipt(result.receipt, result.peer, rad)
				if errors.Is(err, ErrShallowReceipt) && (shallowReceipt == nil || po > shallowReceiptPO) {
					shallowReceipt, shallowReceiptPO = result.receipt, po
				}
			}

			hops.record(rad, result.peer, err)
			if err == nil {
				return result.receipt, nil
			}
			run.failed(result.peer, err)
		}
	}

	if shallowReceipt != nil {
		return shallowReceipt, ErrShallowReceipt
	}
	return nil, ErrNoPush
}

// originNoPeersLeft returns the error of an origin that has no peer left for
// its chunk, no push in flight and no receipt. err is the error of the search
// for a peer.
func (ps *PushSync) originNoPeersLeft(chunk swarm.Address, rad uint8, triedPeers bool, err error) error {
	if ps.fullNode {
		// An origin stores the chunk itself only within its AOR;
		// outside of it the chunk would be as good as lost.
		if swarm.Proximity(ps.address.Bytes(), chunk.Bytes()) >= rad {
			return topology.ErrWantSelf
		}
		// Peers were tried and none of them took the chunk, or they are all
		// skipped for now: retrying right away cannot succeed, unlike the case
		// of a node that has no peers at all.
		if triedPeers {
			ps.metrics.OriginNoPeersLeft.Inc()
			return ErrOutOfDepthStoring
		}
	}
	ps.logger.Debug("no peers left", "chunk_address", chunk, "error", err)
	return err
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
