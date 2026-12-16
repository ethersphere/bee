// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"context"

	"github.com/ethersphere/bee/v2/pkg/file/redundancy"
	"github.com/ethersphere/bee/v2/pkg/steward"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// Stewardship is the node's check of whether content can be retrieved from
// the network, for embedding programs that serve GET /stewardship
// themselves. It asks the network only, never the local store, which
// RPCService.RetrieveChunk reads first.
type Stewardship interface {
	// IsRetrievable reports whether every chunk under root can be retrieved
	// from the network.
	IsRetrievable(ctx context.Context, root swarm.Address, rLevel redundancy.Level) (bool, error)
}

var _ Stewardship = steward.Interface(nil)
