// Copyright 2020 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package file_test

import (
	"bytes"
	"crypto/elliptic"
	"encoding/hex"
	"errors"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/btcsuite/btcd/btcec/v2"
	ethcrypto "github.com/ethereum/go-ethereum/crypto"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/keystore"
	"github.com/ethersphere/bee/v2/pkg/keystore/file"
	"github.com/ethersphere/bee/v2/pkg/keystore/test"
)

func TestService(t *testing.T) {
	t.Parallel()

	t.Run("EDGSecp256_K1", func(t *testing.T) {
		test.Service(t, file.New(t.TempDir()), crypto.EDGSecp256_K1)
	})

	t.Run("EDGSecp256_R1", func(t *testing.T) {
		test.Service(t, file.New(t.TempDir()), crypto.EDGSecp256_R1)
	})
}

func TestDeprecatedEllipticMarshal(t *testing.T) {
	t.Parallel()

	t.Run("EDGSecp256_K1", func(t *testing.T) {
		pk, err := crypto.EDGSecp256_K1.Generate()
		if err != nil {
			t.Fatal(err)
		}

		pubBytes := ethcrypto.S256().Marshal(pk.X, pk.Y)
		if len(pubBytes) != 65 {
			t.Fatalf("public key bytes length mismatch")
		}

		// nolint:staticcheck
		pubBytesDeprecated := elliptic.Marshal(btcec.S256(), pk.X, pk.Y)

		if !bytes.Equal(pubBytes, pubBytesDeprecated) {
			t.Fatalf("public key bytes mismatch")
		}
	})

	t.Run("EDGSecp256_R1", func(t *testing.T) {
		pk, err := crypto.EDGSecp256_R1.Generate()
		if err != nil {
			t.Fatal(err)
		}

		pkECDH, err := pk.ECDH()
		if err != nil {
			t.Fatalf("ecdh failed: %v", err)
		}

		pubBytes := pkECDH.PublicKey().Bytes()
		if len(pubBytes) != 65 {
			t.Fatalf("public key bytes length mismatch")
		}

		// nolint:staticcheck
		pubBytesDeprecated := elliptic.Marshal(elliptic.P256(), pk.X, pk.Y)

		if !bytes.Equal(pubBytes, pubBytesDeprecated) {
			t.Fatalf("public key bytes mismatch")
		}
	})
}

// TestDecryptKeyGethKeyfile decrypts a key file written by go-ethereum's
// keystore.EncryptKey, the format users bring from Ethereum wallets.
func TestDecryptKeyGethKeyfile(t *testing.T) {
	t.Parallel()

	data, err := os.ReadFile("testdata/geth-keyfile.json")
	if err != nil {
		t.Fatal(err)
	}

	pk, err := file.DecryptKey(data, "geth-password", crypto.EDGSecp256_K1)
	if err != nil {
		t.Fatal(err)
	}
	addr, err := crypto.NewEthereumAddress(pk.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := hex.EncodeToString(addr), "2c7536e3605d9c16a7a3d7b1898e529396a65c23"; got != want {
		t.Fatalf("got address %s, want %s", got, want)
	}

	if _, err := file.DecryptKey(data, "wrong password", crypto.EDGSecp256_K1); !errors.Is(err, keystore.ErrInvalidPassword) {
		t.Fatalf("got error %v, want %v", err, keystore.ErrInvalidPassword)
	}
}

// TestDecryptKeyInvalidIV checks that an IV of the wrong length is an error. The
// MAC does not cover the IV, so it stays valid.
func TestDecryptKeyInvalidIV(t *testing.T) {
	t.Parallel()

	data, err := os.ReadFile("testdata/geth-keyfile.json")
	if err != nil {
		t.Fatal(err)
	}
	ivField := regexp.MustCompile(`"iv":\s*"[0-9a-f]{32}"`)
	if !ivField.Match(data) {
		t.Fatal("no iv in the key file")
	}

	for _, iv := range []string{"", "00", strings.Repeat("0", 34)} {
		invalid := ivField.ReplaceAll(data, []byte(`"iv":"`+iv+`"`))
		_, err := file.DecryptKey(invalid, "geth-password", crypto.EDGSecp256_K1)
		if err == nil || !strings.Contains(err.Error(), "invalid IV") {
			t.Fatalf("iv %q: got error %v, want an invalid IV error", iv, err)
		}
	}
}

func TestImportKey(t *testing.T) {
	t.Parallel()

	s := file.New(t.TempDir())
	first, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}
	second, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}

	if err := s.ImportKey("swarm", "pass", first, crypto.EDGSecp256_K1); err != nil {
		t.Fatal(err)
	}
	// importing under a taken name is refused
	if err := s.ImportKey("swarm", "pass", second, crypto.EDGSecp256_K1); !errors.Is(err, file.ErrKeyExists) {
		t.Fatalf("got error %v, want %v", err, file.ErrKeyExists)
	}

	got, created, err := s.Key("swarm", "pass", crypto.EDGSecp256_K1)
	if err != nil {
		t.Fatal(err)
	}
	if created || !got.Equal(first) {
		t.Fatal("stored key is not the imported one")
	}
}

func TestRead(t *testing.T) {
	t.Parallel()

	s := file.New(t.TempDir())

	if _, err := s.Read("swarm"); !errors.Is(err, file.ErrKeyNotFound) {
		t.Fatalf("got error %v, want %v", err, file.ErrKeyNotFound)
	}

	pk, _, err := s.Key("swarm", "pass", crypto.EDGSecp256_K1)
	if err != nil {
		t.Fatal(err)
	}

	data, err := s.Read("swarm")
	if err != nil {
		t.Fatal(err)
	}
	got, err := file.DecryptKey(data, "pass", crypto.EDGSecp256_K1)
	if err != nil {
		t.Fatal(err)
	}
	if !pk.Equal(got) {
		t.Fatal("read key file does not hold the stored key")
	}
}
