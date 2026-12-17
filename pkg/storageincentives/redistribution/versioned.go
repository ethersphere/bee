// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package redistribution

import (
	"github.com/ethersphere/bee/v2/pkg/contractversion"
)

// Contracts selects the redistribution contract to use for a round.
type Contracts interface {
	// ForRound returns the contract that is active for the whole of round.
	ForRound(round uint64) Contract
}

type single struct {
	c Contract
}

var _ Contracts = (*single)(nil)

// Single returns Contracts that selects c for every round.
func Single(c Contract) Contracts {
	return &single{c: c}
}

func (s *single) ForRound(uint64) Contract {
	return s.c
}

type versioned struct {
	s              *contractversion.Switch[Contract]
	blocksPerRound uint64
}

var _ Contracts = (*versioned)(nil)

// NewVersioned returns Contracts that selects the version active at the first
// block of a round. The selection depends only on the round, not on the current
// block, so a version changes only at a round boundary, even for calls made
// after the round they belong to has ended.
func NewVersioned(s *contractversion.Switch[Contract], blocksPerRound uint64) Contracts {
	return &versioned{s: s, blocksPerRound: blocksPerRound}
}

func (v *versioned) ForRound(round uint64) Contract {
	return v.s.Select(round * v.blocksPerRound)
}
