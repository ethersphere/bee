// Copyright 2020 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package keystore

import (
	"crypto/ecdsa"
	"errors"
)

// ErrInvalidPassword is returned when the password for decrypting content where
// private key is stored is not valid.
var ErrInvalidPassword = errors.New("invalid password")

// ErrKeyExists is returned when importing a key under a name that is taken.
var ErrKeyExists = errors.New("key already exists")

// EDG represents and encoder/decoder/generator for ECDSA private keys
type EDG interface {
	Generate() (*ecdsa.PrivateKey, error)
	Encode(k *ecdsa.PrivateKey) ([]byte, error)
	Decode(data []byte) (*ecdsa.PrivateKey, error)
}

// Service for managing keystore private keys.
type Service interface {
	// Key returns the private key for a specified name that was encrypted with
	// the provided password. If the private key does not exists it creates
	// a new one with a name and the password, and returns with created set
	// to true.
	Key(name, password string, edg EDG) (pk *ecdsa.PrivateKey, created bool, err error)
	// Exists returns true if the key with specified name exists.
	Exists(name string) (bool, error)
	// SetKey generates and persists a new private key
	SetKey(name, password string, edg EDG) (*ecdsa.PrivateKey, error)
	// ImportKey persists the given private key under name, encrypted with the
	// password. It returns ErrKeyExists if a key with that name exists.
	ImportKey(name, password string, pk *ecdsa.PrivateKey, edg EDG) error
}
