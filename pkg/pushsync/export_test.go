// Copyright 2020 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pushsync

import (
	"github.com/ethersphere/bee/v2/pkg/pushsync/internal/firsthop"
	"github.com/ethersphere/bee/v2/pkg/pushsync/pb"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

var (
	ProtocolName    = protocolName
	ProtocolVersion = protocolVersion
	StreamName      = streamName
)

// CheckReceipt exposes the unexported receipt verification (signature recovery,
// overlay derivation, proximity and shallow-receipt logic) for fuzzing.
func (ps *PushSync) CheckReceipt(receipt *pb.Receipt) error {
	rad, err := ps.radius()
	if err != nil {
		return err
	}
	_, err = ps.checkReceipt(receipt, swarm.ZeroAddress, rad)
	return err
}

// Tolerated exposes the rule for tolerated shallow receipts.
func (ps *PushSync) Tolerated(receipt *pb.Receipt, po, r uint8) bool {
	return ps.tolerated(receipt, po, r)
}

// FirstHops returns the first-hop memory.
func (ps *PushSync) FirstHops() *firsthop.Memory { return ps.firstHops }

func (ps *PushSync) FirstHopCount(source, result string) float64 {
	return counterValue(ps.metrics.FirstHop.WithLabelValues(source, result))
}

func (ps *PushSync) FwdOutCount() float64 {
	return counterValue(ps.metrics.FwdOut)
}

func (ps *PushSync) InflightRejectedCount() float64 {
	return counterValue(ps.metrics.InflightRejected)
}

// InflightLen returns the number of keys held in the inflight map.
func (ps *PushSync) InflightLen() int {
	ps.inflightChunks.mu.Lock()
	defer ps.inflightChunks.mu.Unlock()
	return len(ps.inflightChunks.cur)
}

func counterValue(c prometheus.Counter) float64 {
	var m dto.Metric
	if err := c.Write(&m); err != nil {
		return -1
	}
	return m.GetCounter().GetValue()
}
