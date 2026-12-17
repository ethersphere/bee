// Copyright 2020 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package api

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/gorilla/mux"
	"go.opentelemetry.io/otel/attribute"

	"github.com/ethersphere/bee/v2/pkg/accesscontrol"
	"github.com/ethersphere/bee/v2/pkg/file/redundancy"
	"github.com/ethersphere/bee/v2/pkg/jsonhttp"
	"github.com/ethersphere/bee/v2/pkg/postage"
	"github.com/ethersphere/bee/v2/pkg/pusher"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/tracing"
)

type bytesPostResponse struct {
	Reference swarm.Address `json:"reference"`
}

// bytesUploadHandler handles upload of raw binary data of arbitrary length.
func (s *Service) bytesUploadHandler(w http.ResponseWriter, r *http.Request) {
	span, logger, ctx := s.tracer.StartSpanFromContext(r.Context(), "bytes-post", s.logger.WithName("post_bytes").Build())
	defer span.End()

	headers := struct {
		BatchID        []byte            `map:"Swarm-Postage-Batch-Id" validate:"required"`
		SwarmTag       uint64            `map:"Swarm-Tag"`
		Pin            bool              `map:"Swarm-Pin"`
		Deferred       *bool             `map:"Swarm-Deferred-Upload"`
		Encrypt        bool              `map:"Swarm-Encrypt"`
		RLevel         *redundancy.Level `map:"Swarm-Redundancy-Level" validate:"omitempty,rLevel"`
		Act            bool              `map:"Swarm-Act"`
		HistoryAddress swarm.Address     `map:"Swarm-Act-History-Address"`
	}{}
	if response := s.mapStructure(r.Header, &headers); response != nil {
		response("invalid header params", logger, w)
		return
	}
	forceActEncryption(w, headers.Act, &headers.Encrypt)

	rLevel := redundancy.DefaultUploadLevel
	if headers.RLevel != nil {
		rLevel = *headers.RLevel
	}

	var (
		tag      uint64
		err      error
		deferred = defaultUploadMethod(headers.Deferred)
	)

	if deferred || headers.Pin {
		tag, err = s.getOrCreateSessionID(headers.SwarmTag)
		if err != nil {
			logger.Debug("get or create tag failed", "error", err)
			logger.Error(nil, "get or create tag failed")
			switch {
			case errors.Is(err, storage.ErrNotFound):
				jsonhttp.NotFound(w, "tag not found")
			default:
				jsonhttp.InternalServerError(w, "cannot get or create tag")
			}
			tracing.RecordError(span, err, attribute.String("swarm.operation.action", "tag.create"))
			return
		}
		span.SetAttributes(attribute.Int64("swarm.tag.id", int64(tag)))
	}

	defer s.observeUploadSpeed(w, r, time.Now(), "bytes", deferred)

	putter, err := s.newStamperPutter(ctx, putterOptions{
		BatchID:  headers.BatchID,
		TagID:    tag,
		Pin:      headers.Pin,
		Deferred: deferred,
	})
	if err != nil {
		logger.Debug("get putter failed", "error", err)
		logger.Error(nil, "get putter failed")
		switch {
		case errors.Is(err, errBatchUnusable) || errors.Is(err, postage.ErrNotUsable):
			jsonhttp.UnprocessableEntity(w, "batch not usable yet or does not exist")
		case errors.Is(err, postage.ErrNotFound):
			jsonhttp.NotFound(w, "batch with id not found")
		case errors.Is(err, errInvalidPostageBatch):
			jsonhttp.BadRequest(w, "invalid batch id")
		default:
			jsonhttp.BadRequest(w, nil)
		}
		tracing.RecordError(span, err, attribute.String("swarm.operation.action", "new.StamperPutter"))
		return
	}

	ow := &cleanupOnErrWriter{
		ResponseWriter: w,
		onErr:          putter.Cleanup,
		logger:         logger,
	}

	p := requestPipelineFn(putter, headers.Encrypt, rLevel)
	reference, err := p(ctx, r.Body)
	if err != nil {
		logger.Debug("split write all failed", "error", err)
		logger.Error(nil, "split write all failed")
		switch {
		case errors.Is(err, postage.ErrBucketFull):
			jsonhttp.PaymentRequired(ow, msgBatchOverissued)
		default:
			jsonhttp.InternalServerError(ow, "split write all failed")
		}
		tracing.RecordError(span, err, attribute.String("swarm.operation.action", "split.WriteAll"))
		return
	}

	encryptedReference := reference
	historyReference := swarm.ZeroAddress
	if headers.Act {
		encryptedReference, historyReference, err = s.actEncryptionHandler(r.Context(), putter, reference, headers.HistoryAddress, rLevel)
		if err != nil {
			logger.Debug("access control upload failed", "error", err)
			logger.Error(nil, "access control upload failed")
			switch {
			case errors.Is(err, accesscontrol.ErrNotFound):
				jsonhttp.NotFound(ow, "act or history entry not found")
			case errors.Is(err, accesscontrol.ErrInvalidPublicKey) || errors.Is(err, accesscontrol.ErrSecretKeyInfinity):
				jsonhttp.BadRequest(ow, "invalid public key")
			case errors.Is(err, accesscontrol.ErrUnexpectedType):
				jsonhttp.BadRequest(ow, "failed to create history")
			case errors.Is(err, postage.ErrBucketFull):
				jsonhttp.PaymentRequired(ow, msgBatchOverissued)
			default:
				jsonhttp.InternalServerError(ow, errActUpload)
			}
			return
		}
	}
	span.SetAttributes(attribute.String("swarm.chunk.root_address", encryptedReference.String()))

	err = putter.Done(reference)
	if err != nil {
		logger.Debug("done split failed", "error", err)
		logger.Error(nil, "done split failed")
		switch {
		case errors.Is(err, pusher.ErrCouldNotSync):
			jsonhttp.InternalServerError(ow, errCouldNotSync)
		default:
			jsonhttp.InternalServerError(ow, "done split failed")
		}
		tracing.RecordError(span, err, attribute.String("swarm.operation.action", "putter.Done"))
		return
	}

	if tag != 0 {
		w.Header().Set(SwarmTagHeader, fmt.Sprint(tag))
	}

	span.SetAttributes(attribute.Bool("swarm.operation.success", true))

	w.Header().Set(AccessControlExposeHeaders, SwarmTagHeader)
	if headers.Act {
		w.Header().Set(SwarmActHistoryAddressHeader, historyReference.String())
		w.Header().Add(AccessControlExposeHeaders, SwarmActHistoryAddressHeader)
		exposeEncryptionForced(w)
	}
	jsonhttp.Created(w, bytesPostResponse{
		Reference: encryptedReference,
	})
}

// bytesGetHandler handles retrieval of raw binary data of arbitrary length.
func (s *Service) bytesGetHandler(w http.ResponseWriter, r *http.Request) {
	logger := tracing.NewLoggerWithTraceID(r.Context(), s.logger.WithName("get_bytes_by_address").Build())

	paths := struct {
		Address swarm.Address `map:"address,resolve" validate:"required"`
	}{}
	if response := s.mapStructure(mux.Vars(r), &paths); response != nil {
		response("invalid path params", logger, w)
		return
	}

	address := paths.Address
	if v := getAddressFromContext(r.Context()); !v.IsZero() {
		address = v
	}
	if isEmptyReference(address) {
		jsonhttp.BadRequest(w, errEmptyAddress)
		return
	}

	additionalHeaders := http.Header{
		ContentTypeHeader: {contentTypeOctetStream},
	}

	s.downloadHandler(logger, w, r, address, additionalHeaders, true, false, nil)
}

func (s *Service) bytesHeadHandler(w http.ResponseWriter, r *http.Request) {
	logger := tracing.NewLoggerWithTraceID(r.Context(), s.logger.WithName("head_bytes_by_address").Build())

	paths := struct {
		Address swarm.Address `map:"address,resolve" validate:"required"`
	}{}
	if response := s.mapStructure(mux.Vars(r), &paths); response != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	address := paths.Address
	if v := getAddressFromContext(r.Context()); !v.IsZero() {
		address = v
	}
	if isEmptyReference(address) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	additionalHeaders := http.Header{
		ContentTypeHeader: {contentTypeOctetStream},
	}

	// share the GET path: the joiner strips the redundancy level encoded in the
	// root chunk span and splits an encrypted reference into address and key.
	s.downloadHandler(logger, w, r, address, additionalHeaders, true, true, nil)
}
