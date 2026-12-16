// Copyright 2022 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives_test

import (
	"bytes"
	"context"
	"errors"
	"math/big"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/postage"
	contractMock "github.com/ethersphere/bee/v2/pkg/postage/postagecontract/mock"
	"github.com/ethersphere/bee/v2/pkg/sctx"
	erc20mock "github.com/ethersphere/bee/v2/pkg/settlement/swap/erc20/mock"
	statestore "github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storageincentives"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/staking/mock"
	"github.com/ethersphere/bee/v2/pkg/storer"
	resMock "github.com/ethersphere/bee/v2/pkg/storer/mock"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	transactionmock "github.com/ethersphere/bee/v2/pkg/transaction/mock"
	"github.com/ethersphere/bee/v2/pkg/util/testutil"
)

func TestAgent(t *testing.T) {
	t.Parallel()

	bigBalance := big.NewInt(4_000_000_000)
	tests := []struct {
		name            string
		blocksPerRound  uint64
		blocksPerPhase  uint64
		incrementBy     uint64
		limit           uint64
		expectedCalls   bool
		balance         *big.Int
		doubling        uint8
		feePriority     int
		isReserveSynced func(depth uint8) bool
		sisterAnchor    bool // round anchor at PO radius from the overlay instead of within committed depth
	}{
		{
			name:           "3 blocks per phase, same block number returns twice",
			blocksPerRound: 9,
			blocksPerPhase: 3,
			incrementBy:    1,
			expectedCalls:  true,
			limit:          108, // computed with blocksPerRound * (exptectedCalls + 2)
			balance:        bigBalance,
			doubling:       1,
		}, {
			name:           "3 blocks per phase, block number returns every block",
			blocksPerRound: 9,
			blocksPerPhase: 3,
			incrementBy:    1,
			expectedCalls:  true,
			limit:          108,
			balance:        bigBalance,
			doubling:       0,
		}, {
			name:           "no expected calls - block number returns late after each phase",
			blocksPerRound: 9,
			blocksPerPhase: 3,
			incrementBy:    6,
			expectedCalls:  false,
			limit:          108,
			balance:        bigBalance,
			doubling:       0,
		}, {
			name:           "4 blocks per phase, block number returns every other block",
			blocksPerRound: 12,
			blocksPerPhase: 4,
			incrementBy:    2,
			expectedCalls:  true,
			limit:          144,
			balance:        bigBalance,
			doubling:       1,
		}, {
			// This test case is based on previous, but this time agent will not have enough
			// balance to participate in the game so no calls are going to be made.
			name:           "no expected calls - insufficient balance",
			blocksPerRound: 12,
			blocksPerPhase: 4,
			incrementBy:    2,
			expectedCalls:  false,
			limit:          144,
			balance:        big.NewInt(0),
			doubling:       1,
		}, {
			name:           "expected calls - sub-depth syncing but reserve synced for committed depth",
			blocksPerRound: 12,
			blocksPerPhase: 4,
			incrementBy:    2,
			expectedCalls:  true,
			limit:          144,
			balance:        bigBalance,
			doubling:       1,
			// radius 8 + doubling 1 = committed depth 9
			isReserveSynced: func(depth uint8) bool { return depth >= 9 },
		}, {
			name:            "no expected calls - reserve not synced at committed depth",
			blocksPerRound:  12,
			blocksPerPhase:  4,
			incrementBy:     2,
			expectedCalls:   false,
			limit:           144,
			balance:         bigBalance,
			doubling:        1,
			isReserveSynced: func(depth uint8) bool { return depth > 9 },
		}, {
			name:            "no expected calls - sister anchor with sub-depth syncing",
			blocksPerRound:  12,
			blocksPerPhase:  4,
			incrementBy:     2,
			expectedCalls:   false,
			limit:           144,
			balance:         bigBalance,
			doubling:        1,
			isReserveSynced: func(depth uint8) bool { return depth >= 9 },
			sisterAnchor:    true,
		}, {
			name:            "expected calls - sister anchor with reserve synced at radius",
			blocksPerRound:  12,
			blocksPerPhase:  4,
			incrementBy:     2,
			expectedCalls:   true,
			limit:           144,
			balance:         bigBalance,
			doubling:        1,
			isReserveSynced: func(depth uint8) bool { return depth >= 8 },
			sisterAnchor:    true,
		}, {
			name:           "expected calls use the configured fee priority",
			blocksPerRound: 12,
			blocksPerPhase: 4,
			incrementBy:    2,
			expectedCalls:  true,
			limit:          144,
			balance:        bigBalance,
			doubling:       1,
			feePriority:    transaction.FeePriorityLow,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				wait := make(chan struct{}, 1)
				addr := swarm.RandAddress(t)

				backend := &mockchainBackend{
					limit: tc.limit,
					limitCallback: func() {
						wait <- struct{}{}
					},
					incrementBy: tc.incrementBy,
					block:       tc.blocksPerRound,
					balance:     tc.balance,
				}

				var radius uint8 = 8

				contract := &mockContract{t: t, expectedRadius: radius + tc.doubling}
				if tc.sisterAnchor {
					contract.anchor = bytes.Clone(addr.Bytes())
					contract.anchor[radius/8] ^= 0x80 >> (radius % 8)
				}

				service, _ := createService(t, addr, backend, contract, tc.blocksPerRound, tc.blocksPerPhase, radius, tc.doubling, tc.feePriority, tc.isReserveSynced)
				testutil.CleanupCloser(t, service)

				<-wait

				synctest.Wait()

				calls := contract.getCalls()

				if !tc.expectedCalls {
					if len(calls) > 0 {
						t.Fatal("got unexpected calls")
					}
					return
				}

				if len(calls) == 0 {
					t.Fatal("expected calls but got none")
				}

				assertOrder := func(t *testing.T, want, got contractCall) {
					t.Helper()
					if want != got {
						t.Fatalf("expected call %s, got %s", want, got)
					}
				}

				prevCall := calls[0]

				for i := 1; i < len(calls); i++ {
					switch calls[i] {
					case isWinnerCall:
						assertOrder(t, revealCall, prevCall)
					case revealCall:
						assertOrder(t, commitCall, prevCall)
					case commitCall:
						assertOrder(t, isWinnerCall, prevCall)
					}

					prevCall = calls[i]
				}

				priorities := contract.feePriorities()
				if len(priorities) == 0 {
					t.Fatal("commit and reveal did not record a fee priority")
				}
				for _, got := range priorities {
					if got != tc.feePriority {
						t.Fatalf("got fee priority %d, want %d", got, tc.feePriority)
					}
				}
			})
		})
	}
}

func TestAgentEnabledDefault(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		backend := &mockchainBackend{
			incrementBy: 1,
			block:       9,
			limit:       18,
			balance:     big.NewInt(4_000_000_000),
		}
		contract := &mockContract{t: t, expectedRadius: 8}
		service, err := createService(t, swarm.RandAddress(t), backend, contract, 9, 3, 8, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		testutil.CleanupCloser(t, service)

		if !service.IsEnabled() {
			t.Fatal("expected redistribution to be enabled by default")
		}

		service.SetEnabled(false)
		if service.IsEnabled() {
			t.Fatal("expected redistribution to be disabled")
		}

		service.SetEnabled(true)
		if !service.IsEnabled() {
			t.Fatal("expected redistribution to be enabled")
		}
	})
}

func TestAgentParticipationToggle(t *testing.T) {
	t.Parallel()

	const (
		blocksPerRound = uint64(9)
		blocksPerPhase = uint64(3)
		limit          = uint64(108)
	)
	bigBalance := big.NewInt(4_000_000_000)

	t.Run("disabled before sample still samples but skips commit", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			wait := make(chan struct{}, 1)
			backend := &mockchainBackend{
				limit: limit,
				limitCallback: func() {
					wait <- struct{}{}
				},
				incrementBy: 1,
				block:       blocksPerRound,
				balance:     bigBalance,
			}
			contract := &mockContract{t: t, expectedRadius: 8}
			service, err := createService(t, swarm.RandAddress(t), backend, contract, blocksPerRound, blocksPerPhase, 8, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			testutil.CleanupCloser(t, service)

			service.SetEnabled(false)

			<-wait
			synctest.Wait()

			if got := contract.playingCount(); got == 0 {
				t.Fatal("expected sampling to run while disabled")
			}
			if got := contract.countCalls(commitCall); got != 0 {
				t.Fatalf("expected no commit calls, got %d", got)
			}
			if got := contract.countCalls(revealCall); got != 0 {
				t.Fatalf("expected no reveal calls, got %d", got)
			}
		})
	})

	t.Run("disable after sample skips commit", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			wait := make(chan struct{}, 1)
			started := make(chan struct{})
			unblock := make(chan struct{})
			var once sync.Once
			backend := &mockchainBackend{
				limit: limit,
				limitCallback: func() {
					wait <- struct{}{}
				},
				incrementBy: 1,
				block:       blocksPerRound,
				balance:     bigBalance,
			}
			contract := &mockContract{
				t:              t,
				expectedRadius: 8,
				beforeIsPlaying: func() {
					once.Do(func() { close(started) })
					<-unblock
				},
			}
			service, err := createService(t, swarm.RandAddress(t), backend, contract, blocksPerRound, blocksPerPhase, 8, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			testutil.CleanupCloser(t, service)

			<-started
			service.SetEnabled(false)
			close(unblock)

			<-wait
			synctest.Wait()

			if got := contract.playingCount(); got == 0 {
				t.Fatal("expected isPlaying to run before disable")
			}
			if got := contract.countCalls(commitCall); got != 0 {
				t.Fatalf("expected no commit calls, got %d", got)
			}
		})
	})

	t.Run("disable after commit still reveals", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			wait := make(chan struct{}, 1)
			committed := make(chan struct{})
			var once sync.Once
			backend := &mockchainBackend{
				limit: limit,
				limitCallback: func() {
					wait <- struct{}{}
				},
				incrementBy: 1,
				block:       blocksPerRound,
				balance:     bigBalance,
			}
			contract := &mockContract{
				t:              t,
				expectedRadius: 8,
				beforeCommit: func() {
					once.Do(func() { close(committed) })
				},
			}
			service, err := createService(t, swarm.RandAddress(t), backend, contract, blocksPerRound, blocksPerPhase, 8, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			testutil.CleanupCloser(t, service)

			<-committed
			service.SetEnabled(false)

			<-wait
			synctest.Wait()

			if got := contract.countCalls(commitCall); got != 1 {
				t.Fatalf("expected exactly one commit, got %d", got)
			}
			if got := contract.countCalls(revealCall); got != 1 {
				t.Fatalf("expected reveal after commit, got %d", got)
			}
			if got := contract.countCalls(isWinnerCall); got != 1 {
				t.Fatalf("expected claim-phase winner check, got %d", got)
			}
		})
	})

	t.Run("disable during commit still reveals", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			wait := make(chan struct{}, 1)
			started := make(chan struct{})
			unblock := make(chan struct{})
			var once sync.Once
			backend := &mockchainBackend{
				limit: limit,
				limitCallback: func() {
					wait <- struct{}{}
				},
				incrementBy: 1,
				block:       blocksPerRound,
				balance:     bigBalance,
			}
			contract := &mockContract{
				t:              t,
				expectedRadius: 8,
				beforeCommit: func() {
					once.Do(func() { close(started) })
					<-unblock
				},
			}
			service, err := createService(t, swarm.RandAddress(t), backend, contract, blocksPerRound, blocksPerPhase, 8, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			testutil.CleanupCloser(t, service)

			<-started
			service.SetEnabled(false)
			close(unblock)

			<-wait
			synctest.Wait()

			if got := contract.countCalls(commitCall); got != 1 {
				t.Fatalf("expected in-flight commit to finish, got %d", got)
			}
			if got := contract.countCalls(revealCall); got != 1 {
				t.Fatalf("expected reveal after in-flight commit, got %d", got)
			}
		})
	})

	t.Run("re-enable in same commit phase does not retry", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			wait := make(chan struct{}, 1)
			started := make(chan struct{})
			unblock := make(chan struct{})
			var once sync.Once
			backend := &mockchainBackend{
				limit: limit,
				limitCallback: func() {
					wait <- struct{}{}
				},
				incrementBy: 1,
				block:       blocksPerRound,
				balance:     bigBalance,
			}
			contract := &mockContract{
				t:              t,
				expectedRadius: 8,
				beforeIsPlaying: func() {
					once.Do(func() { close(started) })
					<-unblock
				},
			}
			service, err := createService(t, swarm.RandAddress(t), backend, contract, blocksPerRound, blocksPerPhase, 8, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			testutil.CleanupCloser(t, service)

			<-started
			service.SetEnabled(false)
			close(unblock)

			waitUntilStatus(t, service, func(status *storageincentives.Status) bool {
				return status.Phase.String() == "commit" && status.Round >= 2
			})
			synctest.Wait()

			if got := contract.countCalls(commitCall); got != 0 {
				t.Fatalf("expected skipped commit, got %d", got)
			}

			service.SetEnabled(true)
			time.Sleep(200 * time.Millisecond)
			synctest.Wait()

			if got := contract.countCalls(commitCall); got != 0 {
				t.Fatalf("re-enable in the same commit phase should not commit, got %d", got)
			}

			<-wait
			synctest.Wait()

			if got := contract.countCalls(commitCall); got == 0 {
				t.Fatal("expected commit after the next sample cycle")
			}
		})
	})
}

func TestHasEnoughFundsFeePriority(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		tier int
	}{
		{name: "default suggestion"},
		{name: "configured priority", tier: transaction.FeePriorityLow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			backend := &feeProbeBackend{mockchainBackend: mockchainBackend{balance: big.NewInt(4_000_000_000)}}
			agent, err := createService(
				t,
				swarm.ZeroAddress,
				backend,
				&mockContract{t: t},
				152,
				38,
				0,
				0,
				tc.tier,
			)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := agent.Close(); err != nil {
					t.Error(err)
				}
			})

			if _, _, err := agent.HasEnoughFundsToPlay(context.Background()); err != nil {
				t.Fatal(err)
			}

			backend.mu.Lock()
			defer backend.mu.Unlock()
			if tc.tier == 0 {
				if backend.suggested == 0 || backend.history != 0 {
					t.Fatalf("suggested=%d history=%d, want the default tip suggestion", backend.suggested, backend.history)
				}
				if backend.boost != redistribution.BoostTipPercent || backend.gasPrice != nil {
					t.Fatalf("boost %d gas price %v, want boost %d and no gas price", backend.boost, backend.gasPrice, redistribution.BoostTipPercent)
				}
				return
			}
			if backend.history == 0 || backend.suggested != 0 {
				t.Fatalf("suggested=%d history=%d, want fee history for %d", backend.suggested, backend.history, tc.tier)
			}
			if backend.tier != tc.tier {
				t.Fatalf("fee history tier %d, want %d", backend.tier, tc.tier)
			}
		})
	}
}

func waitUntilStatus(t *testing.T, agent *storageincentives.Agent, pred func(*storageincentives.Status) bool) {
	t.Helper()

	deadline := time.Now().Add(time.Second)
	for {
		status, err := agent.Status()
		if err == nil && pred(status) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("timeout waiting for redistribution status")
		}
		time.Sleep(time.Millisecond)
	}
}

func createService(
	t *testing.T,
	addr swarm.Address,
	backend storageincentives.ChainBackend,
	contract redistribution.Contract,
	blocksPerRound uint64,
	blocksPerPhase uint64,
	radius uint8,
	doubling uint8,
	feePriority int,
	isReserveSynced ...func(uint8) bool,
) (*storageincentives.Agent, error) {
	t.Helper()

	return createServiceWithContracts(t, addr, backend, redistribution.Single(contract), blocksPerRound, blocksPerPhase, radius, doubling, feePriority, isReserveSynced...)
}

func createServiceWithContracts(
	t *testing.T,
	addr swarm.Address,
	backend storageincentives.ChainBackend,
	contracts redistribution.Contracts,
	blocksPerRound uint64,
	blocksPerPhase uint64,
	radius uint8,
	doubling uint8,
	feePriority int,
	isReserveSynced ...func(uint8) bool,
) (*storageincentives.Agent, error) {
	t.Helper()

	postageContract := contractMock.New(contractMock.WithExpiresBatchesFunc(func(context.Context) error {
		return nil
	}),
	)
	stakingContract := mock.New(mock.WithIsFrozen(func(context.Context, uint64) (bool, error) {
		return false, nil
	}))

	reserve := resMock.NewReserve(
		resMock.WithRadius(radius),
		resMock.WithSample(storer.RandSample(t, nil)),
		resMock.WithCapacityDoubling(int(doubling)),
	)

	syncedFunc := func(uint8) bool { return true }
	if len(isReserveSynced) > 0 && isReserveSynced[0] != nil {
		syncedFunc = isReserveSynced[0]
	}

	return storageincentives.New(
		addr, common.Address{},
		backend,
		contracts,
		postageContract,
		stakingContract,
		reserve,
		syncedFunc,
		time.Millisecond*100,
		blocksPerRound,
		blocksPerPhase,
		statestore.NewStateStore(),
		&postage.NoOpBatchStore{},
		erc20mock.New(),
		transactionmock.New(),
		&mockHealth{},
		log.Noop,
		feePriority,
	)
}

type mockchainBackend struct {
	mu            sync.Mutex
	incrementBy   uint64
	block         uint64
	limit         uint64
	limitCallback func()
	balance       *big.Int
}

func (m *mockchainBackend) BlockNumber(context.Context) (uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	ret := m.block
	lim := m.limit
	inc := m.incrementBy

	if lim == 0 || ret+inc < lim {
		m.block += inc
	} else if m.limitCallback != nil {
		m.limitCallback()
		return 0, errors.New("reached limit")
	}

	return ret, nil
}

func (m *mockchainBackend) HeaderByNumber(context.Context, *big.Int) (*types.Header, error) {
	return &types.Header{
		Time: uint64(time.Now().Unix()),
	}, nil
}

func (m *mockchainBackend) BalanceAt(ctx context.Context, address common.Address, block *big.Int) (*big.Int, error) {
	return m.balance, nil
}

func (m *mockchainBackend) SuggestedFeeAndTip(ctx context.Context, gasPrice *big.Int, boostPercent int) (*big.Int, *big.Int, error) {
	return big.NewInt(4), big.NewInt(5), nil
}

func (m *mockchainBackend) SuggestFeeHistory(context.Context, int) (*big.Int, *big.Int, error) {
	return big.NewInt(4), big.NewInt(5), nil
}

// feeProbeBackend records which pricing method HasEnoughFundsToPlay uses.
type feeProbeBackend struct {
	mockchainBackend
	mu        sync.Mutex
	suggested int
	history   int
	boost     int
	tier      int
	gasPrice  *big.Int
}

func (b *feeProbeBackend) SuggestedFeeAndTip(_ context.Context, gasPrice *big.Int, boostPercent int) (*big.Int, *big.Int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.suggested++
	b.boost = boostPercent
	b.gasPrice = gasPrice
	return big.NewInt(4), big.NewInt(5), nil
}

func (b *feeProbeBackend) SuggestFeeHistory(_ context.Context, tier int) (*big.Int, *big.Int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.history++
	b.tier = tier
	return big.NewInt(4), big.NewInt(5), nil
}

type contractCall int

func (c contractCall) String() string {
	switch c {
	case isWinnerCall:
		return "isWinnerCall"
	case revealCall:
		return "revealCall"
	case commitCall:
		return "commitCall"
	case claimCall:
		return "claimCall"
	}
	return "unknown"
}

const (
	isWinnerCall contractCall = iota
	revealCall
	commitCall
	claimCall
)

type mockContract struct {
	callsList       []contractCall
	priorities      []int
	mtx             sync.Mutex
	expectedRadius  uint8
	t               *testing.T
	isPlayingCount  int
	beforeIsPlaying func()
	beforeCommit    func()
	anchor          []byte
}

// getCalls returns a snapshot of the calls list
// even after synctest.Wait() all goroutines are blocked, we still should use locking
// for defensive programming.
func (m *mockContract) getCalls() []contractCall {
	m.mtx.Lock()
	defer m.mtx.Unlock()
	// return a copy to avoid external modifications
	calls := make([]contractCall, len(m.callsList))
	copy(calls, m.callsList)
	return calls
}

func (m *mockContract) feePriorities() []int {
	m.mtx.Lock()
	defer m.mtx.Unlock()
	priorities := make([]int, len(m.priorities))
	copy(priorities, m.priorities)
	return priorities
}

func (m *mockContract) countCalls(call contractCall) int {
	n := 0
	for _, c := range m.getCalls() {
		if c == call {
			n++
		}
	}
	return n
}

func (m *mockContract) playingCount() int {
	m.mtx.Lock()
	defer m.mtx.Unlock()
	return m.isPlayingCount
}

func (m *mockContract) ReserveSalt(context.Context) ([]byte, error) {
	return m.anchor, nil
}

func (m *mockContract) IsPlaying(_ context.Context, r uint8) (bool, error) {
	if m.beforeIsPlaying != nil {
		m.beforeIsPlaying()
	}
	if r != m.expectedRadius {
		m.t.Fatalf("isPlaying: expected radius %d, got %d", m.expectedRadius, r)
	}
	m.mtx.Lock()
	m.isPlayingCount++
	m.mtx.Unlock()
	return true, nil
}

func (m *mockContract) IsWinner(context.Context) (bool, error) {
	m.mtx.Lock()
	defer m.mtx.Unlock()
	m.callsList = append(m.callsList, isWinnerCall)
	return false, nil
}

func (m *mockContract) Claim(context.Context, redistribution.ChunkInclusionProofs) (common.Hash, error) {
	m.mtx.Lock()
	defer m.mtx.Unlock()
	m.callsList = append(m.callsList, claimCall)
	return common.Hash{}, nil
}

func (m *mockContract) Commit(ctx context.Context, _ []byte, _ uint64) (common.Hash, error) {
	if m.beforeCommit != nil {
		m.beforeCommit()
	}
	m.mtx.Lock()
	defer m.mtx.Unlock()
	m.callsList = append(m.callsList, commitCall)
	m.priorities = append(m.priorities, sctx.GetFeePriority(ctx))
	return common.Hash{}, nil
}

func (m *mockContract) Reveal(ctx context.Context, r uint8, _ []byte, _ []byte) (common.Hash, error) {
	m.mtx.Lock()
	defer m.mtx.Unlock()

	if r != m.expectedRadius {
		m.t.Fatalf("reveal: expected radius %d, got %d", m.expectedRadius, r)
	}

	m.callsList = append(m.callsList, revealCall)
	m.priorities = append(m.priorities, sctx.GetFeePriority(ctx))
	return common.Hash{}, nil
}

type mockHealth struct{}

func (m *mockHealth) IsHealthy() bool { return true }
