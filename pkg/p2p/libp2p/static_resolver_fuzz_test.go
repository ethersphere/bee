// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package libp2p_test

import (
	"net"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/p2p/libp2p"
	ma "github.com/multiformats/go-multiaddr"
)

// FuzzStaticAddressResolver feeds arbitrary multiaddr bytes to the static NAT
// address resolver, which runs on the peer-supplied observed underlay during
// the handshake. It asserts the resolver never panics and that an accepted
// address resolves to a valid multiaddr.
func FuzzStaticAddressResolver(f *testing.F) {
	for _, s := range []string{
		"/ip4/127.0.0.1/tcp/7071",
		"/ip4/127.0.0.1/tcp/7071/p2p/16Uiu2HAkyyGKpjBiCkVqCKoJa6RzzZw9Nr7hGogsMPcdad1KyMmd",
		"/ip6/2001:db8::8a2e:370:7334/tcp/7071/p2p/16Uiu2HAkyyGKpjBiCkVqCKoJa6RzzZw9Nr7hGogsMPcdad1KyMmd",
		"/ip6/::/tcp/7071/tls/sni/0--0.example.libp2p.direct/ws",
		"/ip4/10.233.99.40/tcp/1635/tls/sni/10-233-99-40.k2k4r8nnyi7fa2p2t2fjfam2vdyk5esk1iwlfkdz1yezu56o0o0b966w.libp2p.direct/ws",
		"/ip4/10.233.99.40/tcp/1635/tls/sni/*.libp2p.direct/ws",
		"/ip4/127.0.0.1/udp/7071/quic-v1",
		"/dns4/example.com/tcp/7071/tls/sni/example.com/ws",
		"/unix//a/b/c",
		"/ip4/127.0.0.1/unix//a/b/c",
		"/ip4/127.0.0.1/tcp/7071/unix//a/b/c",
		"/tls/sni/example.com/ws",
		"/ip4/127.0.0.1",
		"/tcp/7071",
	} {
		addr, err := ma.NewMultiaddr(s)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(addr.Bytes())
	}
	f.Add([]byte{})
	f.Add([]byte{0x00})
	f.Add([]byte{0x35, 0x00, 0x06, 0x00, 0x01})                     // dns with empty value
	f.Add([]byte{0x36, 0x00, 0x06, 0x00, 0x01})                     // dns4 with empty value
	f.Add([]byte{0x04, 127, 0, 0, 1, 0x06})                         // tcp without port
	f.Add([]byte{0x04, 127, 0, 0, 1, 0x06, 0, 1, 0x90, 0x03, 0x00}) // unix with empty path

	lookupIP := func(host string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("192.168.1.34"), net.ParseIP("2001:db8::8a2e:370:1111")}, nil
	}

	natAddrs := []string{":30123", "192.168.1.34:", "192.168.1.34:30777", "[::1]:30777", "[::]:", "example.com:30777"}
	resolvers := make([]*libp2p.StaticAddressResolver, 0, len(natAddrs))
	for _, natAddr := range natAddrs {
		r, err := libp2p.NewStaticAddressResolver(natAddr, lookupIP)
		if err != nil {
			f.Fatal(err)
		}
		resolvers = append(resolvers, r)
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		addr, err := ma.NewMultiaddrBytes(data)
		if err != nil {
			return
		}

		for i, r := range resolvers {
			got, err := r.Resolve(addr)
			if err != nil {
				continue
			}
			if got == nil {
				t.Fatalf("nat addr %q: nil address without error for %s", natAddrs[i], addr)
			}
			if _, err := ma.NewMultiaddrBytes(got.Bytes()); err != nil {
				t.Fatalf("nat addr %q: resolved address %s of %s is invalid: %v", natAddrs[i], got, addr, err)
			}
		}
	})
}
