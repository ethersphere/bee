// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package e2e_test

import (
	"os"
	"runtime"
	"testing"

	"github.com/ethersphere/bee-diet/rpc-bench/internal/child"
)

func TestMain(m *testing.M) {
	if role := os.Getenv(child.EnvRole); role != "" {
		// GOMAXPROCS is already set in the child environment. Do not override it.
		os.Exit(child.Run(role))
	}
	runtime.GOMAXPROCS(child.ClientGOMAXPROCS())
	os.Exit(m.Run())
}
