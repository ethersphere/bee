// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package accesscontrol_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"strconv"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/accesscontrol"
	"github.com/ethersphere/bee/v2/pkg/encryption"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// FuzzParseSealedRef fuzzes the published reference parser, which reads references
// from download requests and grantee endpoints. It checks that every input is either
// rejected with a known error or splits into parts that rebuild it exactly, with the
// version byte consistent with the nonce length.
func FuzzParseSealedRef(f *testing.F) {
	v1 := make([]byte, accesscontrol.SealedRefLen)
	for i := range v1 {
		v1[i] = byte(i)
	}
	v1[len(v1)-1] = byte(accesscontrol.RefNonceLen)

	f.Add(v1)
	f.Add([]byte{})
	f.Add(make([]byte, swarm.HashSize))
	f.Add(make([]byte, encryption.ReferenceSize))
	f.Add(make([]byte, encryption.ReferenceSize+1))
	f.Add(v1[:len(v1)-1])                                       // even length: version byte cut off
	f.Add(append(bytes.Clone(v1[:len(v1)-1]), 0))               // version byte 0
	f.Add(append(bytes.Clone(v1[:len(v1)-1]), 3*16))            // version 3
	f.Add(append(bytes.Clone(v1[:len(v1)-1]), 17))              // not a multiple of the nonce length
	f.Add(append(make([]byte, encryption.ReferenceSize), 1, 1)) // 1-byte nonce, version 1
	long := make([]byte, encryption.ReferenceSize+256+1)
	long[len(long)-1] = 0xff
	f.Add(long) // a 256-byte nonce: no version byte is a multiple of it

	f.Fuzz(func(t *testing.T, b []byte) {
		version, body, nonce, err := accesscontrol.ParseSealedRef(b)
		if err != nil {
			if !errors.Is(err, accesscontrol.ErrInvalidReference) && !errors.Is(err, accesscontrol.ErrUnsupportedReferenceVersion) {
				t.Fatalf("unexpected error for %d bytes: %v", len(b), err)
			}
			return
		}

		switch version {
		case 0:
			if len(b) != swarm.HashSize && len(b) != encryption.ReferenceSize {
				t.Fatalf("legacy reference of %d bytes", len(b))
			}
			if !bytes.Equal(body, b) || nonce != nil {
				t.Fatalf("legacy reference split into body %d bytes, nonce %d bytes", len(body), len(nonce))
			}
		case 1:
			if len(b)%2 != 1 || len(body) != encryption.ReferenceSize || len(nonce) == 0 {
				t.Fatalf("version 1 reference: %d bytes, body %d, nonce %d", len(b), len(body), len(nonce))
			}
			if int(b[len(b)-1]) != len(nonce) {
				t.Fatalf("version byte %d with a %d-byte nonce", b[len(b)-1], len(nonce))
			}
			rebuilt := append(append(bytes.Clone(body), nonce...), b[len(b)-1])
			if !bytes.Equal(rebuilt, b) {
				t.Fatal("parts do not rebuild the reference")
			}
		default:
			t.Fatalf("accepted unsupported version %d", version)
		}
	})
}

// FuzzActNonce fuzzes the access key nonce parser, which reads the "actnonce" metadata of
// history entries loaded from Swarm. It checks that every value is either rejected with
// ErrInvalidActNonce or is a positive decimal uint64 encoded big-endian in 8 bytes.
func FuzzActNonce(f *testing.F) {
	f.Add("1")
	f.Add("1767225600000000000")
	f.Add(strconv.FormatUint(^uint64(0), 10))
	f.Add("18446744073709551616") // overflows uint64
	f.Add("0")
	f.Add("")
	f.Add("-1")
	f.Add("+1")
	f.Add("0x10")
	f.Add("007")
	f.Add(" 1")

	f.Fuzz(func(t *testing.T, v string) {
		nonce, err := accesscontrol.ActNonce(map[string]string{"actnonce": v})
		if err != nil {
			if !errors.Is(err, accesscontrol.ErrInvalidActNonce) {
				t.Fatalf("unexpected error for %q: %v", v, err)
			}
			return
		}
		want, perr := strconv.ParseUint(v, 10, 64)
		if perr != nil || want == 0 {
			t.Fatalf("accepted %q", v)
		}
		if len(nonce) != 8 || binary.BigEndian.Uint64(nonce) != want {
			t.Fatalf("%q encoded as %x", v, nonce)
		}
	})
}

// A history entry without an access key nonce is legacy, not invalid.
func TestActNonceAbsentIsLegacy(t *testing.T) {
	t.Parallel()
	nonce, err := accesscontrol.ActNonce(map[string]string{})
	if err != nil || nonce != nil {
		t.Fatalf("got %x, %v; want nil, nil", nonce, err)
	}
}
