// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package libp2p

import (
	"github.com/libp2p/go-libp2p/core/connmgr"
	"github.com/libp2p/go-libp2p/core/control"
	"github.com/libp2p/go-libp2p/core/network"
	libp2ppeer "github.com/libp2p/go-libp2p/core/peer"
	ma "github.com/multiformats/go-multiaddr"
	manet "github.com/multiformats/go-multiaddr/net"
)

var _ connmgr.ConnectionGater = (*privateAddrDialGater)(nil)

// privateAddrDialGater refuses outbound dials to private addresses. libp2p
// consults it after resolving DNS names, so unlike a check on the address
// before dialing, it also covers names that resolve to private addresses.
type privateAddrDialGater struct{}

func (privateAddrDialGater) InterceptPeerDial(libp2ppeer.ID) bool { return true }

func (privateAddrDialGater) InterceptAddrDial(_ libp2ppeer.ID, addr ma.Multiaddr) bool {
	return !manet.IsPrivateAddr(addr)
}

func (privateAddrDialGater) InterceptAccept(network.ConnMultiaddrs) bool { return true }

func (privateAddrDialGater) InterceptSecured(network.Direction, libp2ppeer.ID, network.ConnMultiaddrs) bool {
	return true
}

func (privateAddrDialGater) InterceptUpgraded(network.Conn) (bool, control.DisconnectReason) {
	return true, 0
}
