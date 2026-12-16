// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"crypto/ecdsa"

	"github.com/ethersphere/bee/v2/pkg/accesscontrol"
)

// AccessControl is the node's access control (ACT), for embedding programs
// that serve ACT uploads and downloads themselves. The controller holds the
// node's key, as bee's API does: it encrypts references for Publisher and
// decrypts references the node was granted.
type AccessControl struct {
	accesscontrol.Controller
	// Publisher is the node's public key, which bee's API publishes ACT
	// uploads with.
	Publisher *ecdsa.PublicKey
}
