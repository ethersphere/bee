// Copyright 2020 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package crypto_test

import (
	"bytes"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

func TestGenerateSecp256k1Key(t *testing.T) {
	t.Parallel()

	k1, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}
	if k1 == nil {
		t.Fatal("nil key")
	}
	k2, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}
	if k2 == nil {
		t.Fatal("nil key")
	}

	if k1.Equal(k2) {
		t.Fatal("two generated keys are equal")
	}
}

func TestGenerateSecp256k1EDG(t *testing.T) {
	t.Parallel()

	k1, err := crypto.EDGSecp256_K1.Generate()
	if err != nil {
		t.Fatal(err)
	}
	if k1 == nil {
		t.Fatal("nil key")
	}
	k2, err := crypto.EDGSecp256_K1.Generate()
	if err != nil {
		t.Fatal(err)
	}
	if k2 == nil {
		t.Fatal("nil key")
	}

	if k1.Equal(k2) {
		t.Fatal("two generated keys are equal")
	}
}

func TestNewAddress(t *testing.T) {
	t.Parallel()

	k, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}
	a, err := crypto.NewOverlayAddress(k.PublicKey, 1, common.HexToHash("0x1").Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if l := len(a.Bytes()); l != 32 {
		t.Errorf("got address length %v, want %v", l, 32)
	}

	_, err = crypto.NewOverlayAddress(k.PublicKey, 1, nil)
	if !errors.Is(err, crypto.ErrBadHashLength) {
		t.Fatalf("expected %v, got %v", crypto.ErrBadHashLength, err)
	}
}

func TestEncodeSecp256k1PrivateKey(t *testing.T) {
	t.Parallel()

	k1, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}
	d, err := crypto.EncodeSecp256k1PrivateKey(k1)
	if err != nil {
		t.Fatal(err)
	}
	k2, err := crypto.DecodeSecp256k1PrivateKey(d)
	if err != nil {
		t.Fatal(err)
	}
	if !k1.Equal(k2) {
		t.Fatal("encoded and decoded keys are not equal")
	}
}

func TestEncodeSecp256k1EDG(t *testing.T) {
	t.Parallel()

	k1, err := crypto.EDGSecp256_K1.Generate()
	if err != nil {
		t.Fatal(err)
	}
	d, err := crypto.EDGSecp256_K1.Encode(k1)
	if err != nil {
		t.Fatal(err)
	}
	k2, err := crypto.EDGSecp256_K1.Decode(d)
	if err != nil {
		t.Fatal(err)
	}
	if !k1.Equal(k2) {
		t.Fatal("encoded and decoded keys are not equal")
	}
}

func TestSecp256k1PrivateKeyFromBytes(t *testing.T) {
	t.Parallel()

	data := []byte("data")

	k1 := crypto.Secp256k1PrivateKeyFromBytes(data)
	if k1 == nil {
		t.Fatal("nil key")
	}

	k2 := crypto.Secp256k1PrivateKeyFromBytes(data)
	if k2 == nil {
		t.Fatal("nil key")
	}

	if !k1.Equal(k2) {
		t.Fatal("two generated keys are not equal")
	}
}

func TestGenerateSecp256r1Key(t *testing.T) {
	t.Parallel()

	k1, err := crypto.GenerateSecp256r1Key()
	if err != nil {
		t.Fatal(err)
	}
	if k1 == nil {
		t.Fatal("nil key")
	}
	k2, err := crypto.GenerateSecp256r1Key()
	if err != nil {
		t.Fatal(err)
	}
	if k2 == nil {
		t.Fatal("nil key")
	}

	if k1.Equal(k2) {
		t.Fatal("two generated keys are equal")
	}
}

func TestGenerateSecp256r1EDG(t *testing.T) {
	t.Parallel()

	r1, err := crypto.EDGSecp256_R1.Generate()
	if err != nil {
		t.Fatal(err)
	}
	if r1 == nil {
		t.Fatal("nil key")
	}
	r2, err := crypto.EDGSecp256_R1.Generate()
	if err != nil {
		t.Fatal(err)
	}
	if r2 == nil {
		t.Fatal("nil key")
	}

	if r1.Equal(r2) {
		t.Fatal("two generated keys are equal")
	}
}

func TestEncodeSecp256r1PrivateKey(t *testing.T) {
	t.Parallel()

	r1, err := crypto.GenerateSecp256r1Key()
	if err != nil {
		t.Fatal(err)
	}
	d, err := crypto.EncodeSecp256r1PrivateKey(r1)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := crypto.DecodeSecp256r1PrivateKey(d)
	if err != nil {
		t.Fatal(err)
	}
	if !r1.Equal(r2) {
		t.Fatal("encoded and decoded keys are not equal")
	}
}

func TestEncodeSecp256r1EDG(t *testing.T) {
	t.Parallel()

	r1, err := crypto.EDGSecp256_R1.Generate()
	if err != nil {
		t.Fatal(err)
	}
	d, err := crypto.EDGSecp256_R1.Encode(r1)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := crypto.EDGSecp256_R1.Decode(d)
	if err != nil {
		t.Fatal(err)
	}
	if !r1.Equal(r2) {
		t.Fatal("encoded and decoded keys are not equal")
	}
}

func TestNewEthereumAddress(t *testing.T) {
	t.Parallel()

	privKeyHex := "2c26b46b68ffc68ff99b453c1d30413413422d706483bfa0f98a5e886266e7ae"
	privKeyBytes, err := hex.DecodeString(privKeyHex)
	if err != nil {
		t.Fatal(err)
	}
	privKey, err := crypto.DecodeSecp256k1PrivateKey(privKeyBytes)
	if err != nil {
		t.Fatal(err)
	}
	expectAddressHex := "2f63cbeb054ce76050827e42dd75268f6b9d87c5"
	expectAddress, err := hex.DecodeString(expectAddressHex)
	if err != nil {
		t.Fatal(err)
	}
	address, err := crypto.NewEthereumAddress(privKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(address, expectAddress) {
		t.Fatalf("address mismatch %x %x", address, expectAddress)
	}
}

func TestNewOverlayFromEthereumAddress(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		wantAddress     swarm.Address
		overlayID       uint64
		hash            []byte
		expectedAddress string
	}{
		{
			wantAddress:     swarm.MustParseHexAddress("1815cac638d1525b47f848daf02b7953e4edd15c"),
			overlayID:       1,
			hash:            common.HexToHash("0x1").Bytes(),
			expectedAddress: "a38f7a814d4b249ae9d3821e9b898019c78ac9abe248fff171782c32a3849a17",
		},
		{
			wantAddress:     swarm.MustParseHexAddress("1815cac638d1525b47f848daf02b7953e4edd15c"),
			overlayID:       1,
			hash:            common.HexToHash("0x2").Bytes(),
			expectedAddress: "c63c10b1728dfc463c64c264f71a621fe640196979375840be42dc496b702610",
		},
		{
			wantAddress:     swarm.MustParseHexAddress("d26bc1715e933bd5f8fad16310042f13abc16159"),
			overlayID:       2,
			hash:            common.HexToHash("0x1").Bytes(),
			expectedAddress: "9f421f9149b8e31e238cfbdc6e5e833bacf1e42f77f60874d49291292858968e",
		},
		{
			wantAddress:     swarm.MustParseHexAddress("ac485e3c63dcf9b4cda9f007628bb0b6fed1c063"),
			overlayID:       1,
			hash:            common.HexToHash("0x0").Bytes(),
			expectedAddress: "fe3a6d582c577404fb19df64a44e00d3a3b71230a8464c0dd34af3f0791b45f2",
		},
	}

	for _, tc := range testCases {

		gotAddress, err := crypto.NewOverlayFromEthereumAddress(tc.wantAddress.Bytes(), tc.overlayID, tc.hash)
		if err != nil {
			t.Fatal(err)
		}

		if l := len(gotAddress.Bytes()); l != swarm.HashSize {
			t.Errorf("got address length %v, want %v", l, swarm.HashSize)
		}

		wantAddress, err := swarm.ParseHexAddress(tc.expectedAddress)
		if err != nil {
			t.Fatal(err)
		}

		if !wantAddress.Equal(gotAddress) {
			t.Errorf("Expected %s, but got %s", wantAddress, gotAddress)
		}
	}
}

func TestDecodeSecp256k1PrivateKeyHex(t *testing.T) {
	t.Parallel()

	const (
		keyHex  = "4c0883a69102937d6231471b5dbb6204fe5129617082792ae468d01a3f362318"
		address = "2c7536e3605d9c16a7a3d7b1898e529396a65c23"
		// order is the order of the secp256k1 curve.
		order = "fffffffffffffffffffffffffffffffebaaedce6af48a03bbfd25e8cd0364141"
	)

	for _, tc := range []struct {
		name  string
		input string
		valid bool
	}{
		{name: "plain", input: keyHex, valid: true},
		{name: "0x prefix", input: "0x" + keyHex, valid: true},
		{name: "0X prefix", input: "0X" + keyHex, valid: true},
		{name: "upper case", input: strings.ToUpper(keyHex), valid: true},
		{name: "surrounding whitespace", input: "  0x" + keyHex + "\n", valid: true},
		{name: "empty", input: ""},
		{name: "too short", input: keyHex[:62]},
		{name: "too long", input: keyHex + "00"},
		{name: "not hex", input: "zz" + keyHex[2:]},
		{name: "inner whitespace", input: keyHex[:32] + " " + keyHex[33:]},
		{name: "zero", input: strings.Repeat("0", 64)},
		{name: "curve order", input: order},
		{name: "above curve order", input: strings.Repeat("f", 64)},
		{name: "curve order minus one", input: order[:63] + "0", valid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			k, err := crypto.DecodeSecp256k1PrivateKeyHex(tc.input)
			if !tc.valid {
				if !errors.Is(err, crypto.ErrInvalidSecp256k1PrivateKey) {
					t.Fatalf("got error %v, want %v", err, crypto.ErrInvalidSecp256k1PrivateKey)
				}
				if tc.input != "" && strings.Contains(err.Error(), strings.TrimSpace(tc.input)) {
					t.Fatal("error contains the private key")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := crypto.CheckSecp256k1PrivateKey(k); err != nil {
				t.Fatal(err)
			}
			if tc.name != "curve order minus one" {
				addr, err := crypto.NewEthereumAddress(k.PublicKey)
				if err != nil {
					t.Fatal(err)
				}
				if got := hex.EncodeToString(addr); got != address {
					t.Fatalf("got address %s, want %s", got, address)
				}
			}
		})
	}
}

func TestCheckSecp256k1PrivateKey(t *testing.T) {
	t.Parallel()

	k, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}
	if err := crypto.CheckSecp256k1PrivateKey(k); err != nil {
		t.Fatal(err)
	}

	r1, err := crypto.GenerateSecp256r1Key()
	if err != nil {
		t.Fatal(err)
	}
	if err := crypto.CheckSecp256k1PrivateKey(r1); !errors.Is(err, crypto.ErrInvalidSecp256k1PrivateKey) {
		t.Fatalf("secp256r1 key: got error %v, want %v", err, crypto.ErrInvalidSecp256k1PrivateKey)
	}

	zero, err := crypto.DecodeSecp256k1PrivateKey(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	if err := crypto.CheckSecp256k1PrivateKey(zero); !errors.Is(err, crypto.ErrInvalidSecp256k1PrivateKey) {
		t.Fatalf("zero key: got error %v, want %v", err, crypto.ErrInvalidSecp256k1PrivateKey)
	}

	if err := crypto.CheckSecp256k1PrivateKey(nil); !errors.Is(err, crypto.ErrInvalidSecp256k1PrivateKey) {
		t.Fatalf("nil key: got error %v, want %v", err, crypto.ErrInvalidSecp256k1PrivateKey)
	}
}
