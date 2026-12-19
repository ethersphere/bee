// Copyright 2020 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pushsync

import (
	m "github.com/ethersphere/bee/v2/pkg/metrics"
	"github.com/prometheus/client_golang/prometheus"
)

const statusLabel = "status"

// Results of the time a forwarder held a receipt back.
const (
	heldDeeper  = "deeper"  // the receipt of a deeper storer was passed on
	heldSame    = "same"    // no deeper receipt came, the held one was passed on
	heldTimeout = "timeout" // deeperReceiptWait ended
)

type metrics struct {
	TotalSent               prometheus.Counter
	TotalReceived           prometheus.Counter
	TotalHandlerErrors      prometheus.Counter
	TotalRequests           prometheus.Counter
	TotalSendAttempts       prometheus.Counter
	TotalFailedSendAttempts prometheus.Counter
	TotalOutgoing           prometheus.Counter
	TotalOutgoingErrors     prometheus.Counter
	InvalidStampErrors      prometheus.Counter
	StampValidationTime     *prometheus.HistogramVec
	Forwarder               prometheus.Counter
	Storer                  prometheus.Counter
	TotalHandlerTime        *prometheus.HistogramVec
	PushToPeerTime          *prometheus.HistogramVec
	HeldReceiptTime         *prometheus.HistogramVec
	ReceiptDepth            *prometheus.CounterVec
	ShallowReceiptDepth     *prometheus.CounterVec
	ShallowReceipt          prometheus.Counter
	OverdraftRefresh        prometheus.Counter
	OutOfDepthStoring       prometheus.Counter
	InflightRejected        prometheus.Counter
	OriginNoPeersLeft       prometheus.Counter
	FirstHop                *prometheus.CounterVec
	FirstHopRecords         prometheus.GaugeFunc
	FirstHopNeighborhoods   prometheus.GaugeFunc
	FwdOut                  prometheus.Counter
}

// newMetrics takes the function that returns the number of neighborhoods and
// the number of records of the first-hop memory.
func newMetrics(firstHopSize func() (neighborhoods, records int)) metrics {
	subsystem := "pushsync"

	heldReceiptTime := prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "held_receipt_time",
			Help:      "Histogram for time a forwarder held back a receipt of a storer below its radius while a push to a deeper peer was in flight, by result (deeper, same, timeout).",
		}, []string{"result"},
	)
	// every result is exported from the start, so that a rate counts its
	// first observation
	for _, result := range []string{heldDeeper, heldSame, heldTimeout} {
		heldReceiptTime.WithLabelValues(result)
	}

	return metrics{
		TotalSent: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "total_sent",
			Help:      "Total chunks sent.",
		}),
		TotalReceived: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "total_received",
			Help:      "Total chunks received.",
		}),
		TotalHandlerErrors: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "total_handler_errors",
			Help:      "Total no of error occurred while handling an incoming delivery (either while storing or forwarding).",
		}),
		TotalRequests: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "total_requests",
			Help:      "Total no of requests to push a chunk into the network (from origin nodes or not).",
		}),
		TotalSendAttempts: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "total_send_attempts",
			Help:      "Total no of attempts to push chunk.",
		}),
		TotalFailedSendAttempts: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "total_failed_send_attempts",
			Help:      "Total no of failed attempts to push chunk.",
		}),
		TotalOutgoing: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "total_outgoing",
			Help:      "Total no of chunks requested to be synced (calls on exported PushChunkToClosest)",
		}),
		TotalOutgoingErrors: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "total_outgoing_errors",
			Help:      "Total no of errors of entire operation to sync a chunk (multiple attempts included)",
		}),
		InvalidStampErrors: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "invalid_stamps",
			Help:      "No of invalid stamp errors.",
		}),
		StampValidationTime: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "stamp_validation_time",
			Help:      "Time taken to validate stamps.",
		}, []string{statusLabel}),
		Forwarder: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "forwarder",
			Help:      "No of times the peer is a forwarder node.",
		}),
		Storer: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "storer",
			Help:      "No of times the peer is a storer node.",
		}),
		TotalHandlerTime: prometheus.NewHistogramVec(
			prometheus.HistogramOpts{
				Namespace: m.Namespace,
				Subsystem: subsystem,
				Name:      "total_handler_time",
				Help:      "Histogram for time taken for the handler.",
			}, []string{statusLabel},
		),
		PushToPeerTime: prometheus.NewHistogramVec(
			prometheus.HistogramOpts{
				Namespace: m.Namespace,
				Subsystem: subsystem,
				Name:      "push_peer_time",
				Help:      "Histogram for time taken to push a chunk to a peer.",
			}, []string{statusLabel},
		),
		HeldReceiptTime: heldReceiptTime,
		ShallowReceiptDepth: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Namespace: m.Namespace,
				Subsystem: subsystem,
				Name:      "shallow_receipt_depth",
				Help:      "Counter of shallow receipts received at different depths.",
			},
			[]string{"depth"},
		),
		ShallowReceipt: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "shallow_receipt",
			Help:      "Total shallow receipts.",
		}),
		ReceiptDepth: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Namespace: m.Namespace,
				Subsystem: subsystem,
				Name:      "receipt_depth",
				Help:      "Counter of receipts received at different depths.",
			},
			[]string{"depth"},
		),
		OverdraftRefresh: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "overdraft_refresh",
			Help:      "Total number of times peers were skipped due to overdraft, requiring a wait to refresh balance.",
		}),
		OutOfDepthStoring: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "out_of_depth_storing",
			Help:      "Total number of times a chunk was refused because it was outside the neighborhood (ErrWantSelf with proximity < radius).",
		}),
		InflightRejected: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "inflight_rejected",
			Help:      "Total number of deliveries refused because the same chunk and stamp was already being forwarded by this node: forwarding loops, and copies arriving by another route at the same time.",
		}),
		OriginNoPeersLeft: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "origin_no_peers_left",
			Help:      "Total number of pushes given up by an origin outside the chunk's neighborhood because every peer was already tried or skipped.",
		}),
		FirstHop: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Namespace: m.Namespace,
				Subsystem: subsystem,
				Name:      "first_hop_total",
				Help:      "Results of origin pushes by the reason the first hop was picked (probe, known_valid, unknown, paused) and the result (valid, shallow, error).",
			},
			[]string{"source", "result"},
		),
		FirstHopRecords: prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "first_hop_records",
			Help:      "Number of records in the first-hop memory of an origin.",
		}, func() float64 {
			_, records := firstHopSize()
			return float64(records)
		}),
		FirstHopNeighborhoods: prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "first_hop_neighborhoods",
			Help:      "Number of neighborhoods in the first-hop memory of an origin.",
		}, func() float64 {
			neighborhoods, _ := firstHopSize()
			return float64(neighborhoods)
		}),
		FwdOut: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "chunk_forward_out",
			Help:      "Total number of times a chunk was attempted to be forwarded out and away from a closer peer",
		}),
	}
}

func (s *PushSync) Metrics() []prometheus.Collector {
	return m.PrometheusCollectorsFromFields(s.metrics)
}
