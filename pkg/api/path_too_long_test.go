// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package api_test

import (
	"bytes"
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/api"
	"github.com/ethersphere/bee/v2/pkg/cac"
	"github.com/ethersphere/bee/v2/pkg/jsonhttp"
	"github.com/ethersphere/bee/v2/pkg/jsonhttp/jsonhttptest"
	"github.com/ethersphere/bee/v2/pkg/manifest/mantaray"
	mockpost "github.com/ethersphere/bee/v2/pkg/postage/mock"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/storage/inmemchunkstore"
	mockstorer "github.com/ethersphere/bee/v2/pkg/storer/mock"
)

// TestUploadPathTooLong checks that a path over mantaray.MaxPathLength is
// reported as a client error, not an internal one.
func TestUploadPathTooLong(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("a", mantaray.MaxPathLength+1)

	t.Run("file name", func(t *testing.T) {
		t.Parallel()

		cs := inmemchunkstore.New()
		client, _, _, _, _ := newTestServer(t, testServerOptions{
			Storer: mockstorer.NewWithChunkStore(cs),
			Post:   mockpost.New(mockpost.WithAcceptAll()),
		})
		data := []byte("data")
		jsonhttptest.Request(t, client, http.MethodPost, "/bzz?name="+url.QueryEscape(long), http.StatusBadRequest,
			jsonhttptest.WithRequestHeader(api.SwarmPostageBatchIdHeader, batchOkStr),
			jsonhttptest.WithRequestHeader(api.ContentTypeHeader, "text/plain"),
			jsonhttptest.WithRequestBody(bytes.NewReader(data)),
			jsonhttptest.WithExpectedJSONResponse(jsonhttp.StatusResponse{
				Message: "file name too long",
				Code:    http.StatusBadRequest,
			}),
		)

		assertNotStored(t, cs, data)
	})

	t.Run("directory path", func(t *testing.T) {
		t.Parallel()

		cs := inmemchunkstore.New()
		client, _, _, _, _ := newTestServer(t, testServerOptions{
			Storer: mockstorer.NewWithChunkStore(cs),
			Post:   mockpost.New(mockpost.WithAcceptAll()),
		})
		data := []byte("data")
		jsonhttptest.Request(t, client, http.MethodPost, "/bzz", http.StatusBadRequest,
			jsonhttptest.WithRequestHeader(api.SwarmPostageBatchIdHeader, batchOkStr),
			jsonhttptest.WithRequestHeader(api.SwarmCollectionHeader, "True"),
			jsonhttptest.WithRequestHeader(api.ContentTypeHeader, api.ContentTypeTar),
			jsonhttptest.WithRequestBody(tarFiles(t, []f{{data: data, name: long}})),
		)
		assertNotStored(t, cs, data)
	})
}

// assertNotStored checks that data, a single-chunk file, was not stored.
func assertNotStored(t *testing.T, cs storage.ChunkStore, data []byte) {
	t.Helper()

	ch, err := cac.New(data)
	if err != nil {
		t.Fatal(err)
	}
	has, err := cs.Has(context.Background(), ch.Address())
	if err != nil {
		t.Fatal(err)
	}
	if has {
		t.Fatal("file content was stored")
	}
}
