// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package api_test

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"
)

func fgprofGet(ctx context.Context, client *http.Client, query string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "/debug/fgprof?"+query, nil)
	if err != nil {
		return 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, nil
}

// TestFgprofStopsOnDisconnectAndRunsOneAtATime guards against fgprof
// samplers piling up: each request used to run a whole-process sampler for
// the full requested duration, even after its client went away, with no
// limit on how many ran at once.
func TestFgprofStopsOnDisconnectAndRunsOneAtATime(t *testing.T) {
	t.Parallel()

	client, _, _, _, _ := newTestServer(t, testServerOptions{})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		// retry while a short probe below holds the profiler
		for ctx.Err() == nil {
			_, _ = fgprofGet(ctx, client, "seconds=3600")
		}
	}()

	waitFor := func(want int) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if code, err := fgprofGet(context.Background(), client, "seconds=1"); err == nil && code == want {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("status %d not seen", want)
	}

	waitFor(http.StatusTooManyRequests) // the long profile is running
	cancel()
	<-done
	waitFor(http.StatusOK) // and stopped once its client went away
}

func TestFgprofRejectsInvalidSeconds(t *testing.T) {
	t.Parallel()

	client, _, _, _, _ := newTestServer(t, testServerOptions{})
	for _, v := range []string{"0", "-1", "abc", "9223372037"} {
		code, err := fgprofGet(context.Background(), client, "seconds="+v)
		if err != nil {
			t.Fatal(err)
		}
		if code != http.StatusBadRequest {
			t.Errorf("seconds=%s: got %d, want 400", v, code)
		}
	}
}

// TestFgprofValidatesFormat checks that an unknown format is rejected before
// profiling starts, instead of after the full duration with an empty 200.
func TestFgprofValidatesFormat(t *testing.T) {
	t.Parallel()

	client, _, _, _, _ := newTestServer(t, testServerOptions{})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	code, err := fgprofGet(ctx, client, "seconds=3600&format=bogus")
	if err != nil {
		t.Fatal(err)
	}
	if code != http.StatusBadRequest {
		t.Errorf("format=bogus: got %d, want 400", code)
	}

	for _, format := range []string{"pprof", "folded"} {
		code, err := fgprofGet(context.Background(), client, "seconds=1&format="+format)
		if err != nil {
			t.Fatal(err)
		}
		if code != http.StatusOK {
			t.Errorf("format=%s: got %d, want 200", format, code)
		}
	}
}
