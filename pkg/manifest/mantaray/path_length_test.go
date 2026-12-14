// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package mantaray_test

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/manifest/mantaray"
)

// TestAddRejectsOverlongPath guards against unbounded recursion: Add recurses
// at least once per 30 bytes of path, and a multi-megabyte path overflowed the
// goroutine stack, a fatal error that recover cannot catch.
func TestAddRejectsOverlongPath(t *testing.T) {
	t.Parallel()

	entry := make([]byte, 32)

	for _, tc := range []struct {
		name    string
		length  int
		wantErr error
	}{
		{"at limit", mantaray.MaxPathLength, nil},
		{"over limit", mantaray.MaxPathLength + 1, mantaray.ErrPathTooLong},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := bytes.Repeat([]byte("a/"), tc.length/2+1)[:tc.length]

			// New() initialises forks and load() is a no-op while ref is nil, so
			// no LoadSaver is needed.
			err := mantaray.New().Add(context.Background(), path, entry, nil, nil)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("got error %v, want %v", err, tc.wantErr)
			}
		})
	}
}
