// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"context"

	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/storer"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// Pinning is the node's pin store, for embedding programs that serve bee's
// pin API themselves: they read the chunks of a reference and put them in a
// pin collection, as bee's POST /pins does, and list, check and delete pins.
type Pinning interface {
	// NewCollection starts a pin collection; Done names its root.
	NewCollection(ctx context.Context) (storer.PutterSession, error)
	// HasPin reports whether root is pinned.
	HasPin(root swarm.Address) (bool, error)
	// Pins returns the pinned roots.
	Pins() ([]swarm.Address, error)
	// DeletePin unpins root.
	DeletePin(ctx context.Context, root swarm.Address) error
	// CheckPins reads the chunks of root, or of every pin if root is the
	// zero address, and sends one count per pin to out; it closes out when
	// done. It is bee's GET /pins/check.
	CheckPins(ctx context.Context, logger log.Logger, root swarm.Address, out chan storer.PinStat)
}

// pinning is the node's Pinning over its local store. It holds only what
// the pin API needs, not the store itself.
type pinning struct {
	db *storer.DB
}

var _ Pinning = pinning{}

func (p pinning) NewCollection(ctx context.Context) (storer.PutterSession, error) {
	return p.db.NewCollection(ctx)
}

func (p pinning) HasPin(root swarm.Address) (bool, error) { return p.db.HasPin(root) }

func (p pinning) Pins() ([]swarm.Address, error) { return p.db.Pins() }

func (p pinning) DeletePin(ctx context.Context, root swarm.Address) error {
	return p.db.DeletePin(ctx, root)
}

func (p pinning) CheckPins(ctx context.Context, logger log.Logger, root swarm.Address, out chan storer.PinStat) {
	pin := ""
	if !root.IsZero() {
		pin = root.String()
	}
	p.db.PinIntegrity().Check(ctx, logger, pin, out)
}
