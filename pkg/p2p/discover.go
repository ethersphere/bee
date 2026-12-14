// Copyright 2020 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package p2p

import (
	"context"
	"errors"
	"fmt"
	"math/rand"

	"github.com/ethersphere/bee/v2/pkg/bzz"
	ma "github.com/multiformats/go-multiaddr"
	madns "github.com/multiformats/go-multiaddr-dns"
)

func isDNSProtocol(protoCode int) bool {
	if protoCode == ma.P_DNS || protoCode == ma.P_DNS4 || protoCode == ma.P_DNS6 || protoCode == ma.P_DNSADDR {
		return true
	}
	return false
}

// maxDiscoverDepth bounds how deeply Discover follows nested DNS records. The
// mainnet and testnet bootnodes nest three levels deep; madns resolves one
// component per call and imposes no limit of its own.
const maxDiscoverDepth = 8

// maxDiscoverLookups bounds the number of names Discover resolves in total.
// The depth limit alone admits a tree of distinct names that grows
// exponentially with its width; the mainnet and testnet bootnodes need five
// lookups or fewer.
const maxDiscoverLookups = 64

var (
	// ErrDiscoverDepth is returned when DNS resolution nests deeper than
	// maxDiscoverDepth.
	ErrDiscoverDepth = errors.New("dns resolution exceeds maximum depth")
	// ErrDiscoverLookups is returned when DNS resolution needs more than
	// maxDiscoverLookups lookups.
	ErrDiscoverLookups = errors.New("dns resolution exceeds maximum number of lookups")
)

func Discover(ctx context.Context, addr ma.Multiaddr, f func(ma.Multiaddr) (bool, error)) (bool, error) {
	return discover(ctx, madns.DefaultResolver, addr, f, 0, make(map[string]struct{}))
}

// discover resolves addr, recursing into DNS records. Records are
// attacker-influenced, so recursion is bounded by depth, and visited stops a
// cycle or a fan-out from resolving the same name more than once.
func discover(ctx context.Context, resolver *madns.Resolver, addr ma.Multiaddr, f func(ma.Multiaddr) (bool, error), depth int, visited map[string]struct{}) (bool, error) {
	if comp, _ := ma.SplitFirst(addr); !isDNSProtocol(comp.Protocol().Code) {
		return f(addr)
	}

	if depth >= maxDiscoverDepth {
		return false, fmt.Errorf("%s: %w", addr, ErrDiscoverDepth)
	}
	key := addr.String()
	if _, ok := visited[key]; ok {
		return false, nil
	}
	// visited holds every name resolved so far, so it also counts lookups.
	if len(visited) >= maxDiscoverLookups {
		return false, fmt.Errorf("%s: %w", addr, ErrDiscoverLookups)
	}
	visited[key] = struct{}{}

	addrs, err := resolver.Resolve(ctx, addr)
	if err != nil {
		return false, fmt.Errorf("dns resolve address %s: %w", addr, err)
	}
	if len(addrs) == 0 {
		return false, errors.New("non-resolvable API endpoint")
	}

	// If the resolved addresses are real (non-DNS) multiaddrs, order them
	// with TCP first. Otherwise (still DNS), shuffle randomly as before.
	if comp, _ := ma.SplitFirst(addrs[0]); !isDNSProtocol(comp.Protocol().Code) {
		addrs = bzz.SortUnderlaysByPriority(addrs)
	} else {
		rand.Shuffle(len(addrs), func(i, j int) {
			addrs[i], addrs[j] = addrs[j], addrs[i]
		})
	}
	for _, addr := range addrs {
		stopped, err := discover(ctx, resolver, addr, f, depth+1, visited)
		if err != nil {
			return false, fmt.Errorf("discover %s: %w", addr, err)
		}

		if stopped {
			return true, nil
		}
	}

	return false, nil
}
