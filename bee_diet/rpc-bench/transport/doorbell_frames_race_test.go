// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build race

package transport_test

// The race detector multiplies the cost of the atomic ring. A smaller sample
// still has to finish inside the 60s hang timeout.
const doorbellFrames = 100_000
