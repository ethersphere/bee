// Copyright 2024 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package accesscontrol provides functionalities needed
// for managing access control on Swarm
package accesscontrol

import (
	"context"
	"crypto/ecdsa"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"time"

	"github.com/ethersphere/bee/v2/pkg/accesscontrol/kvs"
	"github.com/ethersphere/bee/v2/pkg/encryption"
	"github.com/ethersphere/bee/v2/pkg/file"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

const (
	// LatestTimestamp looks up the latest history entry.
	LatestTimestamp int64 = math.MaxInt64

	// actNonceKey is the history entry metadata key of the access key nonce.
	// Entries without it are legacy: their access key wrap keys carry no nonce.
	actNonceKey = "actnonce"
)

var (
	// ErrInvalidActNonce is returned when a history entry carries a malformed access key nonce.
	ErrInvalidActNonce = errors.New("access control: invalid act nonce")
	// ErrInvalidGranteeListRef is returned when a grantee list reference to encrypt is not 64 bytes long.
	ErrInvalidGranteeListRef = errors.New("access control: invalid grantee list reference")
)

// Grantees represents an interface for managing and retrieving grantees for a publisher.
type Grantees interface {
	// UpdateHandler manages the grantees for the given publisher, updating the list based on provided public keys to add or remove.
	// Only the publisher can make changes to the grantee list.
	UpdateHandler(ctx context.Context, ls file.LoadSaver, gls file.LoadSaver, granteeRef swarm.Address, historyRef swarm.Address, publisher *ecdsa.PublicKey, addList, removeList []*ecdsa.PublicKey) (swarm.Address, swarm.Address, swarm.Address, swarm.Address, error)
	// Get returns the list of grantees for the given publisher.
	// The list is accessible only by the publisher.
	Get(ctx context.Context, ls file.LoadSaver, publisher *ecdsa.PublicKey, encryptedglRef swarm.Address) ([]*ecdsa.PublicKey, error)
}

// Controller represents an interface for managing access control on Swarm.
// It provides methods for handling downloads, uploads and updates for grantee lists and references.
type Controller interface {
	Grantees
	// DownloadHandler decrypts the encryptedRef using the lookupkey based on the history and timestamp.
	DownloadHandler(ctx context.Context, ls file.LoadSaver, encryptedRef swarm.Address, publisher *ecdsa.PublicKey, historyRef swarm.Address, timestamp int64) (swarm.Address, error)
	// UploadHandler encrypts the reference and stores it in the history as the latest update.
	UploadHandler(ctx context.Context, ls file.LoadSaver, reference swarm.Address, publisher *ecdsa.PublicKey, historyRef swarm.Address) (swarm.Address, swarm.Address, swarm.Address, error)
	io.Closer
}

// ControllerStruct represents a controller for access control logic.
type ControllerStruct struct {
	access ActLogic
	// now is the clock that mints access key nonces and history timestamps.
	now func() time.Time
}

var _ Controller = (*ControllerStruct)(nil)

// NewController creates a new access controller with the given access logic.
func NewController(access ActLogic) *ControllerStruct {
	return &ControllerStruct{
		access: access,
		now:    time.Now,
	}
}

// DownloadHandler decrypts the encryptedRef using the lookupkey based on the history and timestamp.
func (c *ControllerStruct) DownloadHandler(
	ctx context.Context,
	ls file.LoadSaver,
	encryptedRef swarm.Address,
	publisher *ecdsa.PublicKey,
	historyRef swarm.Address,
	timestamp int64,
) (swarm.Address, error) {
	_, act, actNonce, err := c.getHistoryAndAct(ctx, ls, historyRef, publisher, timestamp)
	if err != nil {
		return swarm.ZeroAddress, err
	}

	return c.access.DecryptRef(ctx, act, encryptedRef, publisher, actNonceBytes(actNonce))
}

// UploadHandler encrypts the reference and stores it in the history as the latest update.
func (c *ControllerStruct) UploadHandler(
	ctx context.Context,
	ls file.LoadSaver,
	reference swarm.Address,
	publisher *ecdsa.PublicKey,
	historyRef swarm.Address,
) (swarm.Address, swarm.Address, swarm.Address, error) {
	history, act, actNonce, err := c.getHistoryAndAct(ctx, ls, historyRef, publisher, LatestTimestamp)
	if err != nil {
		return swarm.ZeroAddress, swarm.ZeroAddress, swarm.ZeroAddress, err
	}
	actRef := swarm.ZeroAddress
	newHistoryRef := historyRef
	if historyRef.IsZero() {
		newHistoryRef, actRef, err = c.saveHistoryAndAct(ctx, history, nil, act, actNonce)
		if err != nil {
			return swarm.ZeroAddress, swarm.ZeroAddress, swarm.ZeroAddress, err
		}
	}

	encryptedRef, err := c.access.EncryptRef(ctx, act, publisher, reference, actNonceBytes(actNonce))
	return actRef, newHistoryRef, encryptedRef, err
}

// UpdateHandler manages the grantees for the given publisher, updating the list based on provided public keys to add or remove.
// Only the publisher can make changes to the grantee list.
func (c *ControllerStruct) UpdateHandler(
	ctx context.Context,
	ls file.LoadSaver,
	gls file.LoadSaver,
	encryptedglRef swarm.Address,
	historyRef swarm.Address,
	publisher *ecdsa.PublicKey,
	addList []*ecdsa.PublicKey,
	removeList []*ecdsa.PublicKey,
) (swarm.Address, swarm.Address, swarm.Address, swarm.Address, error) {
	// The publisher reads through its own entry, so it is never a grantee.
	requested := len(addList) + len(removeList)
	addList = withoutKey(addList, publisher)
	removeList = withoutKey(removeList, publisher)
	if requested > 0 && len(addList)+len(removeList) == 0 && !historyRef.IsZero() {
		return swarm.ZeroAddress, swarm.ZeroAddress, swarm.ZeroAddress, swarm.ZeroAddress, fmt.Errorf("publisher is not a grantee: %w", ErrNothingToAdd)
	}

	history, act, actNonce, err := c.getHistoryAndAct(ctx, ls, historyRef, publisher, LatestTimestamp)
	if err != nil {
		return swarm.ZeroAddress, swarm.ZeroAddress, swarm.ZeroAddress, swarm.ZeroAddress, err
	}

	gl, err := c.getGranteeList(ctx, gls, encryptedglRef, publisher)
	if err != nil {
		return swarm.ZeroAddress, swarm.ZeroAddress, swarm.ZeroAddress, swarm.ZeroAddress, err
	}
	// Lists stored before this check may hold the publisher.
	if len(withoutKey(gl.Get(), publisher)) != len(gl.Get()) {
		if err := gl.Remove([]*ecdsa.PublicKey{publisher}); err != nil {
			return swarm.ZeroAddress, swarm.ZeroAddress, swarm.ZeroAddress, swarm.ZeroAddress, err
		}
	}
	if len(addList) != 0 {
		err = gl.Add(addList)
		if err != nil {
			return swarm.ZeroAddress, swarm.ZeroAddress, swarm.ZeroAddress, swarm.ZeroAddress, err
		}
	}
	granteesToAdd := addList
	if len(removeList) != 0 {
		err = gl.Remove(removeList)
		if err != nil {
			return swarm.ZeroAddress, swarm.ZeroAddress, swarm.ZeroAddress, swarm.ZeroAddress, err
		}
		granteesToAdd = gl.Get()
	}
	// A revoke needs a new access key. So does any update of a legacy ACT (no nonce): adding a grantee
	// to it would wrap its access key under the grantee's nonce-free wrap key, which is the same in
	// every legacy ACT of this publisher. A new history already has a new, nonced access key.
	if !historyRef.IsZero() && (len(removeList) != 0 || actNonce == 0) {
		act, actNonce, err = c.newActWithPublisher(ctx, ls, publisher, actNonce)
		if err != nil {
			return swarm.ZeroAddress, swarm.ZeroAddress, swarm.ZeroAddress, swarm.ZeroAddress, err
		}
		granteesToAdd = gl.Get()
	}

	for _, grantee := range granteesToAdd {
		err := c.access.AddGrantee(ctx, act, publisher, grantee, actNonceBytes(actNonce))
		if err != nil {
			return swarm.ZeroAddress, swarm.ZeroAddress, swarm.ZeroAddress, swarm.ZeroAddress, err
		}
	}

	granteeRef, err := gl.Save(ctx)
	if err != nil {
		return swarm.ZeroAddress, swarm.ZeroAddress, swarm.ZeroAddress, swarm.ZeroAddress, err
	}

	egranteeRef, err := c.encryptRefForPublisher(publisher, granteeRef)
	if err != nil {
		return swarm.ZeroAddress, swarm.ZeroAddress, swarm.ZeroAddress, swarm.ZeroAddress, err
	}
	mtdt := map[string]string{"encryptedglref": egranteeRef.String()}
	hRef, actRef, err := c.saveHistoryAndAct(ctx, history, mtdt, act, actNonce)
	if err != nil {
		return swarm.ZeroAddress, swarm.ZeroAddress, swarm.ZeroAddress, swarm.ZeroAddress, err
	}

	return granteeRef, egranteeRef, hRef, actRef, nil
}

// Get returns the list of grantees for the given publisher.
// The list is accessible only by the publisher.
func (c *ControllerStruct) Get(ctx context.Context, ls file.LoadSaver, publisher *ecdsa.PublicKey, encryptedglRef swarm.Address) ([]*ecdsa.PublicKey, error) {
	gl, err := c.getGranteeList(ctx, ls, encryptedglRef, publisher)
	if err != nil {
		return nil, err
	}
	return gl.Get(), nil
}

// newActWithPublisher creates an ACT with a new access key and a new access key nonce that is greater than prevNonce.
func (c *ControllerStruct) newActWithPublisher(ctx context.Context, ls file.LoadSaver, publisher *ecdsa.PublicKey, prevNonce uint64) (kvs.KeyValueStore, uint64, error) {
	act, err := kvs.New(ls)
	if err != nil {
		return nil, 0, err
	}
	actNonce := c.nextActNonce(prevNonce)
	err = c.access.AddPublisher(ctx, act, publisher, actNonceBytes(actNonce))
	if err != nil {
		return nil, 0, err
	}

	return act, actNonce, nil
}

func (c *ControllerStruct) getHistoryAndAct(ctx context.Context, ls file.LoadSaver, historyRef swarm.Address, publisher *ecdsa.PublicKey, timestamp int64) (history History, act kvs.KeyValueStore, actNonce uint64, err error) {
	if historyRef.IsZero() {
		history, err = NewHistory(ls)
		if err != nil {
			return nil, nil, 0, err
		}
		act, actNonce, err = c.newActWithPublisher(ctx, ls, publisher, 0)
		if err != nil {
			return nil, nil, 0, err
		}
	} else {
		history, err = NewHistoryReference(ls, historyRef)
		if err != nil {
			return nil, nil, 0, err
		}
		entry, err := history.Lookup(ctx, timestamp)
		if err != nil {
			return nil, nil, 0, err
		}
		actNonce, err = parseActNonce(entry.Metadata())
		if err != nil {
			return nil, nil, 0, err
		}
		act, err = kvs.NewReference(ls, entry.Reference())
		if err != nil {
			return nil, nil, 0, err
		}
	}

	return history, act, actNonce, nil
}

func (c *ControllerStruct) saveHistoryAndAct(ctx context.Context, history History, mtdt map[string]string, act kvs.KeyValueStore, actNonce uint64) (swarm.Address, swarm.Address, error) {
	actRef, err := act.Save(ctx)
	if err != nil {
		return swarm.ZeroAddress, swarm.ZeroAddress, err
	}
	if actNonce != 0 {
		if mtdt == nil {
			mtdt = make(map[string]string, 1)
		}
		mtdt[actNonceKey] = strconv.FormatUint(actNonce, 10)
	}
	var metadata *map[string]string
	if mtdt != nil {
		metadata = &mtdt
	}
	ts, err := c.nextHistoryTimestamp(ctx, history)
	if err != nil {
		return swarm.ZeroAddress, swarm.ZeroAddress, err
	}
	err = history.Add(ctx, actRef, &ts, metadata)
	if err != nil {
		return swarm.ZeroAddress, swarm.ZeroAddress, err
	}
	historyRef, err := history.Store(ctx)
	if err != nil {
		return swarm.ZeroAddress, swarm.ZeroAddress, err
	}

	return historyRef, actRef, nil
}

func (c *ControllerStruct) getGranteeList(ctx context.Context, ls file.LoadSaver, encryptedglRef swarm.Address, publisher *ecdsa.PublicKey) (gl GranteeList, err error) {
	if encryptedglRef.IsZero() {
		gl = NewGranteeList(ls)
	} else {
		granteeref, err := c.decryptRefForPublisher(publisher, encryptedglRef)
		if err != nil {
			return nil, err
		}

		gl, err = NewGranteeListReference(ctx, ls, granteeref)
		if err != nil {
			return nil, err
		}
	}

	return gl, nil
}

// encryptRefForPublisher encrypts the (encrypted) grantee list reference with its own key derivation tag and a fresh nonce.
// The result is a version 1 published reference: the encrypted reference, the nonce and the version byte.
func (c *ControllerStruct) encryptRefForPublisher(publisherPubKey *ecdsa.PublicKey, ref swarm.Address) (swarm.Address, error) {
	if len(ref.Bytes()) != encryption.ReferenceSize {
		return swarm.ZeroAddress, fmt.Errorf("%w: length %d", ErrInvalidGranteeListRef, len(ref.Bytes()))
	}
	glNonce := encryption.GenerateRandomKey(refNonceLen)
	keys, err := c.access.Key(publisherPubKey, [][]byte{append(append([]byte{}, twoByteArray...), glNonce...)})
	if err != nil {
		return swarm.ZeroAddress, err
	}
	encryptedRef, err := encryption.New(keys[0], 0, 0, hashFunc).Encrypt(ref.Bytes())
	if err != nil {
		return swarm.ZeroAddress, fmt.Errorf("failed to encrypt reference: %w", err)
	}

	return sealRef(encryptedRef, glNonce), nil
}

// decryptRefForPublisher decrypts a grantee list reference.
// A version 1 reference uses the grantee list tag and its nonce; a legacy one uses the access key wrap tag.
func (c *ControllerStruct) decryptRefForPublisher(publisherPubKey *ecdsa.PublicKey, encryptedRef swarm.Address) (swarm.Address, error) {
	sealed, err := parseSealedRef(encryptedRef.Bytes())
	if err != nil {
		return swarm.ZeroAddress, err
	}
	nonce := oneByteArray
	if sealed.version == refVersionNonce {
		nonce = append(append([]byte{}, twoByteArray...), sealed.nonce...)
	}
	keys, err := c.access.Key(publisherPubKey, [][]byte{nonce})
	if err != nil {
		return swarm.ZeroAddress, err
	}
	ref, err := encryption.New(keys[0], 0, 0, hashFunc).Decrypt(sealed.body)
	if err != nil {
		return swarm.ZeroAddress, fmt.Errorf("failed to decrypt reference: %w", err)
	}

	return swarm.NewAddress(ref), nil
}

// withoutKey returns the keys other than key.
func withoutKey(keys []*ecdsa.PublicKey, key *ecdsa.PublicKey) []*ecdsa.PublicKey {
	out := make([]*ecdsa.PublicKey, 0, len(keys))
	for _, k := range keys {
		if !k.Equal(key) {
			out = append(out, k)
		}
	}
	return out
}

// nextActNonce returns the nonce of a new access key: the current unix nano time, or prevNonce+1 if the clock is behind.
// nextHistoryTimestamp returns the timestamp of a new history entry: the current second, or one past the
// latest entry if the clock is not ahead of it. Lookups of the latest entry return the greatest timestamp,
// so an entry stored below it (after the clock stepped back, or twice in one second) would be hidden.
func (c *ControllerStruct) nextHistoryTimestamp(ctx context.Context, history History) (int64, error) {
	now := c.now().Unix()
	latest, err := history.LatestTimestamp(ctx)
	switch {
	case errors.Is(err, ErrNotFound):
		return now, nil
	case err != nil:
		return 0, err
	case now <= latest:
		return latest + 1, nil
	default:
		return now, nil
	}
}

func (c *ControllerStruct) nextActNonce(prevNonce uint64) uint64 {
	n := c.now().UnixNano()
	if n <= 0 || uint64(n) <= prevNonce {
		return prevNonce + 1
	}
	return uint64(n)
}

// actNonceBytes encodes an access key nonce for key derivation; zero (legacy) encodes as nil.
func actNonceBytes(actNonce uint64) []byte {
	if actNonce == 0 {
		return nil
	}
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, actNonce)
	return b
}

// parseActNonce reads the access key nonce from history entry metadata; zero means a legacy entry.
func parseActNonce(mtdt map[string]string) (uint64, error) {
	v, ok := mtdt[actNonceKey]
	if !ok {
		return 0, nil
	}
	actNonce, err := strconv.ParseUint(v, 10, 64)
	if err != nil || actNonce == 0 {
		return 0, fmt.Errorf("%w: %q", ErrInvalidActNonce, v)
	}
	return actNonce, nil
}

// Close simply returns nil
func (c *ControllerStruct) Close() error {
	return nil
}
