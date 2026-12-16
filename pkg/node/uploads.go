// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"context"

	"github.com/ethersphere/bee/v2/pkg/storer"
)

// Uploads is the node's upload store, for embedding programs that serve
// deferred and pinned uploads themselves: they stamp the chunks and put them
// in an upload session under a tag, and the node's pusher pushes them later,
// as for bee's own deferred uploads. Tags are bee's: the tag API sees them.
type Uploads interface {
	// NewSession creates a tag.
	NewSession() (storer.SessionInfo, error)
	// Session returns the tag with the ID, or storage.ErrNotFound.
	Session(tagID uint64) (storer.SessionInfo, error)
	// Upload starts an upload session under the tag, pinning the chunks if
	// pin is set. The chunks put in it must be stamped.
	Upload(ctx context.Context, pin bool, tagID uint64) (storer.PutterSession, error)
}

var _ Uploads = (*storer.DB)(nil)
