// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package p2p_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	ma "github.com/multiformats/go-multiaddr"
	madns "github.com/multiformats/go-multiaddr-dns"

	"github.com/ethersphere/bee/v2/pkg/p2p"
)

// TestDiscoverBoundsDNSRecursion guards against unbounded recursion through
// dnsaddr records. Discover followed nested records with no depth limit or
// visited set, so a self-referential record overflowed the goroutine stack: a
// fatal error recover cannot catch, reachable from the default bootnodes.
func TestDiscoverBoundsDNSRecursion(t *testing.T) {
	t.Parallel()

	// chain-0 -> chain-1 -> ... -> chain-19: deeper than any real bootnode.
	chain := make(map[string][]string)
	for i := range 20 {
		chain[fmt.Sprintf("_dnsaddr.chain-%d.test", i)] = []string{fmt.Sprintf("dnsaddr=/dnsaddr/chain-%d.test", i+1)}
	}

	// A tree of distinct names, 16 wide and 5 deep, ending in real
	// addresses: within the depth limit, but over a million lookups.
	fan := make(map[string][]string)
	var grow func(name string, level int)
	grow = func(name string, level int) {
		key := "_dnsaddr." + name + ".test"
		if level == 5 {
			fan[key] = []string{"dnsaddr=/ip4/127.0.0.1/tcp/1634"}
			return
		}
		for i := range 16 {
			child := fmt.Sprintf("%s-%d", name, i)
			fan[key] = append(fan[key], "dnsaddr=/dnsaddr/"+child+".test")
			grow(child, level+1)
		}
	}
	grow("wide", 0)

	for _, tc := range []struct {
		name    string
		txt     map[string][]string
		start   string
		wantErr error
	}{
		{
			name:  "self reference",
			txt:   map[string][]string{"_dnsaddr.loop.test": {"dnsaddr=/dnsaddr/loop.test"}},
			start: "/dnsaddr/loop.test",
		},
		{
			// Ten records all pointing back at the same name must resolve it
			// once, not once per record.
			name:  "fan out",
			txt:   map[string][]string{"_dnsaddr.fan.test": strings.Split(strings.Repeat("dnsaddr=/dnsaddr/fan.test,", 10), ",")[:10]},
			start: "/dnsaddr/fan.test",
		},
		{
			name:    "deep chain",
			txt:     chain,
			start:   "/dnsaddr/chain-0.test",
			wantErr: p2p.ErrDiscoverDepth,
		},
		{
			name:    "wide tree of distinct names",
			txt:     fan,
			start:   "/dnsaddr/wide.test",
			wantErr: p2p.ErrDiscoverLookups,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			resolver, err := madns.NewResolver(madns.WithDefaultResolver(&madns.MockResolver{TXT: tc.txt}))
			if err != nil {
				t.Fatal(err)
			}
			addr, err := ma.NewMultiaddr(tc.start)
			if err != nil {
				t.Fatal(err)
			}

			done := make(chan error, 1)
			go func() {
				_, err := p2p.DiscoverWithResolver(context.Background(), resolver, addr, func(ma.Multiaddr) (bool, error) {
					return false, nil
				})
				done <- err
			}()

			select {
			case err := <-done:
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("got error %v, want %v", err, tc.wantErr)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("Discover did not terminate")
			}
		})
	}
}
