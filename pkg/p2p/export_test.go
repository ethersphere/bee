// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package p2p

import (
	"context"

	ma "github.com/multiformats/go-multiaddr"
	madns "github.com/multiformats/go-multiaddr-dns"
)

// DiscoverWithResolver is Discover with an injected resolver, so tests need not
// replace madns.DefaultResolver, which other tests use concurrently.
func DiscoverWithResolver(ctx context.Context, resolver *madns.Resolver, addr ma.Multiaddr, f func(ma.Multiaddr) (bool, error)) (bool, error) {
	return discover(ctx, resolver, addr, f, 0, make(map[string]struct{}))
}
