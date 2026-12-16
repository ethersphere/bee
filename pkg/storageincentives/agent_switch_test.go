// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives_test

import (
	"context"
	"math/big"
	"testing"
	"testing/synctest"

	"github.com/ethersphere/bee/v2/pkg/contractversion"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/util/testutil"
)

// staticBlock is a block source for the version switch that does not advance,
// so it does not interfere with the agent's backend.
type staticBlock struct{}

func (staticBlock) BlockNumber(context.Context) (uint64, error) { return 0, nil }

// TestAgentContractSwitch checks that at a contract version switch the sample
// for the first round on the new contract is taken from the new contract, so
// selection, anchor, commit and reveal of that round all use the same contract.
//
// Rounds have 9 blocks, the new contract is active from round 3 (block 27).
// The agent runs from round 1 until block 36 (start of round 4):
//   - claim of round 1 samples for round 2   -> old contract
//   - commit and reveal of round 2           -> old contract
//   - claim of round 2 samples for round 3   -> new contract (the switch)
//   - commit and reveal of round 3           -> new contract
//   - claim of round 3 samples for round 4   -> new contract
func TestAgentContractSwitch(t *testing.T) {
	t.Parallel()

	const (
		blocksPerRound = uint64(9)
		blocksPerPhase = uint64(3)
		switchRound    = uint64(3)
		radius         = uint8(8)
	)

	synctest.Test(t, func(t *testing.T) {
		wait := make(chan struct{}, 1)
		backend := &mockchainBackend{
			limit:         (switchRound + 1) * blocksPerRound,
			limitCallback: func() { wait <- struct{}{} },
			incrementBy:   1,
			block:         blocksPerRound,
			balance:       big.NewInt(4_000_000_000),
		}

		oldContract := &mockContract{t: t, expectedRadius: radius}
		newContract := &mockContract{t: t, expectedRadius: radius}

		sw, err := contractversion.New[redistribution.Contract](log.Noop, "redistribution", staticBlock{}, []contractversion.Version[redistribution.Contract]{
			{FromBlock: 0, Impl: oldContract},
			{FromBlock: switchRound * blocksPerRound, Impl: newContract},
		})
		if err != nil {
			t.Fatal(err)
		}

		service, err := createServiceWithContracts(t, swarm.RandAddress(t), backend, redistribution.NewVersioned(sw, blocksPerRound), blocksPerRound, blocksPerPhase, radius, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		testutil.CleanupCloser(t, service)

		<-wait
		synctest.Wait()

		// only the sample for round 2 is taken from the old contract
		if got := oldContract.playingCount(); got != 1 {
			t.Errorf("old contract: got %d IsPlaying calls, want 1", got)
		}
		// samples for rounds 3 and 4 are taken from the new contract
		if got := newContract.playingCount(); got != 2 {
			t.Errorf("new contract: got %d IsPlaying calls, want 2", got)
		}

		for _, tc := range []struct {
			name     string
			contract *mockContract
			call     contractCall
			want     int
		}{
			{"old", oldContract, commitCall, 1},
			{"old", oldContract, revealCall, 1},
			{"new", newContract, commitCall, 1},
			{"new", newContract, revealCall, 1},
		} {
			if got := tc.contract.countCalls(tc.call); got != tc.want {
				t.Errorf("%s contract: got %d %s, want %d", tc.name, got, tc.call, tc.want)
			}
		}
	})
}
