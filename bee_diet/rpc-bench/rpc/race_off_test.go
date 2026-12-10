// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !race

package rpc_test

import "testing"

func skipUnsafeUnderRace(*testing.T) {}
