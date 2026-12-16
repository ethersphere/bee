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
// as for bee's own deferred uploads. Tags are kept in the node's upload
// store, where the pusher updates their counts, and embedding programs can
// serve the tag API over them.
type Uploads interface {
	// NewSession creates a tag.
	NewSession() (storer.SessionInfo, error)
	// Session returns the tag with the ID, or storage.ErrNotFound.
	Session(tagID uint64) (storer.SessionInfo, error)
	// Upload starts an upload session under the tag, pinning the chunks if
	// pin is set. The chunks put in it must be stamped.
	Upload(ctx context.Context, pin bool, tagID uint64) (storer.PutterSession, error)
	// DeleteSession deletes the tag with the ID.
	DeleteSession(tagID uint64) error
	// ListSessions returns up to limit tags after the tag ID after, skipping
	// offset of them, as bee's GET /tags lists them.
	ListSessions(ctx context.Context, after uint64, offset, limit int) ([]storer.SessionInfo, error)
}

var _ Uploads = (*storer.DB)(nil)
