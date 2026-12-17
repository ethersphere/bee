// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package api

import (
	"math"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/ethersphere/bee/v2/pkg/jsonhttp"
	"github.com/felixge/fgprof"
)

// fgprofHandler serves fgprof profiles like fgprof.Handler, but stops the
// sampler when the client goes away and runs one profile at a time.
// fgprof.Handler sleeps for the whole requested duration, so every request,
// including abandoned ones, kept a 99 Hz sampler of all goroutines running
// for as long as the caller asked. The pprof profile and trace handlers
// already stop on disconnect, and the runtime runs one of each at a time.
func fgprofHandler() http.Handler {
	var running atomic.Bool
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seconds := int64(30)
		if v := r.URL.Query().Get("seconds"); v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n <= 0 || n > math.MaxInt64/int64(time.Second) {
				jsonhttp.BadRequest(w, "invalid profiling duration")
				return
			}
			seconds = n
		}
		format := fgprof.Format(r.URL.Query().Get("format"))
		switch format {
		case "":
			format = fgprof.FormatPprof
		case fgprof.FormatPprof, fgprof.FormatFolded:
		default:
			jsonhttp.BadRequest(w, "invalid profiling format")
			return
		}

		if !running.CompareAndSwap(false, true) {
			jsonhttp.TooManyRequests(w, "profiling already in progress")
			return
		}
		defer running.Store(false)

		stop := fgprof.Start(w, format)
		defer func() { _ = stop() }()

		timer := time.NewTimer(time.Duration(seconds) * time.Second)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-r.Context().Done():
		}
	})
}
