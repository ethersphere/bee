// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node_test

import (
	"bytes"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/node"
	"github.com/ethersphere/bee/v2/pkg/postage"
	batchstoremock "github.com/ethersphere/bee/v2/pkg/postage/batchstore/mock"
)

// TestOpenStamping checks bee's own stamping state: the stamper store is in
// <data-dir>/stamperstore, readable only by its owner, and the stamp issuers
// are kept there across a restart.
func TestOpenStamping(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	params := node.StampingParams{Logger: log.Noop, DataDir: dataDir, Batches: batchstoremock.New(), ChainID: 1}
	batchID := bytes.Repeat([]byte{1}, 32)

	stamps, issuers, err := node.OpenStamping(params)
	if err != nil {
		t.Fatalf("OpenStamping: %v", err)
	}
	if err := issuers.Add(postage.NewStampIssuer("label", "", batchID, big.NewInt(1000), 20, 16, 10, true)); err != nil {
		t.Fatal(err)
	}
	// Bee closes the issuers first: that writes them to the store.
	if err := issuers.Close(); err != nil {
		t.Fatal(err)
	}
	if err := stamps.Close(); err != nil {
		t.Fatal(err)
	}

	if runtime.GOOS != "windows" {
		path := filepath.Join(dataDir, "stamperstore")
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}
		if got := fi.Mode().Perm(); got != 0o700 {
			t.Errorf("%s: got mode %O, want %O", path, got, 0o700)
		}
	}

	stamps, issuers, err = node.OpenStamping(params)
	if err != nil {
		t.Fatalf("OpenStamping again: %v", err)
	}
	t.Cleanup(func() {
		_ = issuers.Close()
		_ = stamps.Close()
	})
	got := issuers.StampIssuers()
	if len(got) != 1 || !bytes.Equal(got[0].ID(), batchID) || got[0].Label() != "label" || got[0].Depth() != 20 {
		t.Fatalf("issuers after a restart: %+v", got)
	}
}
