// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package redistribution_test

import (
	"context"
	"errors"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/contractversion"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
)

type backend struct {
	block uint64
	err   error
}

func (b *backend) BlockNumber(context.Context) (uint64, error) { return b.block, b.err }

type fake struct {
	redistribution.Contract
	calls int
}

func (f *fake) IsWinner(context.Context) (bool, error) {
	f.calls++
	return true, nil
}

func (f *fake) Commit(context.Context, []byte, uint64) (common.Hash, error) {
	f.calls++
	return common.Hash{}, nil
}

func setup(t *testing.T, b *backend) (redistribution.Contract, *fake, *fake) {
	t.Helper()
	v0, v1 := &fake{}, &fake{}
	s, err := contractversion.New[redistribution.Contract](log.Noop, "redistribution", b, []contractversion.Version[redistribution.Contract]{
		{FromBlock: 0, Impl: v0}, {FromBlock: 152, Impl: v1},
	})
	if err != nil {
		t.Fatal(err)
	}
	return redistribution.NewVersioned(s, 152), v0, v1
}

func TestVersionedForwardsToActive(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		block  uint64
		v0, v1 int
	}{{151, 2, 0}, {152, 0, 2}} {
		c, v0, v1 := setup(t, &backend{block: tc.block})
		if _, err := c.IsWinner(context.Background()); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Commit(context.Background(), nil, 1); err != nil {
			t.Fatal(err)
		}
		if v0.calls != tc.v0 || v1.calls != tc.v1 {
			t.Fatalf("block %d: got v0=%d v1=%d", tc.block, v0.calls, v1.calls)
		}
	}
}

func TestVersionedBackendError(t *testing.T) {
	t.Parallel()
	want := errors.New("boom")
	c, _, _ := setup(t, &backend{err: want})
	if _, err := c.IsWinner(context.Background()); !errors.Is(err, want) {
		t.Fatalf("got %v", err)
	}
}

// TestVersionedPinsRound checks that a call made for a round reaches the
// version of that round, even when the current block is already in another
// round, so versions change only at round boundaries.
func TestVersionedPinsRound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		block  uint64
		round  uint64
		v0, v1 int
	}{
		{name: "late call for last old round", block: 152, round: 0, v0: 2},
		{name: "first new round", block: 152, round: 1, v1: 2},
		{name: "early call for first new round", block: 151, round: 1, v1: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, v0, v1 := setup(t, &backend{block: tc.block})
			ctx := redistribution.WithRound(context.Background(), tc.round)
			if _, err := c.IsWinner(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := c.Commit(ctx, nil, tc.round); err != nil {
				t.Fatal(err)
			}
			if v0.calls != tc.v0 || v1.calls != tc.v1 {
				t.Fatalf("got v0=%d v1=%d, want v0=%d v1=%d", v0.calls, v1.calls, tc.v0, tc.v1)
			}
		})
	}
}
