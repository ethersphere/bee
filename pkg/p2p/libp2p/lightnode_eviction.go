// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package libp2p

import (
	"math/rand/v2"
	"net"

	"github.com/ethersphere/bee/v2/pkg/swarm"
	manet "github.com/multiformats/go-multiaddr/net"
)

// lightNodeToEvict returns the light node to disconnect to make room for
// newcomer when the light node table is full.
func (s *Service) lightNodeToEvict(newcomer swarm.Address) (swarm.Address, error) {
	var peers []swarm.Address
	_ = s.lightNodes.EachPeer(func(addr swarm.Address, _ uint8) (bool, bool, error) {
		peers = append(peers, addr)
		return false, false, nil
	})

	addr, ok := pickLightNodeToEvict(peers, s.remoteSource, newcomer)
	if !ok {
		// no peer source is known, fall back to a random light node
		return s.lightNodes.RandomPeer(newcomer)
	}
	return addr, nil
}

// remoteSource returns the source group of the connection to the peer, see
// ipSource, or an empty string if it is not known.
func (s *Service) remoteSource(overlay swarm.Address) string {
	peerID, ok := s.peers.peerID(overlay)
	if !ok {
		return ""
	}
	conns := s.host.Network().ConnsToPeer(peerID)
	if len(conns) == 0 {
		return ""
	}
	ip, err := manet.ToIP(conns[0].RemoteMultiaddr())
	if err != nil {
		return ""
	}
	return ipSource(ip)
}

// ipv6SourcePrefixLength matches the IPv6 subnet the resource manager limits
// connections by, since a single host can use any address in it.
const ipv6SourcePrefixLength = 56

// ipSource returns the IPv4 address, or the IPv6 subnet of
// ipv6SourcePrefixLength bits, that ip belongs to.
func ipSource(ip net.IP) string {
	if v4 := ip.To4(); v4 != nil {
		return v4.String()
	}
	return ip.Mask(net.CIDRMask(ipv6SourcePrefixLength, 8*net.IPv6len)).String()
}

// pickLightNodeToEvict picks a random peer, other than newcomer, among those
// connected from the most represented source, as returned by sourceOf. A uniformly random victim
// would let a single host that keeps connecting evict most other light
// nodes; this way it displaces its own connections first. It returns false
// when no peer with a known source is found.
func pickLightNodeToEvict(peers []swarm.Address, sourceOf func(swarm.Address) string, newcomer swarm.Address) (swarm.Address, bool) {
	bySource := make(map[string][]swarm.Address)
	for _, p := range peers {
		if p.Equal(newcomer) {
			continue
		}
		if src := sourceOf(p); src != "" {
			bySource[src] = append(bySource[src], p)
		}
	}

	// Choose among all groups of the largest size, so that when every source
	// has the same number of peers the choice stays uniformly random.
	var candidates []swarm.Address
	largest := 0
	for _, group := range bySource {
		switch {
		case len(group) > largest:
			largest = len(group)
			candidates = append(candidates[:0], group...)
		case len(group) == largest:
			candidates = append(candidates, group...)
		}
	}
	if len(candidates) == 0 {
		return swarm.ZeroAddress, false
	}
	return candidates[rand.IntN(len(candidates))], true
}
