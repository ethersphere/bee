// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package libp2p_test

import (
	"fmt"
	"net"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/p2p/libp2p"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// TestLightNodeEvictionPrefersRepeatedSource guards against a single host
// evicting most of the light node table by connecting repeatedly: with a
// uniformly random victim, 200 connections from one IP displace about 87 of
// 100 light nodes on other IPs.
func TestLightNodeEvictionPrefersRepeatedSource(t *testing.T) {
	t.Parallel()

	const (
		limit           = 100
		attackerConns   = 200
		attackerIP      = "203.0.113.1"
		minHonestRemain = limit - 2
	)

	ips := make(map[string]string)
	ipOf := func(a swarm.Address) string { return ips[a.ByteString()] }

	var peers []swarm.Address
	for i := range limit {
		p := swarm.RandAddress(t)
		ips[p.ByteString()] = fmt.Sprintf("198.51.100.%d", i)
		peers = append(peers, p)
	}

	for range attackerConns {
		newcomer := swarm.RandAddress(t)
		ips[newcomer.ByteString()] = attackerIP
		peers = append(peers, newcomer)
		if len(peers) <= limit {
			continue
		}
		victim, ok := libp2p.PickLightNodeToEvict(peers, ipOf, newcomer)
		if !ok {
			t.Fatal("no light node picked for eviction")
		}
		if victim.Equal(newcomer) {
			t.Fatal("newcomer picked for eviction")
		}
		for i, p := range peers {
			if p.Equal(victim) {
				peers = append(peers[:i], peers[i+1:]...)
				break
			}
		}
	}

	honest := 0
	for _, p := range peers {
		if ipOf(p) != attackerIP {
			honest++
		}
	}
	if honest < minHonestRemain {
		t.Fatalf("%d of %d light nodes on other IPs remain after %d connections from one IP, want at least %d", honest, limit, attackerConns, minHonestRemain)
	}
}

// TestLightNodeEvictionUnknownIPs checks the fallback when no peer IP is known.
func TestLightNodeEvictionUnknownIPs(t *testing.T) {
	t.Parallel()

	peers := []swarm.Address{swarm.RandAddress(t), swarm.RandAddress(t)}
	if _, ok := libp2p.PickLightNodeToEvict(peers, func(swarm.Address) string { return "" }, peers[1]); ok {
		t.Fatal("expected no pick without known IPs")
	}
}

// TestLightNodeEvictionGroupsIPv6Subnets guards against a host bypassing the
// per-source eviction by using a new IPv6 address for each connection: all
// addresses of one /56 subnet count as one source.
func TestLightNodeEvictionGroupsIPv6Subnets(t *testing.T) {
	t.Parallel()

	const (
		limit           = 100
		attackerConns   = 200
		minHonestRemain = limit - 2
	)

	ips := make(map[string]net.IP)
	sourceOf := func(a swarm.Address) string { return libp2p.IPSource(ips[a.ByteString()]) }

	var peers []swarm.Address
	for i := range limit {
		p := swarm.RandAddress(t)
		ips[p.ByteString()] = net.ParseIP(fmt.Sprintf("2001:db8:%x::1", i+1))
		peers = append(peers, p)
	}

	attackerSubnet := net.ParseIP("2001:db8:ffff:ff00::")
	for i := range attackerConns {
		newcomer := swarm.RandAddress(t)
		ip := make(net.IP, net.IPv6len)
		copy(ip, attackerSubnet)
		ip[7] = byte(i) // a different /64 inside the attacker's /56
		ip[15] = byte(i)
		ips[newcomer.ByteString()] = ip
		peers = append(peers, newcomer)
		if len(peers) <= limit {
			continue
		}
		victim, ok := libp2p.PickLightNodeToEvict(peers, sourceOf, newcomer)
		if !ok {
			t.Fatal("no light node picked for eviction")
		}
		for i, p := range peers {
			if p.Equal(victim) {
				peers = append(peers[:i], peers[i+1:]...)
				break
			}
		}
	}

	honest := 0
	for _, p := range peers {
		if !attackerSubnet.Equal(ips[p.ByteString()].Mask(net.CIDRMask(56, 128))) {
			honest++
		}
	}
	if honest < minHonestRemain {
		t.Fatalf("%d of %d light nodes on other subnets remain after %d connections from one /56, want at least %d", honest, limit, attackerConns, minHonestRemain)
	}
}

func TestIPSource(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		ip, want string
	}{
		{ip: "203.0.113.7", want: "203.0.113.7"},
		{ip: "::ffff:203.0.113.7", want: "203.0.113.7"},
		{ip: "2001:db8:1:2ff:aaaa::1", want: "2001:db8:1:200::"},
		{ip: "2001:db8:1:200::2", want: "2001:db8:1:200::"},
		{ip: "2001:db8:1:300::1", want: "2001:db8:1:300::"},
	} {
		if got := libp2p.IPSource(net.ParseIP(tc.ip)); got != tc.want {
			t.Errorf("IPSource(%s) = %s, want %s", tc.ip, got, tc.want)
		}
	}
}
