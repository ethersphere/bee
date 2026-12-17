// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package api_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/api"
	"github.com/ethersphere/bee/v2/pkg/jsonhttp"
	"github.com/ethersphere/bee/v2/pkg/jsonhttp/jsonhttptest"
	mockpost "github.com/ethersphere/bee/v2/pkg/postage/mock"
	"github.com/ethersphere/bee/v2/pkg/pusher"
	testingsoc "github.com/ethersphere/bee/v2/pkg/soc/testing"
	testingc "github.com/ethersphere/bee/v2/pkg/storage/testing"
	"github.com/ethersphere/bee/v2/pkg/storer"
	mockstorer "github.com/ethersphere/bee/v2/pkg/storer/mock"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// failingStorer is a storer whose direct uploads end with err.
type failingStorer struct {
	api.Storer
	err error
}

func (s failingStorer) DirectUpload() storer.PutterSession { return failingSession{s.err} }

type failingSession struct{ err error }

func (failingSession) Put(context.Context, swarm.Chunk) error { return nil }
func (failingSession) Cleanup() error                         { return nil }
func (s failingSession) Done(swarm.Address) error             { return s.err }

// TestDirectUploadNotSynced verifies that a direct upload whose chunk could
// not be synced answers with that reason on the chunk, bytes, bzz, soc and
// feed upload endpoints.
func TestDirectUploadNotSynced(t *testing.T) {
	t.Parallel()

	var (
		chunk = testingc.GenerateTestRandomChunk()
		sch   = testingsoc.GenerateMockSOC(t, []byte("foo"))
		tar   = tarFiles(t, []f{{data: []byte("foo"), name: "index.html"}})
	)

	for _, tc := range []struct {
		name    string
		url     string
		body    []byte
		headers http.Header
	}{
		{
			name: "chunks",
			url:  "/chunks",
			body: chunk.Data(),
		},
		{
			name: "bytes",
			url:  "/bytes",
			body: []byte("foo"),
		},
		{
			name:    "bzz file",
			url:     "/bzz?name=foo.txt",
			body:    []byte("foo"),
			headers: http.Header{api.ContentTypeHeader: {"text/plain"}},
		},
		{
			name: "bzz directory",
			url:  "/bzz",
			body: tar.Bytes(),
			headers: http.Header{
				api.ContentTypeHeader:     {api.ContentTypeTar},
				api.SwarmCollectionHeader: {"true"},
			},
		},
		{
			name: "soc",
			url:  fmt.Sprintf("/soc/%s/%s?sig=%s", hex.EncodeToString(sch.Owner), hex.EncodeToString(sch.ID), hex.EncodeToString(sch.Signature)),
			body: sch.WrappedChunk.Data(),
		},
		{
			name: "feeds",
			url:  fmt.Sprintf("/feeds/%s/%s?type=sequence", ownerString, "aabbcc"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			client, _, _, _, _ := newTestServer(t, testServerOptions{
				Storer: failingStorer{mockstorer.New(), fmt.Errorf("direct upload: %w", pusher.ErrCouldNotSync)},
				Post:   mockpost.New(mockpost.WithAcceptAll()),
			})

			opts := []jsonhttptest.Option{
				jsonhttptest.WithRequestHeader(api.SwarmDeferredUploadHeader, "false"),
				jsonhttptest.WithRequestHeader(api.SwarmPostageBatchIdHeader, batchOkStr),
				jsonhttptest.WithRequestBody(bytes.NewReader(tc.body)),
				jsonhttptest.WithExpectedJSONResponse(jsonhttp.StatusResponse{
					Message: "could not sync chunk",
					Code:    http.StatusInternalServerError,
				}),
			}
			for name, values := range tc.headers {
				opts = append(opts, jsonhttptest.WithRequestHeader(name, values[0]))
			}

			jsonhttptest.Request(t, client, http.MethodPost, tc.url, http.StatusInternalServerError, opts...)
		})
	}
}

// TestDirectUploadOtherError verifies that any other error of a direct upload
// keeps the generic response.
func TestDirectUploadOtherError(t *testing.T) {
	t.Parallel()

	client, _, _, _, _ := newTestServer(t, testServerOptions{
		Storer: failingStorer{mockstorer.New(), errors.New("other")},
		Post:   mockpost.New(mockpost.WithAcceptAll()),
	})

	jsonhttptest.Request(t, client, http.MethodPost, "/bytes", http.StatusInternalServerError,
		jsonhttptest.WithRequestHeader(api.SwarmDeferredUploadHeader, "false"),
		jsonhttptest.WithRequestHeader(api.SwarmPostageBatchIdHeader, batchOkStr),
		jsonhttptest.WithRequestBody(bytes.NewReader([]byte("foo"))),
		jsonhttptest.WithExpectedJSONResponse(jsonhttp.StatusResponse{
			Message: "done split failed",
			Code:    http.StatusInternalServerError,
		}),
	)
}
