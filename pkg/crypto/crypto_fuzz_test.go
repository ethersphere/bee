// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package crypto_test

import (
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/crypto"
)

// FuzzDecodeSecp256k1PrivateKey fuzzes crypto.DecodeSecp256k1PrivateKey, which
// decodes raw private-key bytes. The target exercises the Bee-side length guard
// (len != 32 -> error) before btcec.PrivKeyFromBytes(data).ToECDSA(). It asserts
// no input length panics, and that a nil error implies a non-nil key decoded
// from exactly 32 bytes.
func FuzzDecodeSecp256k1PrivateKey(f *testing.F) {
	key, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		f.Fatal(err)
	}
	b, err := crypto.EncodeSecp256k1PrivateKey(key)
	if err != nil {
		f.Fatal(err)
	}

	f.Add(b)
	f.Add(make([]byte, 32))
	f.Add([]byte{})
	f.Add(make([]byte, 31))
	f.Add(make([]byte, 33))

	f.Fuzz(func(t *testing.T, data []byte) {
		k, err := crypto.DecodeSecp256k1PrivateKey(data)
		if err != nil {
			return
		}
		if k == nil {
			t.Fatal("nil error but nil private key")
		}
		if len(data) != 32 {
			t.Fatalf("nil error but data length %d != 32", len(data))
		}
	})
}

// FuzzDecodeSecp256k1PrivateKeyHex fuzzes crypto.DecodeSecp256k1PrivateKeyHex,
// which parses a private key supplied by the operator as hex text. It asserts
// that a nil error implies a valid key whose hex encoding equals the input
// without prefix and whitespace, that errors wrap
// ErrInvalidSecp256k1PrivateKey, and that errors never repeat the input.
func FuzzDecodeSecp256k1PrivateKeyHex(f *testing.F) {
	key, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		f.Fatal(err)
	}
	b, err := crypto.EncodeSecp256k1PrivateKey(key)
	if err != nil {
		f.Fatal(err)
	}
	valid := hex.EncodeToString(b)

	f.Add(valid)
	f.Add("0x" + valid)
	f.Add(" 0X" + strings.ToUpper(valid) + "\n")
	f.Add("")
	f.Add("0x")
	f.Add(valid[:63])
	f.Add(valid + "0")
	f.Add(strings.Repeat("0", 64))
	f.Add(strings.Repeat("f", 64))
	f.Add("fffffffffffffffffffffffffffffffebaaedce6af48a03bbfd25e8cd0364141")
	f.Add("fffffffffffffffffffffffffffffffebaaedce6af48a03bbfd25e8cd0364140")

	f.Fuzz(func(t *testing.T, s string) {
		k, err := crypto.DecodeSecp256k1PrivateKeyHex(s)
		if err != nil {
			if !errors.Is(err, crypto.ErrInvalidSecp256k1PrivateKey) {
				t.Fatalf("error does not wrap ErrInvalidSecp256k1PrivateKey: %v", err)
			}
			if trimmed := strings.TrimSpace(s); len(trimmed) >= 8 && strings.Contains(err.Error(), trimmed) {
				t.Fatal("error repeats the input")
			}
			return
		}
		if err := crypto.CheckSecp256k1PrivateKey(k); err != nil {
			t.Fatalf("decoded key is invalid: %v", err)
		}
		enc, err := crypto.EncodeSecp256k1PrivateKey(k)
		if err != nil {
			t.Fatal(err)
		}
		want := strings.TrimSpace(s)
		if strings.HasPrefix(want, "0x") || strings.HasPrefix(want, "0X") {
			want = want[2:]
		}
		if got := hex.EncodeToString(enc); got != strings.ToLower(want) {
			t.Fatalf("round trip: got %s, want %s", got, strings.ToLower(want))
		}
	})
}
