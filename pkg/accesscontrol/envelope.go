// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package accesscontrol

import (
	"errors"
	"fmt"

	"github.com/ethersphere/bee/v2/pkg/encryption"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// A published (encrypted) reference is one of:
//
//	legacy (version 0): C, with len(C) 32 or 64, encrypted without a nonce
//	versioned:          C ‖ N ‖ VB, with len(C) 64 and an odd total length
//
// In the versioned form the nonce length NL is the total length minus 65 and the
// trailing version byte VB must be a positive multiple of NL: the version is VB/NL.
// The length and the version byte thus check each other.
const (
	// refVersionLegacy is the version of references encrypted without a nonce.
	refVersionLegacy = 0
	// refVersionNonce is the version of references encrypted with a per-reference nonce.
	refVersionNonce = 1
	// refNonceLen is the length of the nonce written in a version 1 reference.
	refNonceLen = 16
)

var (
	// ErrInvalidReference is returned when a published reference has neither a legacy length
	// nor a version byte consistent with its length.
	ErrInvalidReference = errors.New("access control: invalid encrypted reference")
	// ErrUnsupportedReferenceVersion is returned when a published reference has a well-formed
	// but unknown version.
	ErrUnsupportedReferenceVersion = errors.New("access control: unsupported encrypted reference version")
)

// sealedRef is a parsed published reference.
type sealedRef struct {
	version int
	body    []byte // the encrypted reference
	nonce   []byte // nil for legacy references
}

// parseSealedRef splits a published reference into its encrypted body, nonce and version.
func parseSealedRef(b []byte) (sealedRef, error) {
	l := len(b)
	switch {
	case l == swarm.HashSize || l == encryption.ReferenceSize:
		return sealedRef{version: refVersionLegacy, body: b}, nil
	case l%2 == 1 && l > encryption.ReferenceSize+1:
		nl := l - 1 - encryption.ReferenceSize
		vb := int(b[l-1])
		if vb == 0 || vb%nl != 0 {
			return sealedRef{}, fmt.Errorf("%w: version byte %d, nonce length %d", ErrInvalidReference, vb, nl)
		}
		s := sealedRef{
			version: vb / nl,
			body:    b[:encryption.ReferenceSize],
			nonce:   b[encryption.ReferenceSize : l-1],
		}
		if s.version != refVersionNonce {
			return sealedRef{}, fmt.Errorf("%w: %d", ErrUnsupportedReferenceVersion, s.version)
		}
		return s, nil
	default:
		return sealedRef{}, fmt.Errorf("%w: length %d", ErrInvalidReference, l)
	}
}

// sealRef returns the version 1 published reference: the encrypted reference, the nonce and the version byte.
func sealRef(encryptedRef, nonce []byte) swarm.Address {
	b := make([]byte, 0, len(encryptedRef)+len(nonce)+1)
	b = append(b, encryptedRef...)
	b = append(b, nonce...)
	b = append(b, byte(refVersionNonce*len(nonce)))
	return swarm.NewAddress(b)
}
