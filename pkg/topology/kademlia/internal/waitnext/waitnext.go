// Copyright 2021 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package metrics provides service for collecting various metrics about peers.
// It is intended to be used with the kademlia where the metrics are collected.
package waitnext

import (
	"sync"
	"time"

	"github.com/ethersphere/bee/v2/pkg/swarm"
)

type next struct {
	tryAfter       time.Time
	failedAttempts int
}

// minSweepSize is the number of entries below which expired entries are not
// swept.
const minSweepSize = 1024

type WaitNext struct {
	next    map[string]*next
	sweepAt int
	sync.Mutex
}

func New() *WaitNext {
	return &WaitNext{
		next:    make(map[string]*next),
		sweepAt: minSweepSize,
	}
}

// sweep removes entries that no longer affect Waiting or Attempts, so that
// peers which disconnect and never return do not accumulate. Entries with
// failed attempts are kept, as the count is needed to prune the peer later.
// The threshold doubles with the remaining size, which keeps the cost
// amortized constant per insert. Must be called with the lock held.
func (r *WaitNext) sweep() {
	if len(r.next) < r.sweepAt {
		return
	}
	now := time.Now()
	for k, info := range r.next {
		if info.failedAttempts == 0 && !now.Before(info.tryAfter) {
			delete(r.next, k)
		}
	}
	r.sweepAt = max(minSweepSize, 2*len(r.next))
}

func (r *WaitNext) Set(addr swarm.Address, tryAfter time.Time, attempts int) {
	r.Lock()
	defer r.Unlock()

	r.sweep()
	r.next[addr.ByteString()] = &next{tryAfter: tryAfter, failedAttempts: attempts}
}

func (r *WaitNext) SetTryAfter(addr swarm.Address, tryAfter time.Time) {
	r.Lock()
	defer r.Unlock()

	if info, ok := r.next[addr.ByteString()]; ok {
		info.tryAfter = tryAfter
	} else {
		r.sweep()
		r.next[addr.ByteString()] = &next{tryAfter: tryAfter}
	}
}

func (r *WaitNext) Waiting(addr swarm.Address) bool {
	r.Lock()
	defer r.Unlock()

	info, ok := r.next[addr.ByteString()]
	return ok && time.Now().Before(info.tryAfter)
}

func (r *WaitNext) Attempts(addr swarm.Address) int {
	r.Lock()
	defer r.Unlock()

	if info, ok := r.next[addr.ByteString()]; ok {
		return info.failedAttempts
	}

	return 0
}

func (r *WaitNext) Remove(addr swarm.Address) {
	r.Lock()
	defer r.Unlock()

	delete(r.next, addr.ByteString())
}
