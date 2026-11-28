// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package bps

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/bps/pb"
	"github.com/ethersphere/bee/v2/pkg/cac"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/p2p"
	"github.com/ethersphere/bee/v2/pkg/p2p/protobuf"
	"github.com/ethersphere/bee/v2/pkg/soc"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// memberOf returns the cohort's member declaring owner.
func (e *flushEnv) memberOf(owner []byte) (*cohort, *member) {
	e.t.Helper()
	key, err := e.spec.Marshal()
	if err != nil {
		e.t.Fatal(err)
	}
	e.svc.mtx.Lock()
	co := e.svc.cohorts[string(key)]
	e.svc.mtx.Unlock()
	if co == nil {
		e.t.Fatal("no live cohort")
	}
	co.mtx.Lock()
	defer co.mtx.Unlock()
	for m := range co.attached {
		if bytes.Equal(m.owner, owner) {
			return co, m
		}
	}
	e.t.Fatal("no such member")
	return nil, nil
}

// TestRequestsEndAStreamOnce: any number of requests to close and to reset a
// stream, from any number of goroutines, end it exactly once — closed or
// reset, never both — and never block or panic.
func TestRequestsEndAStreamOnce(t *testing.T) {
	t.Parallel()
	e := newFlushEnv(t, Options{FlushTimeout: 300 * time.Millisecond})
	admin := e.join(e.admin, e.spec.Principal)
	admin.mustSend(pb.Kind_AUTH, 0, nil)
	_, other := newSigner(t)
	sub := e.join(nil, other)
	co, m := e.memberOf(other)

	var wg sync.WaitGroup
	for i := range 64 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			co.mtx.Lock()
			defer co.mtx.Unlock()
			if i%2 == 0 {
				m.requestClose()
				return
			}
			m.requestReset()
		}()
	}
	wg.Wait()
	waitClosed(t, sub.done, "the stream's handler did not return")
	if resets, closes := sub.st.ended(); resets+closes != 1 {
		t.Fatalf("the stream was ended %d times (resets %d, closes %d)", resets+closes, resets, closes)
	}
	// asking a stream that has ended changes nothing either
	co.mtx.Lock()
	m.requestClose()
	m.requestReset()
	co.mtx.Unlock()
	notClosed(t, admin.st.reset, "the admin's stream reset")
}

// TestLeave: when its streams end, a cohort leaves nothing behind — no member,
// no stream count of the peer, no cohort.
func TestLeave(t *testing.T) {
	t.Parallel()
	e := newFlushEnv(t, Options{})
	admin := e.join(e.admin, e.spec.Principal)
	admin.mustSend(pb.Kind_AUTH, 0, nil)
	_, other := newSigner(t)
	sub := e.join(nil, other)

	admin.mustSend(pb.Kind_EOS, 0, nil)
	waitClosed(t, admin.done, "the admin's handler did not return")
	waitClosed(t, sub.done, "the subscriber's handler did not return")
	e.svc.mtx.Lock()
	defer e.svc.mtx.Unlock()
	if len(e.svc.cohorts) != 0 || len(e.svc.peers) != 0 {
		t.Fatalf("left behind: %d cohorts, %d peers", len(e.svc.cohorts), len(e.svc.peers))
	}
}

// TestServiceClose: Close resets every stream and refuses later joins, and a
// second Close does nothing.
func TestServiceClose(t *testing.T) {
	t.Parallel()
	e := newFlushEnv(t, Options{})
	admin := e.join(e.admin, e.spec.Principal)
	admin.mustSend(pb.Kind_AUTH, 0, nil)
	_, other := newSigner(t)
	sub := e.join(nil, other)

	if err := e.svc.Close(); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Close(); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, admin.st.reset, "the admin's stream was not reset")
	waitClosed(t, sub.st.reset, "the subscriber's stream was not reset")
	waitClosed(t, sub.done, "the subscriber's handler did not return")
	co, m, _, err := e.svc.join(swarm.RandAddress(t), &pb.Join{Cohort: e.spec, Owner: other})
	if !errors.Is(err, errSessionClosed) || co != nil || m != nil {
		t.Fatalf("join after Close: got %v, want %v", err, errSessionClosed)
	}
}

// singleStream is a streamer that opens the one stream the test drives.
type singleStream struct{ st *flushStream }

func (s singleStream) NewStream(context.Context, swarm.Address, p2p.Headers, string, string, string) (p2p.Stream, error) {
	return s.st, nil
}

// TestSessionEnd: a session ends its stream once — closed after a Close or an
// EOS, reset when the broker goes away — however many Closes are asked for,
// from however many goroutines, before or after, and only then closes Done. It
// never reads the stream twice at once, and leaves no read behind: a Close
// cancels a read that is still in progress.
func TestSessionEnd(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		end    func(t *testing.T, sess Session, broker *peer)
		err    error // the session's Err, when it is checked
		closed bool  // the stream is closed, not reset
	}{
		{"a Close closes the stream", func(_ *testing.T, sess Session, _ *peer) {
			var wg sync.WaitGroup
			for range 64 {
				wg.Go(func() { _ = sess.Close() })
			}
			wg.Wait()
		}, nil, true},
		{"an EOS closes the stream", func(t *testing.T, sess Session, broker *peer) {
			t.Helper()
			broker.mustSend(pb.Kind_EOS, 0, nil)
			if msg := <-sess.Messages(); msg.Kind != KindEOS {
				t.Errorf("got %v, want the EOS", msg.Kind)
			}
		}, ErrEndOfStream, true},
		{"the broker going away resets the stream", func(_ *testing.T, _ Session, broker *peer) {
			_ = broker.st.pw.Close()
		}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newFlushEnv(t, Options{})
			st := newFlushStream()
			challenge := make([]byte, ChallengeSize)
			// the test is the broker: it answers the Join, and writes the admin's
			// frames, signed under a publisher stream's challenge, into the stream
			broker := &peer{e: e, st: st, w: protobuf.NewWriter(st.pw), signer: e.admin, challenge: challenge}
			go func() { _ = broker.w.WriteMsg(&pb.Ack{Status: pb.Status_OK, Challenge: challenge}) }()

			_, owner := newSigner(t)
			client := New(singleStream{st}, nil, false, log.Noop, Options{})
			sess, err := client.Join(context.Background(), JoinRequest{
				Spec:  CohortSpec{Topic: e.spec.Topic, Principal: e.spec.Principal},
				Owner: owner,
			})
			if err != nil {
				t.Fatal(err)
			}
			// the session is reading when the stream is asked to end
			eventuallyTrue(t, func() bool { n, _ := st.reads(); return n == 1 })
			tc.end(t, sess, broker)
			waitClosed(t, sess.Done(), "Done was not closed")
			_ = sess.Close() // asked after the end, it changes nothing

			resets, closes := st.ended()
			if resets+closes != 1 || (closes == 1) != tc.closed {
				t.Fatalf("resets %d, closes %d; want one, closed %t", resets, closes, tc.closed)
			}
			// no read was begun beside another, and none is left behind
			eventuallyTrue(t, func() bool { n, _ := st.reads(); return n == 0 })
			if _, overlapping := st.reads(); overlapping != 0 {
				t.Fatalf("%d reads begun while another was in progress", overlapping)
			}
			if tc.err != nil && !errors.Is(sess.Err(), tc.err) {
				t.Fatalf("Err: got %v, want %v", sess.Err(), tc.err)
			}
		})
	}
}

// TestFailedWriteEndsSession: a write that is cancelled, or that a broker not
// reading holds past the write timeout, may still be running, so the session
// ends: the stream is reset, Err reports the write, and no later Publish
// writes beside it.
func TestFailedWriteEndsSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		opts    Options
		timeout bool // the write times out; otherwise the caller cancels it
		want    error
	}{
		{"the caller cancels the write", Options{}, false, context.Canceled},
		{"the write times out", Options{WriteTimeout: 50 * time.Millisecond}, true, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newFlushEnv(t, Options{})
			st := newFlushStream()
			challenge := make([]byte, ChallengeSize)
			broker := protobuf.NewWriter(st.pw)
			go func() { _ = broker.WriteMsg(&pb.Ack{Status: pb.Status_OK, Challenge: challenge}) }()

			client := New(singleStream{st}, nil, false, log.Noop, tc.opts)
			sess, err := client.Join(context.Background(), JoinRequest{
				Spec:  CohortSpec{Topic: e.spec.Topic, Principal: e.spec.Principal},
				Owner: e.spec.Principal,
			})
			if err != nil {
				t.Fatal(err)
			}
			// the principal's AUTH, which it may send at once
			id, err := ID(KindAuth, e.spec.Topic, challenge, 0)
			if err != nil {
				t.Fatal(err)
			}
			ch, err := cac.New(nil)
			if err != nil {
				t.Fatal(err)
			}
			c, err := soc.New(id, ch).Sign(e.admin)
			if err != nil {
				t.Fatal(err)
			}
			auth := c.Data()

			st.stallWrites()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			published := make(chan error, 1)
			go func() { published <- sess.Publish(ctx, KindAuth, 0, auth) }()
			select {
			case <-st.stalled:
			case err := <-published:
				t.Fatalf("Publish returned before writing: %v", err)
			case <-time.After(waitFlush):
				t.Fatal("the write did not block")
			}
			if !tc.timeout {
				cancel()
			}
			select {
			case err := <-published:
				if !errors.Is(err, tc.want) {
					t.Fatalf("Publish: got %v, want %v", err, tc.want)
				}
			case <-time.After(waitFlush):
				t.Fatal("Publish still blocked")
			}

			waitClosed(t, sess.Done(), "Done was not closed")
			if !errors.Is(sess.Err(), tc.want) {
				t.Fatalf("Err: got %v, want the failed write", sess.Err())
			}
			if resets, closes := st.ended(); resets != 1 || closes != 0 {
				t.Fatalf("resets %d, closes %d; want one reset", resets, closes)
			}
			if err := sess.Publish(context.Background(), KindAuth, 0, auth); !errors.Is(err, errSessionClosed) {
				t.Fatalf("Publish after a failed write: got %v, want %v", err, errSessionClosed)
			}
			st.mu.Lock()
			blocked := st.blocked
			st.mu.Unlock()
			if blocked != 1 {
				t.Fatalf("%d writes started, want 1", blocked)
			}
		})
	}
}

// TestEndedCohortNotForgotten: an ended cohort whose last stream is still
// being flushed is not forgotten when it falls idle; the stream keeps its flush
// deadline, so a subscriber that reads gets its EOS, not a reset.
func TestEndedCohortNotForgotten(t *testing.T) {
	t.Parallel()
	const (
		idle  = 50 * time.Millisecond
		flush = 600 * time.Millisecond
	)
	e := newFlushEnv(t, Options{InactiveTimeout: idle, FlushTimeout: flush})
	admin := e.join(e.admin, e.spec.Principal)
	admin.mustSend(pb.Kind_AUTH, 0, nil)
	_, other := newSigner(t)
	sub := e.join(nil, other)
	sub.st.stallWrites()
	admin.mustSend(pb.Kind_DATA, 0, []byte("stuck"))
	waitClosed(t, sub.st.stalled, "the write did not block")

	start := time.Now()
	admin.mustSend(pb.Kind_EOS, 0, nil)
	waitClosed(t, sub.st.reset, "the stalled stream was not reset")
	if elapsed := time.Since(start); elapsed < flush*3/4 {
		t.Fatalf("reset after %v: the cohort was forgotten before the flush deadline %v", elapsed, flush)
	}
}
