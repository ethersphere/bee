// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package redistribution_test

import (
	"context"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/contractversion"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
)

type backend struct {
	block uint64
}

func (b *backend) BlockNumber(context.Context) (uint64, error) { return b.block, nil }

type fake struct {
	redistribution.Contract
	name string
}

// TestVersionedForRound checks that the version is selected by round alone,
// whatever the current block, so versions change only at round boundaries.
func TestVersionedForRound(t *testing.T) {
	t.Parallel()

	v0, v1 := &fake{name: "v0"}, &fake{name: "v1"}
	// the current block is in round 1, it must not affect the selection
	s, err := contractversion.New[redistribution.Contract](log.Noop, "redistribution", &backend{block: 152}, []contractversion.Version[redistribution.Contract]{
		{FromBlock: 0, Impl: v0}, {FromBlock: 152, Impl: v1},
	})
	if err != nil {
		t.Fatal(err)
	}
	c := redistribution.NewVersioned(s, 152)

	for _, tc := range []struct {
		round uint64
		want  *fake
	}{{0, v0}, {1, v1}, {2, v1}, {0, v0}} {
		if got := c.ForRound(tc.round); got != tc.want {
			t.Errorf("round %d: got %v, want %s", tc.round, got, tc.want.name)
		}
	}
}

func TestSingleForRound(t *testing.T) {
	t.Parallel()

	f := &fake{name: "only"}
	c := redistribution.Single(f)
	for _, round := range []uint64{0, 1, 81017} {
		if got := c.ForRound(round); got != f {
			t.Errorf("round %d: got %v, want %s", round, got, f.name)
		}
	}
}
