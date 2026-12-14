// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pss_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/pss"
)

// TestUnwrapNoTopicMatch guards against Unwrap reporting success with the last
// tried topic when none of them decrypts the chunk.
func TestUnwrapNoTopicMatch(t *testing.T) {
	t.Parallel()

	key, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}
	chunk, err := pss.Wrap(context.Background(), pss.NewTopic("sent"), []byte("payload"), &key.PublicKey, newTargets(4, 1))
	if err != nil {
		t.Fatal(err)
	}

	topic, msg, err := pss.Unwrap(context.Background(), key, chunk, []pss.Topic{pss.NewTopic("other-1"), pss.NewTopic("other-2")})
	if !errors.Is(err, pss.ErrNoTopicMatch) {
		t.Fatalf("got error %v, want %v", err, pss.ErrNoTopicMatch)
	}
	if msg != nil || topic != (pss.Topic{}) {
		t.Fatalf("got topic %x and message %x, want none", topic, msg)
	}
}

// TestTryUnwrapNoTopicMatch checks that a chunk for an unregistered topic does
// not reach the handlers of a registered one.
func TestTryUnwrapNoTopicMatch(t *testing.T) {
	t.Parallel()

	key, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}
	p := pss.New(key, log.Noop)
	t.Cleanup(func() { _ = p.Close() })

	called := make(chan []byte, 1)
	p.Register(pss.NewTopic("registered"), func(_ context.Context, m []byte) {
		called <- m
	})

	chunk, err := pss.Wrap(context.Background(), pss.NewTopic("sent"), []byte("payload"), &key.PublicKey, newTargets(4, 1))
	if err != nil {
		t.Fatal(err)
	}
	p.TryUnwrap(chunk)

	select {
	case m := <-called:
		t.Fatalf("handler called with message %x for a topic that did not match", m)
	case <-time.After(200 * time.Millisecond):
	}
}
