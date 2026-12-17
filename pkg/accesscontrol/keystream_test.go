// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package accesscontrol_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/binary"
	"math/big"
	"testing"
	"testing/synctest"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/sha3"

	"github.com/ethersphere/bee/v2/pkg/accesscontrol"
	"github.com/ethersphere/bee/v2/pkg/accesscontrol/kvs"
	kvsmock "github.com/ethersphere/bee/v2/pkg/accesscontrol/kvs/mock"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/encryption"
	"github.com/ethersphere/bee/v2/pkg/file"
	"github.com/ethersphere/bee/v2/pkg/file/loadsave"
	"github.com/ethersphere/bee/v2/pkg/file/redundancy"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// The tests in this file pin the fixes for keystream reuse in the ACT.
// The access key wrap and the grantee list reference use nonce-free counter mode,
// so no key may ever encrypt two different plaintexts.

// randRef returns a random 64-byte reference: content address and content key.
func randRef(t *testing.T) swarm.Address {
	t.Helper()
	return swarm.NewAddress(append(swarm.RandAddress(t).Bytes(), swarm.RandAddress(t).Bytes()...))
}

func createEncryptingLs() file.LoadSaver {
	return loadsave.New(mockStorer.ChunkStore(), mockStorer.Cache(), requestPipelineFactory(context.Background(), mockStorer.Cache(), true, redundancy.NONE), redundancy.DefaultDownloadLevel)
}

func xor(a, b []byte) []byte {
	out := make([]byte, len(a))
	for i := range a {
		out[i] = a[i] ^ b[i]
	}
	return out
}

func transcrypt(t *testing.T, key, data []byte) []byte {
	t.Helper()
	out, err := encryption.New(key, 0, 0, sha3.NewLegacyKeccak256).Decrypt(data)
	require.NoError(t, err)
	return out
}

// openRef decrypts a published reference with the access key, written out from the format:
// a legacy reference is encrypted with the access key itself, a version 1 reference
// (encrypted reference ‖ nonce ‖ version byte) with keccak256(accessKey ‖ nonce).
func openRef(t *testing.T, accessKey []byte, published swarm.Address) []byte {
	t.Helper()
	b := published.Bytes()
	if len(b) == encryption.ReferenceSize || len(b) == swarm.HashSize {
		return transcrypt(t, accessKey, b)
	}
	require.Len(t, b, accesscontrol.SealedRefLen)
	nonce := b[encryption.ReferenceSize : len(b)-1]
	require.Equal(t, byte(len(nonce)), b[len(b)-1], "version byte")
	h := sha3.NewLegacyKeccak256()
	h.Write(accessKey)
	h.Write(nonce)
	return transcrypt(t, h.Sum(nil), b[:encryption.ReferenceSize])
}

// latestAct loads the ACT and access key nonce of the latest history entry.
//
//nolint:ireturn
func latestAct(t *testing.T, ls file.LoadSaver, historyRef swarm.Address) (kvs.KeyValueStore, []byte) {
	t.Helper()
	h, err := accesscontrol.NewHistoryReference(ls, historyRef)
	require.NoError(t, err)
	entry, err := h.Lookup(context.Background(), accesscontrol.LatestTimestamp)
	require.NoError(t, err)
	actNonce, err := accesscontrol.ActNonce(entry.Metadata())
	require.NoError(t, err)
	act, err := kvs.NewReference(ls, entry.Reference())
	require.NoError(t, err)
	return act, actNonce
}

// row returns the lookup key and the access key wrap key of a party, as derived by the given session.
func row(t *testing.T, s accesscontrol.Session, publisher *ecdsa.PublicKey, actNonce []byte) ([]byte, []byte) {
	t.Helper()
	keys, err := s.Key(publisher, [][]byte{{0}, append([]byte{1}, actNonce...)})
	require.NoError(t, err)
	return keys[0], keys[1]
}

func getRow(t *testing.T, act kvs.KeyValueStore, lookupKey []byte) []byte {
	t.Helper()
	v, err := act.Get(context.Background(), lookupKey)
	require.NoError(t, err)
	return v
}

type legacyAct struct {
	historyRef, eglRef, ref, encRef swarm.Address
}

// writeLegacyAct writes an ACT the way the code before the keystream fixes did: nonce-free wrap keys,
// no actnonce in the history entry, and the grantee list reference encrypted under the wrap key tag 0x01.
func writeLegacyAct(t *testing.T, ls, gls file.LoadSaver, publisher *ecdsa.PrivateKey, grantee *ecdsa.PublicKey) legacyAct {
	t.Helper()
	ctx := context.Background()
	s := accesscontrol.NewDefaultSession(publisher)
	al := accesscontrol.NewLogic(s)

	act, err := kvs.New(ls)
	require.NoError(t, err)
	require.NoError(t, al.AddPublisher(ctx, act, &publisher.PublicKey, nil))
	require.NoError(t, al.AddGrantee(ctx, act, &publisher.PublicKey, grantee, nil))
	actRef, err := act.Save(ctx)
	require.NoError(t, err)

	gl := accesscontrol.NewGranteeList(gls)
	require.NoError(t, gl.Add([]*ecdsa.PublicKey{grantee}))
	glRef, err := gl.Save(ctx)
	require.NoError(t, err)
	keys, err := s.Key(&publisher.PublicKey, [][]byte{{1}})
	require.NoError(t, err)
	eglRef := swarm.NewAddress(transcrypt(t, keys[0], glRef.Bytes()))

	h, err := accesscontrol.NewHistory(ls)
	require.NoError(t, err)
	ts := time.Now().Unix()
	require.NoError(t, h.Add(ctx, actRef, &ts, &map[string]string{"encryptedglref": eglRef.String()}))
	historyRef, err := h.Store(ctx)
	require.NoError(t, err)

	ref := randRef(t)
	encRef, err := al.EncryptRef(ctx, act, &publisher.PublicKey, ref, nil)
	require.NoError(t, err)

	return legacyAct{historyRef: historyRef, eglRef: eglRef, ref: ref, encRef: encRef}
}

// A revoked grantee knows the old access key and reads both ACTs. With the access key wrap key
// static across ACTs, XORing the publisher's (or any survivor's) two rows with the old access key
// gives the new one.
func TestRevokedGranteeCannotRecoverNewAccessKey(t *testing.T) {
	t.Parallel()

	publisher := getPrivKey(1)
	revoked := getPrivKey(0)
	survivor := getPrivKey(2)
	publisherSession := accesscontrol.NewDefaultSession(publisher)
	revokedSession := accesscontrol.NewDefaultSession(revoked)
	survivorSession := accesscontrol.NewDefaultSession(survivor)

	t.Run("legacy derivation is broken", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		al := accesscontrol.NewLogic(publisherSession)
		act1, err := kvs.New(createLs())
		require.NoError(t, err)
		require.NoError(t, al.AddPublisher(ctx, act1, &publisher.PublicKey, nil))
		require.NoError(t, al.AddGrantee(ctx, act1, &publisher.PublicKey, &revoked.PublicKey, nil))
		require.NoError(t, al.AddGrantee(ctx, act1, &publisher.PublicKey, &survivor.PublicKey, nil))
		act2, err := kvs.New(createLs())
		require.NoError(t, err)
		require.NoError(t, al.AddPublisher(ctx, act2, &publisher.PublicKey, nil))
		require.NoError(t, al.AddGrantee(ctx, act2, &publisher.PublicKey, &survivor.PublicKey, nil))

		lk, akd := row(t, revokedSession, &publisher.PublicKey, nil)
		ak1 := transcrypt(t, akd, getRow(t, act1, lk))
		lkPub, akdPub := row(t, publisherSession, &publisher.PublicKey, nil)
		ak2 := transcrypt(t, akdPub, getRow(t, act2, lkPub))

		guess := xor(xor(getRow(t, act1, lkPub), ak1), getRow(t, act2, lkPub))
		assert.Equal(t, ak2, guess, "the attack must work on legacy ACTs, or this test proves nothing")
	})

	t.Run("nonced derivation", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ctx := context.Background()
			ls, gls := createLs(), createEncryptingLs()
			c := accesscontrol.NewController(accesscontrol.NewLogic(publisherSession))

			_, eglRef, href1, _, err := c.UpdateHandler(ctx, ls, gls, swarm.ZeroAddress, swarm.ZeroAddress, &publisher.PublicKey,
				[]*ecdsa.PublicKey{&revoked.PublicKey, &survivor.PublicKey}, nil)
			require.NoError(t, err)
			time.Sleep(time.Second)
			_, _, href2, _, err := c.UpdateHandler(ctx, ls, gls, eglRef, href1, &publisher.PublicKey,
				nil, []*ecdsa.PublicKey{&revoked.PublicKey})
			require.NoError(t, err)

			act1, nonce1 := latestAct(t, ls, href1)
			act2, nonce2 := latestAct(t, ls, href2)
			require.NotNil(t, nonce1)
			require.NotNil(t, nonce2)
			require.NotEqual(t, nonce1, nonce2)

			// references uploaded under each ACT, to check the derived access keys against
			ref := randRef(t)
			_, _, encRef1, err := c.UploadHandler(ctx, ls, ref, &publisher.PublicKey, href1)
			require.NoError(t, err)
			_, _, encRef2, err := c.UploadHandler(ctx, ls, ref, &publisher.PublicKey, href2)
			require.NoError(t, err)

			lk, akd := row(t, revokedSession, &publisher.PublicKey, nonce1)
			ak1 := transcrypt(t, akd, getRow(t, act1, lk))
			require.Equal(t, ref.Bytes(), openRef(t, ak1, encRef1), "derived old access key is not the real one")

			// the revoked grantee has no row in the new ACT
			_, err = act2.Get(ctx, lk)
			require.Error(t, err)

			for name, s := range map[string]accesscontrol.Session{"publisher": publisherSession, "survivor": survivorSession} {
				lk, akd2 := row(t, s, &publisher.PublicKey, nonce2)
				ak2 := transcrypt(t, akd2, getRow(t, act2, lk))
				require.Equal(t, ref.Bytes(), openRef(t, ak2, encRef2), "derived new access key is not the real one")
				require.NotEqual(t, ak1, ak2, "access key must rotate on revoke")
				guess := xor(xor(getRow(t, act1, lk), ak1), getRow(t, act2, lk))
				assert.NotEqual(t, ak2, guess, "revoked grantee recovers the new access key from the %s row", name)
			}
		})
	})
}

// The grantee list reference used to be encrypted with the publisher's access key wrap key, so any
// grantee could get the list address, and anyone who knew the list address could get the access key.
// The grantee list reference now has a key of its own (tag 0x02 and a nonce), so it shares no
// keystream with the access key wraps, also after the first update of a legacy ACT.
func TestGranteeListRefKeystreamIsSeparate(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		publisher := getPrivKey(1)
		publisherSession := accesscontrol.NewDefaultSession(publisher)
		c := accesscontrol.NewController(accesscontrol.NewLogic(publisherSession))
		ls, gls := createLs(), createEncryptingLs()
		l := writeLegacyAct(t, ls, gls, publisher, &getPrivKey(0).PublicKey)
		time.Sleep(time.Second)

		glRef, eglRef, href, _, err := c.UpdateHandler(ctx, ls, gls, l.eglRef, l.historyRef, &publisher.PublicKey,
			[]*ecdsa.PublicKey{&getPrivKey(2).PublicKey}, nil)
		require.NoError(t, err)
		require.Len(t, glRef.Bytes(), encryption.ReferenceSize)
		require.Len(t, eglRef.Bytes(), accesscontrol.SealedRefLen)

		act, actNonce := latestAct(t, ls, href)
		require.NotNil(t, actNonce, "a grant moves a legacy ACT to a nonced access key")
		lk, akd := row(t, publisherSession, &publisher.PublicKey, actNonce)
		encAK := getRow(t, act, lk)
		ak := transcrypt(t, akd, encAK)
		ref := randRef(t)
		_, _, encRef, err := c.UploadHandler(ctx, ls, ref, &publisher.PublicKey, href)
		require.NoError(t, err)
		require.Equal(t, ref.Bytes(), openRef(t, ak, encRef), "derived access key is not the real one")

		accessKeyKeystream := xor(encAK, ak)
		glRefKeystream := xor(eglRef.Bytes()[:swarm.HashSize], glRef.Bytes()[:swarm.HashSize])
		assert.NotEqual(t, accessKeyKeystream, glRefKeystream)

		gl, err := c.Get(ctx, gls, &publisher.PublicKey, eglRef)
		require.NoError(t, err)
		assert.Len(t, gl, 2)
	})
}

// Every update re-encrypts the grantee list reference; a static key would leak the XOR of all list references.
func TestGranteeListRefNonceChangesPerUpdate(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		publisher := getPrivKey(1)
		c := accesscontrol.NewController(accesscontrol.NewLogic(accesscontrol.NewDefaultSession(publisher)))
		ls, gls := createLs(), createEncryptingLs()

		glRef1, eglRef1, href, _, err := c.UpdateHandler(ctx, ls, gls, swarm.ZeroAddress, swarm.ZeroAddress, &publisher.PublicKey,
			[]*ecdsa.PublicKey{&getPrivKey(0).PublicKey}, nil)
		require.NoError(t, err)
		time.Sleep(time.Second)
		glRef2, eglRef2, _, _, err := c.UpdateHandler(ctx, ls, gls, eglRef1, href, &publisher.PublicKey,
			[]*ecdsa.PublicKey{&getPrivKey(2).PublicKey}, nil)
		require.NoError(t, err)

		e1, e2 := eglRef1.Bytes(), eglRef2.Bytes()
		assert.NotEqual(t, e1[encryption.ReferenceSize:], e2[encryption.ReferenceSize:])
		assert.NotEqual(t, xor(e1[:encryption.ReferenceSize], e2[:encryption.ReferenceSize]), xor(glRef1.Bytes(), glRef2.Bytes()))
	})
}

// ACTs written before the fix stay readable and keep working. The first update of any kind, a grant
// included, moves them to a new, nonced access key: a grant that kept the legacy access key would wrap
// it under the new grantee's nonce-free wrap key, the same pad as in every other legacy ACT of the
// publisher that has this grantee.
func TestLegacyActMigratesOnFirstUpdate(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		publisher := getPrivKey(1)
		grantee := getPrivKey(0)
		other := getPrivKey(2)
		c := accesscontrol.NewController(accesscontrol.NewLogic(accesscontrol.NewDefaultSession(publisher)))
		granteeCtrl := accesscontrol.NewController(accesscontrol.NewLogic(accesscontrol.NewDefaultSession(grantee)))
		otherCtrl := accesscontrol.NewController(accesscontrol.NewLogic(accesscontrol.NewDefaultSession(other)))
		ls, gls := createLs(), createEncryptingLs()

		l := writeLegacyAct(t, ls, gls, publisher, &grantee.PublicKey)
		legacyTs := time.Now().Unix()
		href, legacyEglRef, ref, encRef := l.historyRef, l.eglRef, l.ref, l.encRef
		legacyAK, _ := latestAccessKey(t, ls, href, publisher)

		decRef, err := granteeCtrl.DownloadHandler(ctx, ls, encRef, &publisher.PublicKey, href, accesscontrol.LatestTimestamp)
		require.NoError(t, err)
		assert.Equal(t, ref, decRef)

		// a grant mints a nonced access key and re-adds the existing grantee
		time.Sleep(time.Second)
		_, eglRef, href, _, err := c.UpdateHandler(ctx, ls, gls, legacyEglRef, href, &publisher.PublicKey, []*ecdsa.PublicKey{&other.PublicKey}, nil)
		require.NoError(t, err)
		assert.Len(t, eglRef.Bytes(), accesscontrol.SealedRefLen)
		ak, actNonce := latestAccessKey(t, ls, href, publisher)
		require.NotNil(t, actNonce, "a grant moves a legacy ACT to a nonced access key")
		assert.NotEqual(t, legacyAK, ak)

		// content uploaded before the grant reads through the legacy version
		decRef, err = granteeCtrl.DownloadHandler(ctx, ls, encRef, &publisher.PublicKey, href, legacyTs)
		require.NoError(t, err)
		assert.Equal(t, ref, decRef)

		// both grantees read uploads after the grant
		ref2 := randRef(t)
		_, _, encRef2, err := c.UploadHandler(ctx, ls, ref2, &publisher.PublicKey, href)
		require.NoError(t, err)
		for name, ctrl := range map[string]accesscontrol.Controller{"grantee": granteeCtrl, "new grantee": otherCtrl} {
			decRef, err = ctrl.DownloadHandler(ctx, ls, encRef2, &publisher.PublicKey, href, accesscontrol.LatestTimestamp)
			require.NoError(t, err, name)
			assert.Equal(t, ref2, decRef, name)
		}

		// later grants on the nonced ACT keep its access key
		third, err := crypto.GenerateSecp256k1Key()
		require.NoError(t, err)
		time.Sleep(time.Second)
		_, eglRef, href, _, err = c.UpdateHandler(ctx, ls, gls, eglRef, href, &publisher.PublicKey, []*ecdsa.PublicKey{&third.PublicKey}, nil)
		require.NoError(t, err)
		ak2, actNonce2 := latestAccessKey(t, ls, href, publisher)
		assert.Equal(t, ak, ak2)
		assert.Equal(t, actNonce, actNonce2)

		// a revoke mints a new access key
		time.Sleep(time.Second)
		_, _, href, _, err = c.UpdateHandler(ctx, ls, gls, eglRef, href, &publisher.PublicKey, nil, []*ecdsa.PublicKey{&other.PublicKey})
		require.NoError(t, err)
		ak3, _ := latestAccessKey(t, ls, href, publisher)
		assert.NotEqual(t, ak, ak3)
		_, _, encRef, err = c.UploadHandler(ctx, ls, ref, &publisher.PublicKey, href)
		require.NoError(t, err)
		decRef, err = granteeCtrl.DownloadHandler(ctx, ls, encRef, &publisher.PublicKey, href, accesscontrol.LatestTimestamp)
		require.NoError(t, err)
		assert.Equal(t, ref, decRef)
	})
}

// Access key nonces strictly increase even when the clock stands still or steps back.
func TestActNonceIsMonotonic(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		publisher := getPrivKey(1)
		frozen := time.Date(2026, time.October, 17, 0, 0, 0, 0, time.UTC)
		c := accesscontrol.NewControllerWithClock(accesscontrol.NewLogic(accesscontrol.NewDefaultSession(publisher)), func() time.Time { return frozen })
		ls, gls := createLs(), createEncryptingLs()

		grantees := []*ecdsa.PublicKey{&getPrivKey(0).PublicKey, &getPrivKey(2).PublicKey}
		_, eglRef, href, _, err := c.UpdateHandler(ctx, ls, gls, swarm.ZeroAddress, swarm.ZeroAddress, &publisher.PublicKey, grantees, nil)
		require.NoError(t, err)
		_, nonce := latestAct(t, ls, href)
		prev := binary.BigEndian.Uint64(nonce)
		assert.Equal(t, uint64(frozen.UnixNano()), prev)

		for _, g := range grantees {
			frozen = frozen.Add(-time.Hour)
			time.Sleep(time.Second)
			_, eglRef, href, _, err = c.UpdateHandler(ctx, ls, gls, eglRef, href, &publisher.PublicKey, nil, []*ecdsa.PublicKey{g})
			require.NoError(t, err)
			_, nonce = latestAct(t, ls, href)
			n := binary.BigEndian.Uint64(nonce)
			assert.Equal(t, prev+1, n)
			prev = n
		}
	})
}

// A revoke must remove the key or fail, never write a new ACT that still holds the revoked party.
func TestRevokeIsCompleteOrFails(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	publisher := getPrivKey(1)
	c := accesscontrol.NewController(accesscontrol.NewLogic(accesscontrol.NewDefaultSession(publisher)))
	ls, gls := createLs(), createEncryptingLs()

	t.Run("non-member", func(t *testing.T) {
		t.Parallel()
		_, eglRef, href, _, err := c.UpdateHandler(ctx, ls, gls, swarm.ZeroAddress, swarm.ZeroAddress, &publisher.PublicKey,
			[]*ecdsa.PublicKey{&getPrivKey(0).PublicKey}, nil)
		require.NoError(t, err)
		_, _, _, _, err = c.UpdateHandler(ctx, ls, gls, eglRef, href, &publisher.PublicKey, nil, []*ecdsa.PublicKey{&getPrivKey(2).PublicKey})
		assert.ErrorIs(t, err, accesscontrol.ErrRevocationIncomplete)
	})

	t.Run("duplicates in a stored list", func(t *testing.T) {
		t.Parallel()
		k0, k2 := &getPrivKey(0).PublicKey, &getPrivKey(2).PublicKey
		data, err := accesscontrol.Serialize([]*ecdsa.PublicKey{k0, k2, k0})
		require.NoError(t, err)
		ref, err := gls.Save(ctx, data)
		require.NoError(t, err)
		gl, err := accesscontrol.NewGranteeListReference(ctx, gls, swarm.NewAddress(ref))
		require.NoError(t, err)
		assert.Len(t, gl.Get(), 2)
		require.NoError(t, gl.Remove([]*ecdsa.PublicKey{k0}))
		assert.Equal(t, []*ecdsa.PublicKey{k2}, gl.Get())
	})
}

func TestSessionRejectsOffCurveKeys(t *testing.T) {
	t.Parallel()
	s := accesscontrol.NewDefaultSession(getPrivKey(1))

	//nolint:staticcheck // SA1019: an off-curve point can only be built from raw coordinates
	offCurve := &ecdsa.PublicKey{Curve: btcec.S256(), X: big.NewInt(1), Y: big.NewInt(1)}
	_, err := s.Key(offCurve, [][]byte{{0}})
	assert.ErrorIs(t, err, accesscontrol.ErrInvalidPublicKey)

	p256, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	_, err = s.Key(&p256.PublicKey, [][]byte{{0}})
	assert.ErrorIs(t, err, accesscontrol.ErrInvalidPublicKey)

	_, err = s.Key(&ecdsa.PublicKey{Curve: btcec.S256()}, [][]byte{{0}})
	assert.ErrorIs(t, err, accesscontrol.ErrInvalidPublicKey)
}

// A timestamp before the first ACT version is an error, not the oldest version.
func TestDownloadBeforeFirstVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	publisher := getPrivKey(1)
	c := accesscontrol.NewController(accesscontrol.NewLogic(accesscontrol.NewDefaultSession(publisher)))
	ls := createLs()
	ref := randRef(t)

	_, href, encRef, err := c.UploadHandler(ctx, ls, ref, &publisher.PublicKey, swarm.ZeroAddress)
	require.NoError(t, err)

	decRef, err := c.DownloadHandler(ctx, ls, encRef, &publisher.PublicKey, href, accesscontrol.LatestTimestamp)
	require.NoError(t, err)
	assert.Equal(t, ref, decRef)

	_, err = c.DownloadHandler(ctx, ls, encRef, &publisher.PublicKey, href, time.Now().Add(-time.Hour).Unix())
	assert.ErrorIs(t, err, accesscontrol.ErrNotFound)
}

// latestAccessKey returns the access key and nonce of the latest ACT, read through the publisher's entry.
func latestAccessKey(t *testing.T, ls file.LoadSaver, historyRef swarm.Address, publisher *ecdsa.PrivateKey) ([]byte, []byte) {
	t.Helper()
	act, actNonce := latestAct(t, ls, historyRef)
	lk, akd := row(t, accesscontrol.NewDefaultSession(publisher), &publisher.PublicKey, actNonce)
	return transcrypt(t, akd, getRow(t, act, lk)), actNonce
}

// The publisher's key in a grantee list used to create a new access key in the middle of an update:
// grantees added before it kept the old key and could not read later uploads, and on a grant the new
// key was wrapped under the old nonce.
func TestPublisherIsNotAGrantee(t *testing.T) {
	t.Parallel()
	publisher, a, b := getPrivKey(1), getPrivKey(0), getPrivKey(2)
	c := accesscontrol.NewController(accesscontrol.NewLogic(accesscontrol.NewDefaultSession(publisher)))
	readers := map[string]*accesscontrol.ControllerStruct{
		"A": accesscontrol.NewController(accesscontrol.NewLogic(accesscontrol.NewDefaultSession(a))),
		"B": accesscontrol.NewController(accesscontrol.NewLogic(accesscontrol.NewDefaultSession(b))),
	}
	canRead := func(t *testing.T, ls file.LoadSaver, historyRef swarm.Address, names ...string) {
		t.Helper()
		ref := randRef(t)
		_, _, encRef, err := c.UploadHandler(context.Background(), ls, ref, &publisher.PublicKey, historyRef)
		require.NoError(t, err)
		for _, name := range names {
			got, err := readers[name].DownloadHandler(context.Background(), ls, encRef, &publisher.PublicKey, historyRef, accesscontrol.LatestTimestamp)
			require.NoError(t, err)
			assert.Equal(t, ref, got, "%s cannot read a later upload", name)
		}
	}

	t.Run("in a new list", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		ls, gls := createLs(), createEncryptingLs()
		_, eglRef, href, _, err := c.UpdateHandler(ctx, ls, gls, swarm.ZeroAddress, swarm.ZeroAddress, &publisher.PublicKey,
			[]*ecdsa.PublicKey{&a.PublicKey, &publisher.PublicKey, &b.PublicKey}, nil)
		require.NoError(t, err)
		canRead(t, ls, href, "A", "B")
		gl, err := c.Get(ctx, gls, &publisher.PublicKey, eglRef)
		require.NoError(t, err)
		assert.Len(t, gl, 2)
	})

	t.Run("granted", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ctx := context.Background()
			ls, gls := createLs(), createEncryptingLs()
			_, eglRef, href, _, err := c.UpdateHandler(ctx, ls, gls, swarm.ZeroAddress, swarm.ZeroAddress, &publisher.PublicKey,
				[]*ecdsa.PublicKey{&a.PublicKey}, nil)
			require.NoError(t, err)
			ak1, nonce1 := latestAccessKey(t, ls, href, publisher)

			time.Sleep(time.Second)
			_, _, _, _, err = c.UpdateHandler(ctx, ls, gls, eglRef, href, &publisher.PublicKey, []*ecdsa.PublicKey{&publisher.PublicKey}, nil)
			assert.ErrorIs(t, err, accesscontrol.ErrNothingToAdd)

			_, _, href, _, err = c.UpdateHandler(ctx, ls, gls, eglRef, href, &publisher.PublicKey,
				[]*ecdsa.PublicKey{&publisher.PublicKey, &b.PublicKey}, nil)
			require.NoError(t, err)
			ak2, nonce2 := latestAccessKey(t, ls, href, publisher)
			assert.Equal(t, ak1, ak2, "a grant must not create an access key")
			assert.Equal(t, nonce1, nonce2)
			canRead(t, ls, href, "A", "B")
		})
	})

	t.Run("in a stored list on revoke", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ctx := context.Background()
			ls, gls := createLs(), createEncryptingLs()
			_, _, href, _, err := c.UpdateHandler(ctx, ls, gls, swarm.ZeroAddress, swarm.ZeroAddress, &publisher.PublicKey,
				[]*ecdsa.PublicKey{&a.PublicKey, &b.PublicKey}, nil)
			require.NoError(t, err)
			_, nonce1 := latestAccessKey(t, ls, href, publisher)

			// a list stored before the publisher was kept out, encrypted the legacy way
			data, err := accesscontrol.Serialize([]*ecdsa.PublicKey{&a.PublicKey, &publisher.PublicKey, &b.PublicKey})
			require.NoError(t, err)
			glRef, err := gls.Save(ctx, data)
			require.NoError(t, err)
			keys, err := accesscontrol.NewDefaultSession(publisher).Key(&publisher.PublicKey, [][]byte{{1}})
			require.NoError(t, err)
			legacyEglRef := swarm.NewAddress(transcrypt(t, keys[0], glRef))

			time.Sleep(time.Second)
			_, eglRef, href, _, err := c.UpdateHandler(ctx, ls, gls, legacyEglRef, href, &publisher.PublicKey, nil, []*ecdsa.PublicKey{&b.PublicKey})
			require.NoError(t, err)
			_, nonce2 := latestAccessKey(t, ls, href, publisher)
			assert.NotEqual(t, nonce1, nonce2, "a revoke creates an access key with a new nonce")
			canRead(t, ls, href, "A")
			gl, err := c.Get(ctx, gls, &publisher.PublicKey, eglRef)
			require.NoError(t, err)
			require.Len(t, gl, 1)
			assert.True(t, gl[0].Equal(&a.PublicKey))
		})
	})
}

// Only AddPublisher creates an access key; adding the publisher as a grantee leaves it unchanged.
func TestAddGranteePublisherKeepsAccessKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	publisher := getPrivKey(1)
	s := accesscontrol.NewDefaultSession(publisher)
	al := accesscontrol.NewLogic(s)
	act := kvsmock.NewReference(swarm.RandAddress(t)) // a store of its own: kvsmock.New() shares one map
	actNonce := []byte{0, 0, 0, 0, 0, 0, 0, 1}

	require.NoError(t, al.AddPublisher(ctx, act, &publisher.PublicKey, actNonce))
	lk, akd := row(t, s, &publisher.PublicKey, actNonce)
	before := transcrypt(t, akd, getRow(t, act, lk))
	require.NoError(t, al.AddGrantee(ctx, act, &publisher.PublicKey, &publisher.PublicKey, actNonce))
	after := transcrypt(t, akd, getRow(t, act, lk))
	assert.Equal(t, before, after)
}

// Content references used to be encrypted under the access key in counter mode from counter 0, so every
// reference under one access key shared the same pad. One known reference (a public link, a feed)
// then decrypted every other reference under that key without the access key.
func TestReferenceKeystreamIsNotReused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	publisher := getPrivKey(1)
	c := accesscontrol.NewController(accesscontrol.NewLogic(accesscontrol.NewDefaultSession(publisher)))
	ls := createLs()

	// ACT uploads force payload encryption, so references are 64 bytes: content hash followed by the content key.
	ref1 := swarm.NewAddress(encryption.GenerateRandomKey(encryption.ReferenceSize))
	ref2 := swarm.NewAddress(encryption.GenerateRandomKey(encryption.ReferenceSize))

	_, href, encRef1, err := c.UploadHandler(ctx, ls, ref1, &publisher.PublicKey, swarm.ZeroAddress)
	require.NoError(t, err)
	_, _, encRef2, err := c.UploadHandler(ctx, ls, ref2, &publisher.PublicKey, href)
	require.NoError(t, err)
	for _, tc := range []struct{ ref, encRef swarm.Address }{{ref1, encRef1}, {ref2, encRef2}} {
		decRef, err := c.DownloadHandler(ctx, ls, tc.encRef, &publisher.PublicKey, href, accesscontrol.LatestTimestamp)
		require.NoError(t, err)
		assert.Equal(t, tc.ref, decRef)
	}

	// Eve knows ref1 and holds both encrypted references.
	body1, body2 := encRef1.Bytes()[:encryption.ReferenceSize], encRef2.Bytes()[:encryption.ReferenceSize]
	pad := xor(body1, ref1.Bytes())
	assert.NotEqual(t, ref2.Bytes(), xor(body2, pad), "one known reference decrypts every other reference under the access key")
}

// References published before the per-reference nonce are encrypted with the access key itself
// and stay readable: 64 bytes for encrypted content, 32 bytes for unencrypted content.
func TestLegacyReferencesDecrypt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	publisher := getPrivKey(1)
	grantee := getPrivKey(0)
	c := accesscontrol.NewController(accesscontrol.NewLogic(accesscontrol.NewDefaultSession(publisher)))
	granteeCtrl := accesscontrol.NewController(accesscontrol.NewLogic(accesscontrol.NewDefaultSession(grantee)))
	ls, gls := createLs(), createEncryptingLs()
	l := writeLegacyAct(t, ls, gls, publisher, &grantee.PublicKey)

	ak, actNonce := latestAccessKey(t, ls, l.historyRef, publisher)
	require.Nil(t, actNonce)
	for _, plain := range []swarm.Address{randRef(t), swarm.RandAddress(t)} {
		legacy := swarm.NewAddress(transcrypt(t, ak, plain.Bytes()))
		for name, ctrl := range map[string]*accesscontrol.ControllerStruct{"publisher": c, "grantee": granteeCtrl} {
			decRef, err := ctrl.DownloadHandler(ctx, ls, legacy, &publisher.PublicKey, l.historyRef, accesscontrol.LatestTimestamp)
			require.NoError(t, err, name)
			assert.Equal(t, plain, decRef, "%s reads a %d-byte legacy reference", name, len(plain.Bytes()))
		}
	}
}

// A published reference is legacy (32 or 64 bytes) or encrypted reference ‖ nonce ‖ version byte,
// with an odd length and the version byte a positive multiple of the nonce length.
func TestSealedRefParsing(t *testing.T) {
	t.Parallel()
	sealed := func(nonceLen int, vb byte) []byte {
		b := make([]byte, encryption.ReferenceSize+nonceLen+1)
		b[len(b)-1] = vb
		return b
	}
	for _, tc := range []struct {
		name    string
		b       []byte
		version int
		err     error
	}{
		{"legacy unencrypted content", make([]byte, swarm.HashSize), 0, nil},
		{"legacy encrypted content", make([]byte, encryption.ReferenceSize), 0, nil},
		{"version 1, 16-byte nonce", sealed(16, 16), 1, nil},
		{"version 1, 32-byte nonce", sealed(32, 32), 1, nil},
		{"version 2", sealed(16, 32), 2, accesscontrol.ErrUnsupportedReferenceVersion},
		{"version byte below the nonce length", sealed(16, 3), 0, accesscontrol.ErrInvalidReference},
		{"version byte not a multiple of the nonce length", sealed(16, 17), 0, accesscontrol.ErrInvalidReference},
		{"version byte zero", sealed(16, 0), 0, accesscontrol.ErrInvalidReference},
		{"nonce length not dividing", sealed(18, 16), 0, accesscontrol.ErrInvalidReference},
		{"version byte without a nonce", make([]byte, encryption.ReferenceSize+1), 0, accesscontrol.ErrInvalidReference},
		{"even length with a nonce", make([]byte, encryption.ReferenceSize+16), 0, accesscontrol.ErrInvalidReference},
		{"former 96-byte grantee list reference", make([]byte, encryption.ReferenceSize+32), 0, accesscontrol.ErrInvalidReference},
		{"short", make([]byte, 31), 0, accesscontrol.ErrInvalidReference},
		{"empty", nil, 0, accesscontrol.ErrInvalidReference},
	} {
		version, body, nonce, err := accesscontrol.ParseSealedRef(tc.b)
		if tc.err != nil {
			assert.ErrorIs(t, err, tc.err, tc.name)
			continue
		}
		require.NoError(t, err, tc.name)
		assert.Equal(t, tc.version, version, tc.name)
		if version == 0 {
			assert.Equal(t, tc.b, body, tc.name)
			assert.Nil(t, nonce, tc.name)
		} else {
			assert.Equal(t, tc.b[:encryption.ReferenceSize], body, tc.name)
			assert.Equal(t, tc.b[encryption.ReferenceSize:len(tc.b)-1], nonce, tc.name)
		}
	}
}

// Published references from EncryptRef and the grantee list are version 1 with a 16-byte nonce,
// and a short plain reference is refused rather than encrypted without content encryption.
func TestPublishedReferencesAreVersion1(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		publisher := getPrivKey(1)
		c := accesscontrol.NewController(accesscontrol.NewLogic(accesscontrol.NewDefaultSession(publisher)))
		ls, gls := createLs(), createEncryptingLs()

		_, href, encRef, err := c.UploadHandler(ctx, ls, randRef(t), &publisher.PublicKey, swarm.ZeroAddress)
		require.NoError(t, err)
		time.Sleep(time.Second)
		_, eglRef, _, _, err := c.UpdateHandler(ctx, ls, gls, swarm.ZeroAddress, href, &publisher.PublicKey,
			[]*ecdsa.PublicKey{&getPrivKey(0).PublicKey}, nil)
		require.NoError(t, err)
		for name, r := range map[string]swarm.Address{"content": encRef, "grantee list": eglRef} {
			require.Len(t, r.Bytes(), accesscontrol.SealedRefLen, name)
			version, _, nonce, err := accesscontrol.ParseSealedRef(r.Bytes())
			require.NoError(t, err, name)
			assert.Equal(t, 1, version, name)
			assert.Len(t, nonce, accesscontrol.RefNonceLen, name)
		}

		_, _, _, err = c.UploadHandler(ctx, ls, swarm.RandAddress(t), &publisher.PublicKey, href)
		assert.ErrorIs(t, err, accesscontrol.ErrInvalidReference)
	})
}

// History entries are keyed by second and "latest" is the greatest key. A revoke stored after the clock
// stepped back would sit below the grant and stay hidden: uploads would still use the old access key.
// Reported by sbackend123.
func TestRevokeAfterClockStepBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	publisher, alice, bob := getPrivKey(1), getPrivKey(0), getPrivKey(2)
	clock := time.Date(2026, time.October, 30, 15, 0, 0, 0, time.UTC)
	c := accesscontrol.NewControllerWithClock(accesscontrol.NewLogic(accesscontrol.NewDefaultSession(publisher)), func() time.Time { return clock })
	aliceCtrl := accesscontrol.NewController(accesscontrol.NewLogic(accesscontrol.NewDefaultSession(alice)))
	bobCtrl := accesscontrol.NewController(accesscontrol.NewLogic(accesscontrol.NewDefaultSession(bob)))
	ls, gls := createLs(), createEncryptingLs()

	_, eglRef, href, _, err := c.UpdateHandler(ctx, ls, gls, swarm.ZeroAddress, swarm.ZeroAddress, &publisher.PublicKey,
		[]*ecdsa.PublicKey{&alice.PublicKey, &bob.PublicKey}, nil)
	require.NoError(t, err)

	clock = clock.Add(-2 * time.Second)
	_, eglRef, href, _, err = c.UpdateHandler(ctx, ls, gls, eglRef, href, &publisher.PublicKey, nil, []*ecdsa.PublicKey{&alice.PublicKey})
	require.NoError(t, err)
	require.NotEqual(t, swarm.ZeroAddress, eglRef)

	ref := randRef(t)
	_, _, encRef, err := c.UploadHandler(ctx, ls, ref, &publisher.PublicKey, href)
	require.NoError(t, err)

	decRef, err := bobCtrl.DownloadHandler(ctx, ls, encRef, &publisher.PublicKey, href, accesscontrol.LatestTimestamp)
	require.NoError(t, err)
	assert.Equal(t, ref, decRef, "the remaining grantee reads the upload")

	decRef, err = aliceCtrl.DownloadHandler(ctx, ls, encRef, &publisher.PublicKey, href, accesscontrol.LatestTimestamp)
	if err == nil {
		assert.NotEqual(t, ref, decRef, "the revoked grantee reads an upload made after the revoke")
	}
}

// Two updates in one second both land, the second as the latest entry.
func TestUpdatesInOneSecond(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	publisher := getPrivKey(1)
	frozen := time.Date(2026, time.October, 30, 15, 0, 0, 0, time.UTC)
	c := accesscontrol.NewControllerWithClock(accesscontrol.NewLogic(accesscontrol.NewDefaultSession(publisher)), func() time.Time { return frozen })
	ls, gls := createLs(), createEncryptingLs()

	_, eglRef, href, _, err := c.UpdateHandler(ctx, ls, gls, swarm.ZeroAddress, swarm.ZeroAddress, &publisher.PublicKey,
		[]*ecdsa.PublicKey{&getPrivKey(0).PublicKey}, nil)
	require.NoError(t, err)
	_, eglRef, href, _, err = c.UpdateHandler(ctx, ls, gls, eglRef, href, &publisher.PublicKey,
		[]*ecdsa.PublicKey{&getPrivKey(2).PublicKey}, nil)
	require.NoError(t, err)

	gl, err := c.Get(ctx, gls, &publisher.PublicKey, eglRef)
	require.NoError(t, err)
	assert.Len(t, gl, 2)
	h, err := accesscontrol.NewHistoryReference(ls, href)
	require.NoError(t, err)
	latest, err := h.LatestTimestamp(ctx)
	require.NoError(t, err)
	assert.Equal(t, frozen.Unix()+1, latest)
}
