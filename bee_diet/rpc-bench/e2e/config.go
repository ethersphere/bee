// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package e2e measures Put and Get on a real storer, in two processes,
// against an in-process direct baseline that runs in the same kind of process.
package e2e

import "github.com/ethersphere/bee-diet/rpc-bench/transport"

const (
	// RoleServer serves Put and Get over the chosen framework.
	RoleServer = "e2e-server"
	// RoleDirect runs the same operations inside the child, with no RPC.
	RoleDirect = "e2e-direct"
)

// Config is the JSON handed to the child.
type Config struct {
	FW           string `json:"fw,omitempty"`
	Workers      int    `json:"workers"`
	BallastMiB   int    `json:"ballast_mib"`
	Dir          string `json:"dir"`
	StaticWindow bool   `json:"static_window"`
	transport.Config
}
