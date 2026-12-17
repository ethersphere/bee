// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/ethersphere/bee/v2/pkg/cac"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/postage"
	"github.com/ethersphere/bee/v2/pkg/pusher"
	"github.com/ethersphere/bee/v2/pkg/pushsync"
	"github.com/ethersphere/bee/v2/pkg/soc"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/storer"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/topology"
	"resenje.org/singleflight"
)

// RPCService is the node's in-process service for programs that embed it,
// such as the envelope. They receive it through Bee.RPCService after the node
// has started and call it directly, without going over the HTTP API.
//
// The chunk methods follow the Chunk RPC SWIP: Get and Put, an upload
// receipt, and errors that carry a ChunkErrorCode.
type RPCService interface {
	// Get returns the chunk with the given address, from the local store or,
	// if it isn't there, from the network. A chunk fetched from the network
	// is kept in the local cache, as bee does by default. The SWIP leaves
	// caching control for later.
	Get(ctx context.Context, addr swarm.Address) (swarm.Chunk, error)

	// Put pushes a chunk that the caller has already stamped. data is
	// the chunk data (span and payload for a CAC; id, signature, span and
	// payload for a SOC) and must be valid for addr. stamp is the serialized
	// postage stamp, which must be valid for addr and a batch the node knows.
	// It returns once a storer within its storage radius has taken the chunk.
	// It does not wait for peers or for the postage sync: with no peer to
	// push to, or a batch the node may not have synced yet, it fails with
	// ChunkErrorUnavailable, and the caller may retry later.
	Put(ctx context.Context, addr swarm.Address, data, stamp []byte) (*UploadReceipt, error)
}

// UploadReceipt is the proof that a storer took custody of an uploaded chunk.
type UploadReceipt struct {
	// Address is the address of the chunk.
	Address swarm.Address
	// Storer is the overlay address of the storer, recovered from Signature.
	Storer swarm.Address
	// Signature is the storer's signature over Address.
	Signature []byte
	// Nonce is the storer's overlay nonce.
	Nonce []byte
	// StorageRadius is the storage radius the storer reported.
	StorageRadius uint8
}

// ChunkErrorCode classifies a failed chunk operation, as in the SWIP. The
// values are the SWIP's proto numbers.
type ChunkErrorCode int

const (
	// ChunkErrorNotFound means the responsible peers were asked and none had
	// the chunk. The caller may retry later.
	ChunkErrorNotFound ChunkErrorCode = iota + 1
	// ChunkErrorUnavailable means no usable peer, or postage not yet synced.
	// The caller may retry later.
	ChunkErrorUnavailable
	// ChunkErrorInvalid means a bad address, data or stamp, or an unusable
	// batch. The caller must not retry unchanged.
	ChunkErrorInvalid
	// ChunkErrorBusy means the node is over capacity. The caller may retry
	// with back-off. The node does not answer it yet.
	ChunkErrorBusy
	// ChunkErrorInternal is anything else, timeouts included. The caller may
	// retry.
	ChunkErrorInternal
)

func (c ChunkErrorCode) String() string {
	switch c {
	case ChunkErrorNotFound:
		return "not found"
	case ChunkErrorUnavailable:
		return "unavailable"
	case ChunkErrorInvalid:
		return "invalid"
	case ChunkErrorBusy:
		return "busy"
	default:
		return "internal"
	}
}

// ChunkError is the error of a failed chunk operation. Err is the cause; it
// stays reachable through errors.Is and errors.As.
type ChunkError struct {
	Address swarm.Address
	Code    ChunkErrorCode
	Err     error
}

func (e *ChunkError) Error() string {
	return fmt.Sprintf("chunk %s: %s: %v", e.Address, e.Code, e.Err)
}

func (e *ChunkError) Unwrap() error { return e.Err }

var (
	// ErrChunkInvalidAddress is the cause of an invalid chunk address.
	ErrChunkInvalidAddress = errors.New("rpc: invalid chunk address")
	// ErrChunkInvalidData is the cause of chunk data that is not a valid CAC
	// or SOC for the address.
	ErrChunkInvalidData = errors.New("rpc: invalid chunk data")
	// ErrChunkNotPushed is the cause of an upload that the pusher ended
	// without a receipt and without storing the chunk.
	ErrChunkNotPushed = errors.New("rpc: chunk not pushed")
	// ErrPostageNotSynced is the cause of an upload whose batch the node
	// doesn't know, or thinks too new, while its postage sync is still
	// running: the batch may be real and usable once the sync is over.
	ErrPostageNotSynced = errors.New("rpc: postage not synced")
)

// rpcGetter returns the chunk getter to use, with or without caching.
type rpcGetter func(cache bool) storage.Getter

// rpcPusher pushes a stamped chunk to the network and reports the result.
type rpcPusher interface {
	DirectUploadChunk(ctx context.Context, ch swarm.Chunk) (storer.DirectUploadResult, error)
}

// rpcBatches looks up the batches the node knows, and the chain state they
// are checked against.
type rpcBatches interface {
	Get(id []byte) (*postage.Batch, error)
	GetChainState() *postage.ChainState
}

// rpcSelf is what the service needs of the node to sign a receipt for a
// chunk the node stores itself, in the same form pushsync storers use.
type rpcSelf struct {
	signer    crypto.Signer
	nonce     []byte
	networkID uint64
	radius    func() uint8
}

type rpcService struct {
	download rpcGetter
	pusher   rpcPusher
	batches  rpcBatches
	self     rpcSelf
	// synced reports whether the node's postage sync is over, as
	// Stamping.SyncStatus; nil means it is.
	synced func() (bool, error)

	// pushes lets concurrent Puts of the same chunk with the same batch, as
	// an upload with repeated content makes, share one push and its result.
	// Their stamps may differ only in the timestamp: bee's stamper reuses a
	// chunk's index and stamps it again with the time.
	pushes singleflight.Group[string, storer.DirectUploadResult]
}

var _ RPCService = (*rpcService)(nil)

func newRPCService(download rpcGetter, pusher rpcPusher, batches rpcBatches, self rpcSelf, synced func() (bool, error)) *rpcService {
	return &rpcService{download: download, pusher: pusher, batches: batches, self: self, synced: synced}
}

// syncing reports whether the node's postage sync is still running, or
// failed, so its batch store may still miss batches.
func (r *rpcService) syncing() bool {
	if r.synced == nil {
		return false
	}
	done, err := r.synced()
	return !done || err != nil
}

func (r *rpcService) Get(ctx context.Context, addr swarm.Address) (swarm.Chunk, error) {
	if !addr.IsValidNonEmpty() {
		return nil, &ChunkError{Address: addr, Code: ChunkErrorInvalid, Err: ErrChunkInvalidAddress}
	}
	ch, err := r.download(true).Get(ctx, addr)
	if err != nil {
		return nil, &ChunkError{Address: addr, Code: retrieveErrorCode(err), Err: err}
	}
	return ch, nil
}

func (r *rpcService) Put(ctx context.Context, addr swarm.Address, data, stampBytes []byte) (*UploadReceipt, error) {
	invalid := func(err error) error {
		return &ChunkError{Address: addr, Code: ChunkErrorInvalid, Err: err}
	}
	// A batch the node doesn't know or thinks too new may be real while the
	// postage sync runs: the caller may retry once it is over.
	unknownBatch := func(err error) error {
		if r.syncing() {
			return &ChunkError{Address: addr, Code: ChunkErrorUnavailable, Err: fmt.Errorf("%w: %w", ErrPostageNotSynced, err)}
		}
		return invalid(err)
	}
	if !addr.IsValidNonEmpty() {
		return nil, invalid(ErrChunkInvalidAddress)
	}
	ch, err := chunkFor(addr, data)
	if err != nil {
		return nil, invalid(err)
	}

	stamp := new(postage.Stamp)
	if err := stamp.UnmarshalBinary(stampBytes); err != nil {
		return nil, invalid(fmt.Errorf("unmarshal stamp: %w", err))
	}
	batch, err := r.batches.Get(stamp.BatchID())
	if err != nil {
		// A node without a chain backend knows no batches at all, and never
		// syncs any.
		if errors.Is(err, postage.ErrChainDisabled) {
			return nil, invalid(fmt.Errorf("get batch: %w", err))
		}
		if errors.Is(err, storage.ErrNotFound) {
			return nil, unknownBatch(fmt.Errorf("get batch: %w", err))
		}
		return nil, &ChunkError{Address: addr, Code: ChunkErrorInternal, Err: fmt.Errorf("get batch: %w", err)}
	}
	// Only a batch bee would stamp with itself: one the network has had time
	// to see, and not expired (the batch store evicts it soon).
	cs := r.batches.GetChainState()
	if !postage.BatchUsable(cs, batch.Start) {
		return nil, unknownBatch(fmt.Errorf("batch too new: %w", postage.ErrNotUsable))
	}
	if cs.TotalAmount != nil && batch.Value.Cmp(cs.TotalAmount) <= 0 {
		return nil, invalid(fmt.Errorf("batch expired: %w", postage.ErrNotUsable))
	}
	// The signer first, as bee's POST /chunks checks it, then the bucket and
	// index too, so a stamp the network would reject is not pushed.
	signer, err := postage.RecoverBatchOwner(addr, stamp)
	if err != nil {
		return nil, invalid(fmt.Errorf("stamp: %w", err))
	}
	if !bytes.Equal(signer, batch.Owner) {
		return nil, invalid(fmt.Errorf("stamp: %w", postage.ErrOwnerMismatch))
	}
	if err := stamp.Valid(addr, batch.Owner, batch.Depth, batch.BucketDepth, batch.Immutable); err != nil {
		return nil, invalid(fmt.Errorf("stamp: %w", err))
	}

	key := string(addr.Bytes()) + string(stamp.BatchID())
	res, _, err := r.pushes.Do(ctx, key, func(ctx context.Context) (storer.DirectUploadResult, error) {
		return r.pusher.DirectUploadChunk(ctx, ch.WithStamp(stamp))
	})
	if err != nil {
		return nil, &ChunkError{Address: addr, Code: uploadErrorCode(err), Err: err}
	}
	switch {
	case res.Receipt != nil:
		receipt, err := r.receipt(res.Receipt)
		if err != nil {
			return nil, &ChunkError{Address: addr, Code: ChunkErrorInternal, Err: err}
		}
		return receipt, nil
	case res.Stored:
		receipt, err := r.selfReceipt(addr)
		if err != nil {
			return nil, &ChunkError{Address: addr, Code: ChunkErrorInternal, Err: err}
		}
		return receipt, nil
	default:
		// The pusher skips a chunk whose batch has gone since the check
		// above, and reports no error: the stamp is no longer valid, as if
		// the batch had been unknown from the start.
		if _, err := r.batches.Get(stamp.BatchID()); errors.Is(err, storage.ErrNotFound) {
			return nil, invalid(fmt.Errorf("%w: batch gone before the push: %w", ErrChunkNotPushed, err))
		}
		return nil, &ChunkError{Address: addr, Code: ChunkErrorInternal, Err: ErrChunkNotPushed}
	}
}

// chunkFor returns the chunk with data at addr: a CAC if data hashes to addr,
// otherwise a valid SOC at addr.
func chunkFor(addr swarm.Address, data []byte) (swarm.Chunk, error) {
	if len(data) < swarm.SpanSize || len(data) > swarm.SocMaxChunkSize {
		return nil, ErrChunkInvalidData
	}
	if ch, err := cac.NewWithDataSpan(data); err == nil && ch.Address().Equal(addr) {
		return ch, nil
	}
	ch := swarm.NewChunk(addr, data)
	if !soc.Valid(ch) {
		return nil, ErrChunkInvalidData
	}
	return ch, nil
}

// receipt turns a storer's receipt into an UploadReceipt, recovering the
// storer's overlay from the signature.
func (r *rpcService) receipt(rc *pushsync.Receipt) (*UploadReceipt, error) {
	pub, err := crypto.Recover(rc.Signature, rc.Address.Bytes())
	if err != nil {
		return nil, fmt.Errorf("recover receipt signer: %w", err)
	}
	storerAddr, err := crypto.NewOverlayAddress(*pub, r.self.networkID, rc.Nonce)
	if err != nil {
		return nil, fmt.Errorf("receipt storer overlay: %w", err)
	}
	return &UploadReceipt{
		Address:       rc.Address,
		Storer:        storerAddr,
		Signature:     rc.Signature,
		Nonce:         rc.Nonce,
		StorageRadius: rc.StorageRadius,
	}, nil
}

// check returns an error unless the node's signer, network ID and nonce
// give overlay, the node's own overlay. A receipt the node signs for itself
// would otherwise name another storer, and fail the caller's check.
func (s rpcSelf) check(overlay swarm.Address) error {
	pub, err := s.signer.PublicKey()
	if err != nil {
		return fmt.Errorf("rpc: signer public key: %w", err)
	}
	addr, err := crypto.NewOverlayAddress(*pub, s.networkID, s.nonce)
	if err != nil {
		return fmt.Errorf("rpc: receipt overlay: %w", err)
	}
	if !addr.Equal(overlay) {
		return fmt.Errorf("rpc: receipts would name overlay %s, not the node's %s", addr, overlay)
	}
	return nil
}

// selfReceipt signs a receipt for a chunk the node stored itself, as a
// pushsync storer signs one, so callers verify both the same way.
func (r *rpcService) selfReceipt(addr swarm.Address) (*UploadReceipt, error) {
	sig, err := r.self.signer.Sign(addr.Bytes())
	if err != nil {
		return nil, fmt.Errorf("sign receipt: %w", err)
	}
	return r.receipt(&pushsync.Receipt{
		Address:       addr,
		Signature:     sig,
		Nonce:         r.self.nonce,
		StorageRadius: r.self.radius(),
	})
}

// retrieveErrorCode maps a retrieval error to its SWIP code. NOT_FOUND and
// UNAVAILABLE follow bee's GET /chunks: 404 and 503.
func retrieveErrorCode(err error) ChunkErrorCode {
	switch {
	case errors.Is(err, storage.ErrNotFound):
		return ChunkErrorNotFound
	case errors.Is(err, topology.ErrNotFound):
		return ChunkErrorUnavailable
	default:
		return ChunkErrorInternal
	}
}

// uploadErrorCode maps a push error to its SWIP code.
func uploadErrorCode(err error) ChunkErrorCode {
	switch {
	case errors.Is(err, postage.ErrNotUsable), errors.Is(err, postage.ErrNotFound):
		return ChunkErrorInvalid
	case errors.Is(err, pusher.ErrCouldNotSync), errors.Is(err, topology.ErrNotFound):
		return ChunkErrorUnavailable
	default:
		return ChunkErrorInternal
	}
}
