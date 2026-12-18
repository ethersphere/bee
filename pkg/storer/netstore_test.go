// Copyright 2023 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storer_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/pusher"
	"github.com/ethersphere/bee/v2/pkg/pushsync"
	"github.com/ethersphere/bee/v2/pkg/retrieval"
	storage "github.com/ethersphere/bee/v2/pkg/storage"
	chunktesting "github.com/ethersphere/bee/v2/pkg/storage/testing"
	storer "github.com/ethersphere/bee/v2/pkg/storer"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/topology"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

type testRetrieval struct {
	fn func(swarm.Address) (swarm.Chunk, error)
}

func (t *testRetrieval) RetrieveChunk(_ context.Context, address swarm.Address, _ swarm.Address) (swarm.Chunk, error) {
	return t.fn(address)
}

func testNetStore(t *testing.T, newStorer func(r retrieval.Interface) (*storer.DB, error)) {
	t.Helper()

	t.Run("direct upload", func(t *testing.T) {
		t.Parallel()

		t.Run("commit", func(t *testing.T) {
			t.Parallel()

			chunks := chunktesting.GenerateTestRandomChunks(10)

			lstore, err := newStorer(nil)
			if err != nil {
				t.Fatal(err)
			}

			session := lstore.DirectUpload()

			count := 0
			quit := make(chan struct{})
			t.Cleanup(func() { close(quit) })
			go func() {
				for {
					select {
					case op := <-lstore.PusherFeed():
						found := slices.ContainsFunc(chunks, op.Chunk.Equal)
						if !found {
							op.Err <- fmt.Errorf("incorrect chunk for push: have %s", op.Chunk.Address())
							continue
						}
						count++
						op.Err <- nil
					case <-quit:
						return
					}
				}
			}()

			for _, ch := range chunks {
				err := session.Put(context.TODO(), ch)
				if err != nil {
					t.Fatalf("session.Put(...): unexpected error: %v", err)
				}
			}

			err = session.Done(chunks[0].Address())
			if err != nil {
				t.Fatalf("session.Done(): unexpected error: %v", err)
			}

			if count != 10 {
				t.Fatalf("unexpected no of pusher ops want 10 have %d", count)
			}

			verifyChunks(t, lstore.Storage(), chunks, false)
		})

		t.Run("pusher error", func(t *testing.T) {
			t.Parallel()

			chunks := chunktesting.GenerateTestRandomChunks(10)

			lstore, err := newStorer(nil)
			if err != nil {
				t.Fatal(err)
			}

			session := lstore.DirectUpload()

			count := 0
			quit := make(chan struct{})
			t.Cleanup(func() { close(quit) })
			wantErr := errors.New("dummy error")
			go func() {
				for {
					select {
					case op := <-lstore.PusherFeed():
						found := slices.ContainsFunc(chunks, op.Chunk.Equal)
						if !found {
							op.Err <- fmt.Errorf("incorrect chunk for push: have %s", op.Chunk.Address())
							continue
						}
						count++
						if count >= 5 {
							op.Err <- wantErr
						} else {
							op.Err <- nil
						}
					case <-quit:
						return
					}
				}
			}()

			for _, ch := range chunks {
				err := session.Put(context.TODO(), ch)
				if err != nil && !errors.Is(err, wantErr) {
					t.Fatalf("session.Put(...): unexpected error: %v", err)
				}
			}

			err = session.Cleanup()
			if err != nil {
				t.Fatalf("session.Cleanup(): unexpected error: %v", err)
			}

			verifyChunks(t, lstore.Storage(), chunks, false)
		})

		t.Run("context cancellation", func(t *testing.T) {
			t.Parallel()

			chunks := chunktesting.GenerateTestRandomChunks(10)

			lstore, err := newStorer(nil)
			if err != nil {
				t.Fatal(err)
			}

			session := lstore.DirectUpload()

			ctx, cancel := context.WithCancel(context.Background())

			count := 0
			go func() {
				<-lstore.PusherFeed()
				count++
				cancel()
			}()

			for _, ch := range chunks {
				err := session.Put(ctx, ch)
				if err != nil && !errors.Is(err, context.Canceled) {
					t.Fatalf("session.Put(...): unexpected error: have %v", err)
				}
			}

			err = session.Cleanup()
			if err != nil {
				t.Fatalf("session.Cleanup(): unexpected error: %v", err)
			}

			if count != 1 {
				t.Fatalf("unexpected no of pusher ops want 5 have %d", count)
			}

			verifyChunks(t, lstore.Storage(), chunks, false)
		})

		t.Run("shallow receipt retry", func(t *testing.T) {
			t.Parallel()

			chunk := chunktesting.GenerateTestRandomChunk()

			lstore, err := newStorer(nil)
			if err != nil {
				t.Fatal(err)
			}

			count := 3
			go func() {
				for op := range lstore.PusherFeed() {
					if !op.Chunk.Equal(chunk) {
						op.Err <- fmt.Errorf("incorrect chunk for push: have %s", op.Chunk.Address())
						continue
					}
					if count > 0 {
						count--
						op.Err <- pushsync.ErrShallowReceipt
					} else {
						op.Err <- nil
					}
				}
			}()

			session := lstore.DirectUpload()

			err = session.Put(context.Background(), chunk)
			if err != nil {
				t.Fatalf("session.Put(...): unexpected error: %v", err)
			}

			err = session.Done(chunk.Address())
			if err != nil {
				t.Fatalf("session.Done(): unexpected error: %v", err)
			}

			if count != 0 {
				t.Fatalf("unexpected no of pusher ops want 0 have %d", count)
			}
		})

		t.Run("could not sync", func(t *testing.T) {
			t.Parallel()

			chunk := chunktesting.GenerateTestRandomChunk()

			lstore, err := newStorer(nil)
			if err != nil {
				t.Fatal(err)
			}

			// the pusher gives up after a few shallow receipts; the upload
			// must end with an error instead of retrying forever
			shallow := 3
			go func() {
				for op := range lstore.PusherFeed() {
					if shallow > 0 {
						shallow--
						op.Err <- pushsync.ErrShallowReceipt
					} else {
						op.Err <- pusher.ErrCouldNotSync
					}
				}
			}()

			session := lstore.DirectUpload()

			err = session.Put(context.Background(), chunk)
			if err != nil {
				t.Fatalf("session.Put(...): unexpected error: %v", err)
			}

			err = session.Done(chunk.Address())
			if !errors.Is(err, pusher.ErrCouldNotSync) {
				t.Fatalf("session.Done(): got %v, want %v", err, pusher.ErrCouldNotSync)
			}
		})

		t.Run("single chunk", func(t *testing.T) {
			t.Parallel()

			receipt := &pushsync.Receipt{Signature: []byte{1}, Nonce: []byte{2}, StorageRadius: 3}
			tests := []struct {
				name    string
				reply   func(op *pusher.Op) error
				want    storer.DirectUploadResult
				wantErr error
			}{
				{
					name: "receipt after a shallow receipt",
					reply: func() func(op *pusher.Op) error {
						shallow := true
						return func(op *pusher.Op) error {
							if shallow {
								shallow = false
								op.Receipt = &pushsync.Receipt{}
								return pushsync.ErrShallowReceipt
							}
							op.Receipt = receipt
							return nil
						}
					}(),
					want: storer.DirectUploadResult{Receipt: receipt},
				},
				{
					name: "receipt after the same chunk was in flight",
					reply: func() func(op *pusher.Op) error {
						inFlight := true
						return func(op *pusher.Op) error {
							if inFlight {
								inFlight = false
								op.InFlight = true
								return nil
							}
							op.Receipt = receipt
							return nil
						}
					}(),
					want: storer.DirectUploadResult{Receipt: receipt},
				},
				{
					name:  "stored by the node",
					reply: func(op *pusher.Op) error { op.Stored = true; return nil },
					want:  storer.DirectUploadResult{Stored: true},
				},
				{
					name:    "could not sync",
					reply:   func(*pusher.Op) error { return pusher.ErrCouldNotSync },
					wantErr: pusher.ErrCouldNotSync,
				},
				{
					// No waiting for peers, unlike a DirectUpload session.
					name:    "no peers",
					reply:   func(*pusher.Op) error { return topology.ErrNotFound },
					wantErr: topology.ErrNotFound,
				},
			}
			for _, tc := range tests {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()

					chunk := chunktesting.GenerateTestRandomChunk()
					lstore, err := newStorer(nil)
					if err != nil {
						t.Fatal(err)
					}
					go func() {
						for op := range lstore.PusherFeed() {
							if !op.Chunk.Equal(chunk) || !op.Direct {
								op.Err <- fmt.Errorf("unexpected push of %s (direct %t)", op.Chunk.Address(), op.Direct)
								continue
							}
							op.Err <- tc.reply(op)
						}
					}()

					got, err := lstore.DirectUploadChunk(context.Background(), chunk)
					if !errors.Is(err, tc.wantErr) {
						t.Fatalf("got error %v, want %v", err, tc.wantErr)
					}
					if got.Receipt != tc.want.Receipt || got.Stored != tc.want.Stored {
						t.Fatalf("got %+v, want %+v", got, tc.want)
					}
					status := "success"
					if tc.wantErr != nil {
						status = "failure"
					}
					calls, timed := directUploadMetrics(t, lstore)
					if want := map[string]uint64{status: 1}; !maps.Equal(calls, want) || timed != 1 {
						t.Fatalf("got calls %v, %d timed, want %v, 1 timed", calls, timed, want)
					}
				})
			}

			t.Run("canceled", func(t *testing.T) {
				t.Parallel()

				lstore, err := newStorer(nil)
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				// Nobody reads the pusher feed: the call must not block.
				_, err = lstore.DirectUploadChunk(ctx, chunktesting.GenerateTestRandomChunk())
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("got %v, want %v", err, context.Canceled)
				}
			})

			t.Run("in flight until the caller gives up", func(t *testing.T) {
				t.Parallel()

				lstore, err := newStorer(nil)
				if err != nil {
					t.Fatal(err)
				}
				// The caller gives up once the chunk was submitted again, so
				// the test doesn't depend on how fast the runner is; the
				// timeout only stops a hang.
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				var submits atomic.Int32
				go func() {
					for op := range lstore.PusherFeed() {
						if submits.Add(1) == 2 {
							cancel()
						}
						op.InFlight = true
						op.Err <- nil
					}
				}()
				got, err := lstore.DirectUploadChunk(ctx, chunktesting.GenerateTestRandomChunk())
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("got %+v, %v, want %v", got, err, context.Canceled)
				}
				if n := submits.Load(); n < 2 {
					t.Fatalf("submitted %d times, want the chunk submitted again", n)
				}
			})
		})

		t.Run("download", func(t *testing.T) {
			t.Parallel()

			t.Run("with cache", func(t *testing.T) {
				t.Parallel()

				chunks := chunktesting.GenerateTestRandomChunks(10)

				lstore, err := newStorer(&testRetrieval{fn: func(address swarm.Address) (swarm.Chunk, error) {
					for _, ch := range chunks[5:] {
						if ch.Address().Equal(address) {
							return ch, nil
						}
					}
					return nil, storage.ErrNotFound
				}})
				if err != nil {
					t.Fatal(err)
				}

				// Add some chunks to Cache to simulate local retrieval.
				for idx, ch := range chunks {
					if idx < 5 {
						err := lstore.Cache().Put(context.TODO(), ch)
						if err != nil {
							t.Fatalf("cache.Put(...): unexpected error: %v", err)
						}
					} else {
						break
					}
				}

				getter := lstore.Download(true)

				for idx, ch := range chunks {
					readCh, err := getter.Get(context.TODO(), ch.Address())
					if err != nil {
						t.Fatalf("download.Get(...): unexpected error: %v idx %d", err, idx)
					}
					if !readCh.Equal(ch) {
						t.Fatalf("incorrect chunk read: address %s", readCh.Address())
					}
				}

				t.Cleanup(lstore.WaitForBgCacheWorkers())

				// After download is complete all chunks should be in the local storage.
				verifyChunks(t, lstore.Storage(), chunks, true)
			})
		})

		t.Run("no cache", func(t *testing.T) {
			t.Parallel()

			chunks := chunktesting.GenerateTestRandomChunks(10)

			lstore, err := newStorer(&testRetrieval{fn: func(address swarm.Address) (swarm.Chunk, error) {
				for _, ch := range chunks[5:] {
					if ch.Address().Equal(address) {
						return ch, nil
					}
				}
				return nil, storage.ErrNotFound
			}})
			if err != nil {
				t.Fatal(err)
			}

			// Add some chunks to Cache to simulate local retrieval.
			for idx, ch := range chunks {
				if idx < 5 {
					err := lstore.Cache().Put(context.TODO(), ch)
					if err != nil {
						t.Fatalf("cache.Put(...): unexpected error: %v", err)
					}
				} else {
					break
				}
			}

			getter := lstore.Download(false)

			for _, ch := range chunks {
				readCh, err := getter.Get(context.TODO(), ch.Address())
				if err != nil {
					t.Fatalf("download.Get(...): unexpected error: %v", err)
				}
				if !readCh.Equal(ch) {
					t.Fatalf("incorrect chunk read: address %s", readCh.Address())
				}
			}

			// only the chunks that were already in cache should be present
			verifyChunks(t, lstore.Storage(), chunks[:5], true)
			verifyChunks(t, lstore.Storage(), chunks[5:], false)
		})
	})
}

func TestNetStore(t *testing.T) {
	t.Parallel()

	t.Run("inmem", func(t *testing.T) {
		t.Parallel()

		testNetStore(t, func(r retrieval.Interface) (*storer.DB, error) {
			opts := dbTestOps(swarm.RandAddress(t), 0, nil, nil, time.Second)
			opts.CacheCapacity = 100

			db, err := storer.New(context.Background(), "", opts)
			if err == nil {
				db.SetRetrievalService(r)
			}
			return db, err
		})
	})
	t.Run("disk", func(t *testing.T) {
		t.Parallel()

		testNetStore(t, func(r retrieval.Interface) (*storer.DB, error) {
			opts := dbTestOps(swarm.RandAddress(t), 0, nil, nil, time.Second)

			db, err := diskStorer(t, opts)()
			if err == nil {
				db.SetRetrievalService(r)
			}
			return db, err
		})
	})
}

// directUploadMetrics returns the netstore's DirectUploadChunk calls by
// status, and how many were timed.
func directUploadMetrics(t *testing.T, db *storer.DB) (map[string]uint64, uint64) {
	t.Helper()
	reg := prometheus.NewRegistry()
	reg.MustRegister(db.Metrics()...)
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	labels := func(m *dto.Metric) map[string]string {
		l := make(map[string]string)
		for _, p := range m.GetLabel() {
			l[p.GetName()] = p.GetValue()
		}
		return l
	}
	calls := make(map[string]uint64)
	var timed uint64
	for _, f := range families {
		for _, m := range f.GetMetric() {
			l := labels(m)
			if l["component"] != "netstore" || l["method"] != "DirectUploadChunk" {
				continue
			}
			switch f.GetName() {
			case "bee_localstore_method_calls":
				calls[l["status"]] += uint64(m.GetCounter().GetValue())
			case "bee_localstore_method_calls_duration":
				timed += m.GetHistogram().GetSampleCount()
			}
		}
	}
	return calls, timed
}
