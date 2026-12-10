// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package accesscontrol

import (
	"crypto/ecdsa"
	"time"
)

// PublicKeyLen exposes the serialized secp256k1 public key length for fuzzing.
const PublicKeyLen = publicKeyLen

// Deserialize exposes the unexported grantee-list blob parser for fuzzing.
func Deserialize(data []byte) ([]*ecdsa.PublicKey, error) {
	return deserialize(data)
}

// Serialize exposes the unexported grantee-list serializer for fuzzing.
func Serialize(publicKeys []*ecdsa.PublicKey) ([]byte, error) {
	return serialize(publicKeys)
}

// RefNonceLen exposes the length of the nonce in a version 1 published reference.
const RefNonceLen = refNonceLen

// SealedRefLen is the length of a version 1 published reference: encrypted reference, nonce, version byte.
const SealedRefLen = 64 + refNonceLen + 1

// ParseSealedRef exposes the published reference parser: version, encrypted body and nonce.
func ParseSealedRef(b []byte) (int, []byte, []byte, error) {
	s, err := parseSealedRef(b)
	return s.version, s.body, s.nonce, err
}

// ActNonce exposes the access key nonce of a history entry's metadata, nil for legacy entries.
func ActNonce(mtdt map[string]string) ([]byte, error) {
	n, err := parseActNonce(mtdt)
	return actNonceBytes(n), err
}

// NewControllerWithClock creates a controller whose access key nonces come from the given clock.
func NewControllerWithClock(access ActLogic, now func() time.Time) *ControllerStruct {
	c := NewController(access)
	c.now = now
	return c
}
