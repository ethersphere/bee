// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package api_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/api"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/postage"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

type countingStamper struct{ stamps int }

func (c *countingStamper) Stamp(swarm.Address, swarm.Address) (*postage.Stamp, error) {
	c.stamps++
	return postage.NewStamp([]byte{1}, nil, nil, nil), nil
}

func (c *countingStamper) BatchId() []byte { return []byte{0xab} }

// TestNodeStamperLogs checks the line programs that embed the node look for
// to find requests stamped by bee's API: logged once, at the first stamp,
// not when the stamper is made.
func TestNodeStamperLogs(t *testing.T) {
	t.Parallel()

	const line = `"msg"="api stamping with the node key" "batch_id"="ab"`
	var buf bytes.Buffer
	inner := &countingStamper{}
	stamper := api.NodeStamper(log.NewLogger("test", log.WithSink(&buf), log.WithVerbosity(log.VerbosityDebug)), inner)
	if strings.Contains(buf.String(), line) {
		t.Fatalf("logged before any stamp: %s", buf.String())
	}
	for range 3 {
		if _, err := stamper.Stamp(swarm.RandAddress(t), swarm.RandAddress(t)); err != nil {
			t.Fatal(err)
		}
	}
	if inner.stamps != 3 {
		t.Fatalf("stamped %d chunks, want 3", inner.stamps)
	}
	if n := strings.Count(buf.String(), line); n != 1 {
		t.Fatalf("logged %d times, want once: %s", n, buf.String())
	}
}
