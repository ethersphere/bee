// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"context"
	"crypto/ecdsa"

	"github.com/ethersphere/bee/v2/pkg/accesscontrol"
	"github.com/ethersphere/bee/v2/pkg/file"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// AccessControl is the node's access control (ACT), for embedding programs
// that serve ACT uploads and downloads themselves. The controller holds the
// node's key, as bee's API does: it encrypts references for Publisher and
// decrypts references the node was granted.
type AccessControl struct {
	AccessController
	// Publisher is the node's public key, which bee's API publishes ACT
	// uploads with.
	Publisher *ecdsa.PublicKey
}

// AccessController is the node's ACT controller without Close: the node
// closes it on shutdown.
type AccessController interface {
	accesscontrol.Grantees
	DownloadHandler(ctx context.Context, ls file.LoadSaver, encryptedRef swarm.Address, publisher *ecdsa.PublicKey, historyRef swarm.Address, timestamp int64) (swarm.Address, error)
	UploadHandler(ctx context.Context, ls file.LoadSaver, reference swarm.Address, publisher *ecdsa.PublicKey, historyRef swarm.Address) (swarm.Address, swarm.Address, swarm.Address, error)
}

// accessController hands out a controller's methods but not the controller,
// so a program can't close it or reach anything else it has.
type accessController struct{ c accesscontrol.Controller }

func (a accessController) UpdateHandler(ctx context.Context, ls, gls file.LoadSaver, granteeRef, historyRef swarm.Address, publisher *ecdsa.PublicKey, addList, removeList []*ecdsa.PublicKey) (swarm.Address, swarm.Address, swarm.Address, swarm.Address, error) {
	return a.c.UpdateHandler(ctx, ls, gls, granteeRef, historyRef, publisher, addList, removeList)
}

func (a accessController) Get(ctx context.Context, ls file.LoadSaver, publisher *ecdsa.PublicKey, encryptedglRef swarm.Address) ([]*ecdsa.PublicKey, error) {
	return a.c.Get(ctx, ls, publisher, encryptedglRef)
}

func (a accessController) DownloadHandler(ctx context.Context, ls file.LoadSaver, encryptedRef swarm.Address, publisher *ecdsa.PublicKey, historyRef swarm.Address, timestamp int64) (swarm.Address, error) {
	return a.c.DownloadHandler(ctx, ls, encryptedRef, publisher, historyRef, timestamp)
}

func (a accessController) UploadHandler(ctx context.Context, ls file.LoadSaver, reference swarm.Address, publisher *ecdsa.PublicKey, historyRef swarm.Address) (swarm.Address, swarm.Address, swarm.Address, error) {
	return a.c.UploadHandler(ctx, ls, reference, publisher, historyRef)
}
