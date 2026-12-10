// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package redistribution

import (
	"context"
	"fmt"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/contractversion"
)

type versioned struct {
	s              *contractversion.Switch[Contract]
	blocksPerRound uint64
}

var _ Contract = (*versioned)(nil)

type roundKey struct{}

// WithRound returns a context that makes a versioned Contract use the version
// active at the first block of round, regardless of the current block. Callers
// acting on behalf of a round set it so that a call made late, after the next
// round has started, still reaches the contract of the round it belongs to.
func WithRound(ctx context.Context, round uint64) context.Context {
	return context.WithValue(ctx, roundKey{}, round)
}

// NewVersioned returns a Contract that forwards every call to the version
// active at the first block of the round set with WithRound, or, without a
// round, at the current block height. Version boundaries must be multiples of
// blocksPerRound, so that a version only changes at a round boundary.
func NewVersioned(s *contractversion.Switch[Contract], blocksPerRound uint64) Contract {
	return &versioned{s: s, blocksPerRound: blocksPerRound}
}

func (v *versioned) active(ctx context.Context) (Contract, error) {
	if round, ok := ctx.Value(roundKey{}).(uint64); ok {
		return v.s.Select(round * v.blocksPerRound), nil
	}
	c, err := v.s.Active(ctx)
	if err != nil {
		return nil, fmt.Errorf("active redistribution contract: %w", err)
	}
	return c, nil
}

func (v *versioned) ReserveSalt(ctx context.Context) ([]byte, error) {
	c, err := v.active(ctx)
	if err != nil {
		return nil, err
	}
	return c.ReserveSalt(ctx)
}

func (v *versioned) IsPlaying(ctx context.Context, depth uint8) (bool, error) {
	c, err := v.active(ctx)
	if err != nil {
		return false, err
	}
	return c.IsPlaying(ctx, depth)
}

func (v *versioned) IsWinner(ctx context.Context) (bool, error) {
	c, err := v.active(ctx)
	if err != nil {
		return false, err
	}
	return c.IsWinner(ctx)
}

func (v *versioned) Claim(ctx context.Context, proofs ChunkInclusionProofs) (common.Hash, error) {
	c, err := v.active(ctx)
	if err != nil {
		return common.Hash{}, err
	}
	return c.Claim(ctx, proofs)
}

func (v *versioned) Commit(ctx context.Context, obfusHash []byte, round uint64) (common.Hash, error) {
	c, err := v.active(ctx)
	if err != nil {
		return common.Hash{}, err
	}
	return c.Commit(ctx, obfusHash, round)
}

func (v *versioned) Reveal(ctx context.Context, storageDepth uint8, reserveCommitmentHash []byte, RandomNonce []byte) (common.Hash, error) {
	c, err := v.active(ctx)
	if err != nil {
		return common.Hash{}, err
	}
	return c.Reveal(ctx, storageDepth, reserveCommitmentHash, RandomNonce)
}
