// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package status_test

import (
	"context"
	"encoding/json"
	"math"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/api"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/p2p/streamtest"
	"github.com/ethersphere/bee/v2/pkg/status"
	"github.com/ethersphere/bee/v2/pkg/status/internal/pb"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// TestPeerSnapshotNonFinitePullsyncRate guards against a peer reporting a
// pullsync rate that cannot be encoded as JSON, which would fail every API
// response that includes the peer's snapshot.
func TestPeerSnapshotNonFinitePullsyncRate(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		rate float64
	}{
		{name: "NaN", rate: math.NaN()},
		{name: "positive infinity", rate: math.Inf(1)},
		{name: "negative infinity", rate: math.Inf(-1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			sssMock := &statusSnapshotMock{&pb.Snapshot{
				BeeMode:      api.FullMode.String(),
				PullsyncRate: tc.rate,
			}}
			peersIterMock := new(topologyPeersIterNoopMock)

			peer1 := status.NewService(log.Noop, nil, peersIterMock, api.FullMode.String(), sssMock, sssMock, nil)
			peer1.SetSync(sssMock)

			recorder := streamtest.New(streamtest.WithProtocols(peer1.Protocol()))
			peer2 := status.NewService(log.Noop, recorder, peersIterMock, "", nil, nil, nil)

			ss, err := peer2.PeerSnapshot(context.Background(), swarm.RandAddress(t))
			if err != nil {
				t.Fatal(err)
			}
			if ss.PullsyncRate != 0 {
				t.Fatalf("got pullsync rate %v, want 0", ss.PullsyncRate)
			}
			if _, err := json.Marshal(struct{ Rate float64 }{ss.PullsyncRate}); err != nil {
				t.Fatalf("encode pullsync rate: %v", err)
			}
		})
	}
}
