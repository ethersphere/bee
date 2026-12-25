// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pushsync

import (
	"time"

	"github.com/ethersphere/bee/v2/pkg/pushsync/pb"
)

// deeperReceiptWait is the longest time a forwarder holds back a shallow
// receipt.
const deeperReceiptWait = time.Second

// heldReceipt is the deepest receipt that a forwarder has got so far. The
// forwarder holds it back while a push to a deeper peer is in flight.
type heldReceipt struct {
	receipt *pb.Receipt
	po      uint8            // PO of its storer
	timeout <-chan time.Time // set once the receipt is held back
	since   time.Time        // start of that time
	result  string           // how that time ends, for the metric
}

// add keeps the receipt if its storer is deeper than the storer of the
// receipt kept so far.
func (h *heldReceipt) add(receipt *pb.Receipt, po uint8) {
	switch {
	case h.receipt == nil:
		h.receipt, h.po = receipt, po
	case po > h.po:
		h.receipt, h.po = receipt, po
		h.result = heldDeeper
	}
}

// hold starts the wait for a deeper receipt, once.
func (h *heldReceipt) hold() {
	if h.timeout == nil {
		h.timeout = time.After(deeperReceiptWait)
		h.since, h.result = time.Now(), heldSame
	}
}

// passOn returns the receipt for the upstream peer. If the receipt was held
// back, it records for how long and how that time ended.
func (ps *PushSync) passOn(h *heldReceipt) *pb.Receipt {
	if h.timeout != nil {
		ps.metrics.HeldReceiptTime.WithLabelValues(h.result).Observe(time.Since(h.since).Seconds())
	}
	return h.receipt
}
