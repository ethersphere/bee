// Copyright 2024 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package accesscontrol

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"

	"golang.org/x/crypto/sha3"

	"github.com/ethersphere/bee/v2/pkg/accesscontrol/kvs"
	"github.com/ethersphere/bee/v2/pkg/encryption"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

//nolint:gochecknoglobals
var (
	hashFunc      = sha3.NewLegacyKeccak256
	oneByteArray  = []byte{1}
	zeroByteArray = []byte{0}
	// twoByteArray tags the key of the publisher's grantee list reference.
	// It must differ from the access key wrap tag (oneByteArray), otherwise both share a keystream.
	twoByteArray = []byte{2}
)

// ErrInvalidAccessKey is returned when an ACT slot does not decrypt to a
// full-length access key.
var ErrInvalidAccessKey = errors.New("access control: invalid access key")

// Decryptor is a read-only interface for the ACT.
type Decryptor interface {
	// DecryptRef will return a decrypted reference, for given encrypted reference and grantee.
	// actNonce is the nonce of the access key in the ACT, nil for legacy ACTs.
	DecryptRef(ctx context.Context, storage kvs.KeyValueStore, encryptedRef swarm.Address, publisher *ecdsa.PublicKey, actNonce []byte) (swarm.Address, error)
	Session
}

// Control interface for the ACT (does write operations).
type Control interface {
	Decryptor
	// AddPublisher creates the access key of a new ACT and adds it to the publisher's entry.
	AddPublisher(ctx context.Context, storage kvs.KeyValueStore, publisherPubKey *ecdsa.PublicKey, actNonce []byte) error
	// AddGrantee adds a new grantee to the ACT.
	AddGrantee(ctx context.Context, storage kvs.KeyValueStore, publisherPubKey, granteePubKey *ecdsa.PublicKey, actNonce []byte) error
	// EncryptRef encrypts a Swarm reference for a given grantee.
	EncryptRef(ctx context.Context, storage kvs.KeyValueStore, grantee *ecdsa.PublicKey, ref swarm.Address, actNonce []byte) (swarm.Address, error)
}

// ActLogic represents the access control logic.
type ActLogic struct {
	Session
}

var _ Control = (*ActLogic)(nil)

// EncryptRef encrypts a Swarm reference for a publisher.
// The reference must be 64 bytes long (content address and content key). It is encrypted with
// keccak256(accessKey ‖ nonce) for a fresh random nonce, so no two references share a keystream.
func (al ActLogic) EncryptRef(ctx context.Context, storage kvs.KeyValueStore, publisherPubKey *ecdsa.PublicKey, ref swarm.Address, actNonce []byte) (swarm.Address, error) {
	if len(ref.Bytes()) != encryption.ReferenceSize {
		return swarm.ZeroAddress, fmt.Errorf("%w: plain reference length %d", ErrInvalidReference, len(ref.Bytes()))
	}
	accessKey, err := al.getAccessKey(ctx, storage, publisherPubKey, actNonce)
	if err != nil {
		return swarm.ZeroAddress, err
	}
	nonce := encryption.GenerateRandomKey(refNonceLen)
	key, err := refKey(accessKey, nonce)
	if err != nil {
		return swarm.ZeroAddress, err
	}
	encryptedRef, err := encryption.New(key, 0, 0, hashFunc).Encrypt(ref.Bytes())
	if err != nil {
		return swarm.ZeroAddress, fmt.Errorf("failed to encrypt reference: %w", err)
	}

	return sealRef(encryptedRef, nonce), nil
}

// refKey returns the key of a reference encrypted under the access key with the given nonce.
// The access key is random, not derived, so it takes no derivation tag.
func refKey(accessKey, nonce []byte) (encryption.Key, error) {
	h := hashFunc()
	if _, err := h.Write(accessKey); err != nil {
		return nil, err
	}
	if _, err := h.Write(nonce); err != nil {
		return nil, err
	}
	return h.Sum(nil), nil
}

// AddPublisher creates the access key of a new ACT and adds it to the publisher's entry.
// It is the only place an access key is created. Call it once per ACT, on an empty store, with a fresh
// actNonce, so that no wrap key ever encrypts two access keys.
func (al ActLogic) AddPublisher(ctx context.Context, storage kvs.KeyValueStore, publisherPubKey *ecdsa.PublicKey, actNonce []byte) error {
	return al.addEntry(ctx, storage, publisherPubKey, encryption.GenerateRandomKey(encryption.KeyLength), actNonce)
}

// AddGrantee adds a new grantee to the ACT, with the access key read from the publisher's entry.
// The publisher is not a grantee: its entry already holds the access key.
func (al ActLogic) AddGrantee(ctx context.Context, storage kvs.KeyValueStore, publisherPubKey, granteePubKey *ecdsa.PublicKey, actNonce []byte) error {
	accessKey, err := al.getAccessKey(ctx, storage, publisherPubKey, actNonce)
	if err != nil {
		return err
	}
	if publisherPubKey.Equal(granteePubKey) {
		return nil
	}

	return al.addEntry(ctx, storage, granteePubKey, accessKey, actNonce)
}

// addEntry encrypts the access key for a party and stores it under the party's lookup key.
func (al ActLogic) addEntry(ctx context.Context, storage kvs.KeyValueStore, partyPubKey *ecdsa.PublicKey, accessKey encryption.Key, actNonce []byte) error {
	lookupKey, accessKeyDecryptionKey, err := al.getKeys(partyPubKey, actNonce)
	if err != nil {
		return err
	}

	// Encrypt the access key for the party.
	cipher := encryption.New(encryption.Key(accessKeyDecryptionKey), 0, 0, hashFunc)
	granteeEncryptedAccessKey, err := cipher.Encrypt(accessKey)
	if err != nil {
		return fmt.Errorf("failed to encrypt access key: %w", err)
	}

	// Add the new encrypted access key to the Act.
	err = storage.Put(ctx, lookupKey, granteeEncryptedAccessKey)
	if err != nil {
		return fmt.Errorf("failed to put value to KVS: %w", err)
	}

	return nil
}

// Will return the access key for a publisher (public key).
func (al *ActLogic) getAccessKey(ctx context.Context, storage kvs.KeyValueStore, publisherPubKey *ecdsa.PublicKey, actNonce []byte) ([]byte, error) {
	publisherLookupKey, publisherAKDecryptionKey, err := al.getKeys(publisherPubKey, actNonce)
	if err != nil {
		return nil, err
	}
	// no need for constructor call if value not found in act.
	accessKeyDecryptionCipher := encryption.New(encryption.Key(publisherAKDecryptionKey), 0, 0, hashFunc)
	encryptedAK, err := storage.Get(ctx, publisherLookupKey)
	if err != nil {
		switch {
		case errors.Is(err, kvs.ErrNotFound):
			return nil, ErrNotFound
		default:
			return nil, fmt.Errorf("failed go get value from KVS: %w", err)
		}
	}

	accessKey, err := accessKeyDecryptionCipher.Decrypt(encryptedAK)
	if err != nil {
		return nil, fmt.Errorf("failed to decrypt access key: %w", err)
	}
	// The slot value is read from the ACT manifest, so check its length
	// before using it as a key.
	if len(accessKey) != encryption.KeyLength {
		return nil, ErrInvalidAccessKey
	}

	return accessKey, nil
}

// Generate lookup key and access key decryption key for a given public key.
// The lookup key never takes the nonce, so grantees find their entry offline.
// The access key decryption key does, unless the ACT is legacy (nil actNonce).
func (al *ActLogic) getKeys(publicKey *ecdsa.PublicKey, actNonce []byte) ([]byte, []byte, error) {
	nonces := [][]byte{zeroByteArray, append(append([]byte{}, oneByteArray...), actNonce...)}
	keys, err := al.Key(publicKey, nonces)
	if len(keys) != len(nonces) {
		return nil, nil, err
	}
	return keys[0], keys[1], err
}

// DecryptRef will return a decrypted reference, for given encrypted reference and publisher.
// Legacy references (32 or 64 bytes) are encrypted with the access key itself.
func (al ActLogic) DecryptRef(ctx context.Context, storage kvs.KeyValueStore, encryptedRef swarm.Address, publisher *ecdsa.PublicKey, actNonce []byte) (swarm.Address, error) {
	sealed, err := parseSealedRef(encryptedRef.Bytes())
	if err != nil {
		return swarm.ZeroAddress, err
	}
	accessKey, err := al.getAccessKey(ctx, storage, publisher, actNonce)
	if err != nil {
		return swarm.ZeroAddress, err
	}
	key := encryption.Key(accessKey)
	if sealed.version == refVersionNonce {
		if key, err = refKey(accessKey, sealed.nonce); err != nil {
			return swarm.ZeroAddress, err
		}
	}
	ref, err := encryption.New(key, 0, 0, hashFunc).Decrypt(sealed.body)
	if err != nil {
		return swarm.ZeroAddress, fmt.Errorf("failed to decrypt reference: %w", err)
	}

	return swarm.NewAddress(ref), nil
}

// NewLogic creates a new ACT Logic from a session.
func NewLogic(s Session) ActLogic {
	return ActLogic{
		Session: s,
	}
}
