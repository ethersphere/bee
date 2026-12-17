// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package reserve_test

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/log"
	postagetesting "github.com/ethersphere/bee/v2/pkg/postage/testing"
	"github.com/ethersphere/bee/v2/pkg/sharky"
	"github.com/ethersphere/bee/v2/pkg/storage/leveldbstore"
	chunk "github.com/ethersphere/bee/v2/pkg/storage/testing"
	"github.com/ethersphere/bee/v2/pkg/storer/internal/reserve"
	"github.com/ethersphere/bee/v2/pkg/storer/internal/transaction"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	kademlia "github.com/ethersphere/bee/v2/pkg/topology/mock"
)

type dirFS struct{ basedir string }

func (d *dirFS) Open(path string) (fs.File, error) {
	return os.OpenFile(filepath.Join(d.basedir, path), os.O_RDWR|os.O_CREATE, 0o644)
}

// TestStampCollisionsDoNotDeadlock guards against two Puts that each replace
// the other's chunk locking the two chunk addresses in opposite order. Chunk
// A holds an index of batch2 and chunk B the same index of batch1, then A is
// put under batch1 while B is put under batch2. The batch and bin locks
// differ, so only the chunk lock order keeps the two apart.
//
// The storage is transaction.NewStorage, as the in-memory test storage does
// not take chunk locks.
func TestStampCollisionsDoNotDeadlock(t *testing.T) {
	t.Parallel()

	const rounds = 50

	for range rounds {
		ctx := context.Background()
		baseAddr := swarm.RandAddress(t)

		sharkyStore, err := sharky.New(&dirFS{basedir: t.TempDir()}, 32, swarm.SocMaxChunkSize)
		if err != nil {
			t.Fatal(err)
		}
		ldb, _, err := leveldbstore.New("", nil)
		if err != nil {
			t.Fatal(err)
		}
		ts := transaction.NewStorage(sharkyStore, ldb)
		t.Cleanup(func() { _ = ts.Close() })

		r, err := reserve.New(baseAddr, ts, 0, kademlia.NewTopologyDriver(), log.Noop)
		if err != nil {
			t.Fatal(err)
		}

		batch1 := postagetesting.MustNewBatch()
		batch2 := postagetesting.MustNewBatch()
		chA := chunk.GenerateTestRandomChunkAt(t, baseAddr, 0)
		chB := chunk.GenerateTestRandomChunkAt(t, baseAddr, 1)

		if err := r.Put(ctx, chB.WithStamp(postagetesting.MustNewFields(batch1.ID, 0, 1))); err != nil {
			t.Fatal(err)
		}
		if err := r.Put(ctx, chA.WithStamp(postagetesting.MustNewFields(batch2.ID, 0, 1))); err != nil {
			t.Fatal(err)
		}

		start := make(chan struct{})
		errs := make(chan error, 2)
		go func() {
			<-start
			errs <- r.Put(ctx, chA.WithStamp(postagetesting.MustNewFields(batch1.ID, 0, 2)))
		}()
		go func() {
			<-start
			errs <- r.Put(ctx, chB.WithStamp(postagetesting.MustNewFields(batch2.ID, 0, 2)))
		}()
		close(start)

		deadline := time.After(5 * time.Second)
		for range 2 {
			select {
			case err := <-errs:
				if err != nil {
					t.Fatal(err)
				}
			case <-deadline:
				t.Fatal("concurrent Puts replacing each other's chunk deadlocked")
			}
		}
	}
}
