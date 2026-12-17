// Copyright 2024 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package accesscontrol

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/ethersphere/bee/v2/pkg/file"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

const (
	publicKeyLen = 65
)

var (
	// ErrNothingToRemove indicates that the remove list is empty.
	ErrNothingToRemove = errors.New("nothing to remove")
	// ErrNoGranteeFound indicates that the grantee list is empty.
	ErrNoGranteeFound = errors.New("no grantee found")
	// ErrNothingToAdd indicates that the add list is empty.
	ErrNothingToAdd = errors.New("nothing to add")
	// ErrInvalidGranteeList indicates that a stored grantee list is malformed.
	ErrInvalidGranteeList = errors.New("invalid grantee list")
	// ErrRevocationIncomplete indicates that a key to remove is not in the grantee list.
	ErrRevocationIncomplete = errors.New("revocation incomplete: key not in grantee list")
)

// GranteeList manages a list of public keys.
type GranteeList interface {
	// Add adds a list of public keys to the grantee list. It filters out duplicates.
	Add(addList []*ecdsa.PublicKey) error
	// Remove removes a list of public keys from the grantee list.
	// It fails with ErrRevocationIncomplete, leaving the list unchanged, if any key is not a grantee.
	Remove(removeList []*ecdsa.PublicKey) error
	// Get simply returns the list of public keys.
	Get() []*ecdsa.PublicKey
	// Save saves the grantee list to the underlying storage and returns the reference.
	Save(ctx context.Context) (swarm.Address, error)
}

// GranteeListStruct represents a list of grantee public keys.
type GranteeListStruct struct {
	grantees []*ecdsa.PublicKey
	loadSave file.LoadSaver
}

var _ GranteeList = (*GranteeListStruct)(nil)

// Get simply returns the list of public keys.
func (g *GranteeListStruct) Get() []*ecdsa.PublicKey {
	return g.grantees
}

// Add adds a list of public keys to the grantee list. It filters out duplicates.
func (g *GranteeListStruct) Add(addList []*ecdsa.PublicKey) error {
	if len(addList) == 0 {
		return ErrNothingToAdd
	}
	filteredList := make([]*ecdsa.PublicKey, 0, len(addList))
	for _, addkey := range addList {
		add := true
		for _, granteekey := range g.grantees {
			if granteekey.Equal(addkey) {
				add = false
				break
			}
		}
		for _, filteredkey := range filteredList {
			if filteredkey.Equal(addkey) {
				add = false
				break
			}
		}
		if add {
			filteredList = append(filteredList, addkey)
		}
	}
	g.grantees = append(g.grantees, filteredList...)

	return nil
}

// Save saves the grantee list to the underlying storage and returns the reference.
func (g *GranteeListStruct) Save(ctx context.Context) (swarm.Address, error) {
	data, err := serialize(g.grantees)
	if err != nil {
		return swarm.ZeroAddress, fmt.Errorf("grantee serialize error: %w", err)
	}
	refBytes, err := g.loadSave.Save(ctx, data)
	if err != nil {
		return swarm.ZeroAddress, fmt.Errorf("grantee save error: %w", err)
	}

	return swarm.NewAddress(refBytes), nil
}

// Remove removes a list of public keys from the grantee list.
// It removes every copy of each key, and fails without changing the list if any key is not a grantee.
func (g *GranteeListStruct) Remove(keysToRemove []*ecdsa.PublicKey) error {
	if len(keysToRemove) == 0 {
		return ErrNothingToRemove
	}

	if len(g.grantees) == 0 {
		return ErrNoGranteeFound
	}

	removed := make([]bool, len(keysToRemove))
	kept := make([]*ecdsa.PublicKey, 0, len(g.grantees))
	for _, grantee := range g.grantees {
		keep := true
		for i, remove := range keysToRemove {
			if grantee.Equal(remove) {
				removed[i] = true
				keep = false
			}
		}
		if keep {
			kept = append(kept, grantee)
		}
	}
	for _, ok := range removed {
		if !ok {
			return ErrRevocationIncomplete
		}
	}
	g.grantees = kept

	return nil
}

// NewGranteeList creates a new (and empty) grantee list.
func NewGranteeList(ls file.LoadSaver) *GranteeListStruct {
	return &GranteeListStruct{
		grantees: []*ecdsa.PublicKey{},
		loadSave: ls,
	}
}

// NewGranteeListReference loads an existing grantee list.
func NewGranteeListReference(ctx context.Context, ls file.LoadSaver, reference swarm.Address) (*GranteeListStruct, error) {
	data, err := ls.Load(ctx, reference.Bytes())
	if err != nil {
		return nil, fmt.Errorf("failed to load grantee list reference, %w", err)
	}
	grantees, err := deserialize(data)
	if err != nil {
		return nil, fmt.Errorf("grantee list reference %s: %w", reference, err)
	}

	return &GranteeListStruct{
		grantees: dedupe(grantees),
		loadSave: ls,
	}, nil
}

// dedupe returns the keys in their original order without repeats.
func dedupe(keys []*ecdsa.PublicKey) []*ecdsa.PublicKey {
	unique := make([]*ecdsa.PublicKey, 0, len(keys))
	for _, key := range keys {
		seen := false
		for _, u := range unique {
			if u.Equal(key) {
				seen = true
				break
			}
		}
		if !seen {
			unique = append(unique, key)
		}
	}
	return unique
}

func serialize(publicKeys []*ecdsa.PublicKey) ([]byte, error) {
	b := make([]byte, 0, len(publicKeys)*publicKeyLen)
	for _, key := range publicKeys {
		// TODO: check if this is the correct way to serialize the public key
		// Is this the only curve we support?
		// Should we have switch case for different curves?
		//nolint:staticcheck // SA1019: ecdsa fields are deprecated, but secp256k1 is not supported by crypto/ecdh
		pubBytes := crypto.S256().Marshal(key.X, key.Y)
		b = append(b, pubBytes...)
	}
	return b, nil
}

func deserialize(data []byte) ([]*ecdsa.PublicKey, error) {
	if len(data) == 0 {
		return []*ecdsa.PublicKey{}, nil
	}
	if len(data)%publicKeyLen != 0 {
		return nil, fmt.Errorf("length %d is not a multiple of %d: %w", len(data), publicKeyLen, ErrInvalidGranteeList)
	}

	p := make([]*ecdsa.PublicKey, 0, len(data)/publicKeyLen)
	for i := 0; i < len(data); i += publicKeyLen {
		pubKey := deserializeBytes(data[i : i+publicKeyLen])
		if pubKey == nil {
			return nil, fmt.Errorf("invalid public key at offset %d: %w", i, ErrInvalidGranteeList)
		}
		p = append(p, pubKey)
	}
	return p, nil
}

func deserializeBytes(data []byte) *ecdsa.PublicKey {
	key, err := btcec.ParsePubKey(data)
	if err != nil {
		return nil
	}
	return key.ToECDSA()
}
