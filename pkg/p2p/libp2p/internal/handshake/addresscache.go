// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package handshake

import (
	"sync"
	"time"

	"github.com/ethersphere/bee/v2/pkg/bzz"
)

// addressCache stores the most recently minted session-stable signed
// BzzAddress and the key (chequebook + underlay set) it was minted for. A key
// change makes the previous record obsolete, so only the latest one is kept.
//
// Minting runs inside the mutex, which guarantees:
//
//   - single flight: concurrent lookups for the same key mint exactly once;
//   - monotonic timestamps: each mint is never older than the last, and is
//     strictly newer until the bounded lead below is reached, even when the
//     wall clock repeats a second or steps back. Peers reject records older
//     than the one they hold (see bzz.CheckTimestamp);
//   - bounded lead: timestamps never run more than maxTimestampLead ahead of
//     the latest wall clock seen, so frequent key changes cannot push them
//     past the future limit peers enforce. Once the lead is reached the
//     timestamp repeats, which handshakes accept.
type addressCache struct {
	mu      sync.Mutex
	key     string
	addr    *bzz.Address
	lastTS  int64 // timestamp of the most recently minted address
	lastNow int64 // latest wall clock seen when minting
}

// maxTimestampLead is how far ahead of the wall clock minted timestamps may
// run, half of what peers tolerate to leave room for clock differences.
const maxTimestampLead = int64(bzz.MaxClockSkew/time.Second) / 2

// getOrMint returns the cached address on a key match, otherwise mints with
// the next monotonic timestamp, max(now, last+1) bounded by the lead, and
// caches the result. A failed mint does not consume the timestamp.
func (c *addressCache) getOrMint(key string, now int64, mint func(timestamp int64) (*bzz.Address, error)) (*bzz.Address, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.addr != nil && c.key == key {
		return c.addr, nil
	}

	// A wall clock that stepped back does not lower the bound, so the
	// timestamp stays strictly increasing across such a step.
	ref := max(now, c.lastNow)
	timestamp := min(max(now, c.lastTS+1), ref+maxTimestampLead)

	addr, err := mint(timestamp)
	if err != nil {
		return nil, err
	}
	c.lastTS, c.lastNow = timestamp, ref
	c.key, c.addr = key, addr

	return addr, nil
}
