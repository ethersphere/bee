// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build race

package rpc_test

import "testing"

func skipUnsafeUnderRace(t *testing.T) {
	t.Helper()
	t.Skip("grpc-vt-unsafe keeps a chunk in a buffer the next RPC reuses; the race detector reports that alias")
}
