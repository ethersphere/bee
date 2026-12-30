// Copyright 2020 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package file

import (
	"crypto/ecdsa"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/ethersphere/bee/v2/pkg/keystore"
)

// Service is the file-based keystore.Service implementation.
//
// Keys are stored in directory where each private key is stored in a file,
// which is encrypted with symmetric key using some password.
type Service struct {
	dir string
}

// New creates new file-based keystore.Service implementation.
func New(dir string) *Service {
	return &Service{dir: dir}
}

func (s *Service) Exists(name string) (bool, error) {
	filename := s.keyFilename(name)

	data, err := os.ReadFile(filename)
	if err != nil && !os.IsNotExist(err) {
		return false, fmt.Errorf("read private key: %w", err)
	}
	if len(data) == 0 {
		return false, nil
	}

	return true, nil
}

func (s *Service) SetKey(name, password string, edg keystore.EDG) (*ecdsa.PrivateKey, error) {
	pk, err := edg.Generate()
	if err != nil {
		return nil, fmt.Errorf("generate key: %w", err)
	}

	if err := s.writeKey(name, password, pk, edg); err != nil {
		return nil, err
	}

	return pk, nil
}

// ErrKeyExists is returned by ImportKey when a key with the name is stored.
var ErrKeyExists = errors.New("key already exists")

// ImportKey stores the given private key under name, encrypted with the
// password. It returns ErrKeyExists if a key with that name is stored.
func (s *Service) ImportKey(name, password string, pk *ecdsa.PrivateKey, edg keystore.EDG) error {
	exists, err := s.Exists(name)
	if err != nil {
		return err
	}
	if exists {
		return ErrKeyExists
	}
	return s.writeKey(name, password, pk, edg)
}

// ErrKeyNotFound is returned by Read when no key with the name is stored.
var ErrKeyNotFound = errors.New("key not found")

// Read returns the stored, encrypted key file, in the Ethereum JSON v3 key
// file format. It returns ErrKeyNotFound if the key does not exist.
func (s *Service) Read(name string) ([]byte, error) {
	data, err := os.ReadFile(s.keyFilename(name))
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("read private key: %w", err)
	}
	if len(data) == 0 {
		return nil, ErrKeyNotFound
	}
	return data, nil
}

func (s *Service) writeKey(name, password string, pk *ecdsa.PrivateKey, edg keystore.EDG) error {
	d, err := encryptKey(pk, password, edg)
	if err != nil {
		return err
	}

	filename := s.keyFilename(name)

	if err := os.MkdirAll(filepath.Dir(filename), 0o700); err != nil {
		return err
	}

	return os.WriteFile(filename, d, 0o600)
}

func (s *Service) Key(name, password string, edg keystore.EDG) (pk *ecdsa.PrivateKey, created bool, err error) {
	filename := s.keyFilename(name)

	data, err := os.ReadFile(filename)
	if err != nil && !os.IsNotExist(err) {
		return nil, false, fmt.Errorf("read private key: %w", err)
	}
	if len(data) == 0 {
		pk, err := s.SetKey(name, password, edg)
		return pk, true, err
	}

	pk, err = decryptKey(data, password, edg)
	if err != nil {
		return nil, false, err
	}
	return pk, false, nil
}

func (s *Service) keyFilename(name string) string {
	return filepath.Join(s.dir, fmt.Sprintf("%s.key", name))
}
