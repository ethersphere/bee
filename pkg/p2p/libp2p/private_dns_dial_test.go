// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package libp2p_test

import (
	"net"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/p2p/libp2p"
	libp2pm "github.com/libp2p/go-libp2p"
	"github.com/libp2p/go-libp2p/core/host"
	libp2ppeer "github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/p2p/net/swarm"
	ma "github.com/multiformats/go-multiaddr"
	madns "github.com/multiformats/go-multiaddr-dns"
)

// TestConnectDNSToPrivateAddress guards against a DNS underlay bypassing the
// private address filter: the name carries no IP for the filter to inspect,
// so a peer could make the node dial internal addresses by advertising a
// name that resolves to one.
func TestConnectDNSToPrivateAddress(t *testing.T) {
	t.Parallel()

	const name = "internal.test"

	resolver, err := madns.NewResolver(madns.WithDefaultResolver(&madns.MockResolver{
		IP: map[string][]net.IPAddr{name: {{IP: net.IPv4(127, 0, 0, 1)}}},
	}))
	if err != nil {
		t.Fatal(err)
	}

	s1, _ := newService(t, 1, libp2pServiceOpts{})
	s2, _ := newService(t, 1, libp2pServiceOpts{
		denyPrivateCIDRs: true,
		libp2pOpts: libp2p.WithHostFactory(func(opts ...libp2pm.Option) (host.Host, error) {
			return libp2pm.New(append(opts, libp2pm.MultiaddrResolver(swarm.ResolverFromMaDNS{Resolver: resolver}))...)
		}),
	})

	// Rewrite the underlay of s1 to use the name instead of its IP.
	underlay := serviceUnderlayAddress(t, s1)[0]
	port, err := underlay.ValueForProtocol(ma.P_TCP)
	if err != nil {
		t.Fatal(err)
	}
	info, err := libp2ppeer.AddrInfoFromP2pAddr(underlay)
	if err != nil {
		t.Fatal(err)
	}
	addr, err := ma.NewMultiaddr("/dns4/" + name + "/tcp/" + port + "/p2p/" + info.ID.String())
	if err != nil {
		t.Fatal(err)
	}

	if _, err := s2.Connect(t.Context(), []ma.Multiaddr{addr}); err == nil {
		t.Fatal("connected to a peer through a name that resolves to a private address")
	}
	if n := len(s1.Host().Network().Peers()); n != 0 {
		t.Fatalf("private address was dialed: s1 has %d connected peers", n)
	}
}
