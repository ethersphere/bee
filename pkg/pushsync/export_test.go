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

const DeeperReceiptWait = deeperReceiptWait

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

// HeldReceipts returns the number of receipts that the node held back as a
// forwarder with the given result.
func (ps *PushSync) HeldReceipts(result string) uint64 {
	var m dto.Metric
	if err := ps.metrics.HeldReceiptTime.WithLabelValues(result).(prometheus.Histogram).Write(&m); err != nil {
		return 0
	}
	return m.GetHistogram().GetSampleCount()
}
