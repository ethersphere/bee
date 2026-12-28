// Copyright 2020 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package crypto

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"golang.org/x/crypto/sha3"
)

// RecoverFunc is a function to recover the public key from a signature
type RecoverFunc func(signature, data []byte) (*ecdsa.PublicKey, error)

var ErrBadHashLength = errors.New("wrong block hash length")

const (
	AddressSize = 20
)

// NewOverlayAddress constructs a Swarm Address from ECDSA public key.
func NewOverlayAddress(p ecdsa.PublicKey, networkID uint64, nonce []byte) (swarm.Address, error) {
	ethAddr, err := NewEthereumAddress(p)
	if err != nil {
		return swarm.ZeroAddress, err
	}

	if len(nonce) != 32 {
		return swarm.ZeroAddress, ErrBadHashLength
	}

	return NewOverlayFromEthereumAddress(ethAddr, networkID, nonce)
}

// NewOverlayFromEthereumAddress constructs a Swarm Address for an Ethereum address.
func NewOverlayFromEthereumAddress(ethAddr []byte, networkID uint64, nonce []byte) (swarm.Address, error) {
	netIDBytes := make([]byte, 8)

	binary.LittleEndian.PutUint64(netIDBytes, networkID)

	data := append(ethAddr, netIDBytes...)
	data = append(data, nonce...)
	h, err := LegacyKeccak256(data)
	if err != nil {
		return swarm.ZeroAddress, err
	}
	return swarm.NewAddress(h[:]), nil
}

// GenerateSecp256k1Key generates an ECDSA private key using
// secp256k1 elliptic curve.
func GenerateSecp256k1Key() (*ecdsa.PrivateKey, error) {
	return ecdsa.GenerateKey(btcec.S256(), rand.Reader)
}

// EncodeSecp256k1PrivateKey encodes raw ECDSA private key.
func EncodeSecp256k1PrivateKey(k *ecdsa.PrivateKey) ([]byte, error) {
	//nolint:staticcheck // SA1019: ecdsa fields are deprecated, but secp256k1 is not supported by crypto/ecdh
	pvk, _ := btcec.PrivKeyFromBytes(k.D.Bytes())
	return pvk.Serialize(), nil
}

// EncodeSecp256k1PublicKey encodes raw ECDSA public key in a 33-byte compressed format.
func EncodeSecp256k1PublicKey(k *ecdsa.PublicKey) []byte {
	var x, y btcec.FieldVal
	//nolint:staticcheck // SA1019: ecdsa fields are deprecated, but secp256k1 is not supported by crypto/ecdh
	x.SetByteSlice(k.X.Bytes())
	//nolint:staticcheck // SA1019: ecdsa fields are deprecated, but secp256k1 is not supported by crypto/ecdh
	y.SetByteSlice(k.Y.Bytes())
	return btcec.NewPublicKey(&x, &y).SerializeCompressed()
}

// DecodeSecp256k1PrivateKey decodes raw ECDSA private key.
func DecodeSecp256k1PrivateKey(data []byte) (*ecdsa.PrivateKey, error) {
	if l := len(data); l != btcec.PrivKeyBytesLen {
		return nil, fmt.Errorf("secp256k1 data size %d expected %d", l, btcec.PrivKeyBytesLen)
	}
	pvk, _ := btcec.PrivKeyFromBytes(data)
	return pvk.ToECDSA(), nil
}

// ErrInvalidSecp256k1PrivateKey is returned for a private key that is not a
// valid secp256k1 private key.
var ErrInvalidSecp256k1PrivateKey = errors.New("invalid secp256k1 private key")

// DecodeSecp256k1PrivateKeyHex decodes a secp256k1 private key written as 64
// hex characters, the form in which Ethereum wallets export private keys. A 0x
// prefix and surrounding whitespace are accepted. Errors never include the
// input, which is secret.
func DecodeSecp256k1PrivateKeyHex(s string) (*ecdsa.PrivateKey, error) {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		s = s[2:]
	}
	if len(s) != 2*btcec.PrivKeyBytesLen {
		return nil, fmt.Errorf("%w: want %d hex characters, got %d", ErrInvalidSecp256k1PrivateKey, 2*btcec.PrivKeyBytesLen, len(s))
	}
	b, err := hex.DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("%w: not hex encoded", ErrInvalidSecp256k1PrivateKey)
	}
	// DecodeSecp256k1PrivateKey reduces the scalar modulo the curve order, so
	// the range is checked on the bytes first.
	d := new(big.Int).SetBytes(b)
	if d.Sign() == 0 || d.Cmp(btcec.S256().N) >= 0 {
		return nil, fmt.Errorf("%w: out of range", ErrInvalidSecp256k1PrivateKey)
	}
	return DecodeSecp256k1PrivateKey(b)
}

// CheckSecp256k1PrivateKey returns ErrInvalidSecp256k1PrivateKey unless k is a
// secp256k1 private key with a scalar between 1 and the curve order minus 1.
func CheckSecp256k1PrivateKey(k *ecdsa.PrivateKey) error {
	if k == nil || k.Curve != btcec.S256() {
		return ErrInvalidSecp256k1PrivateKey
	}
	//nolint:staticcheck // SA1019: ecdsa fields are deprecated, but secp256k1 is not supported by crypto/ecdh
	if k.D == nil || k.D.Sign() <= 0 || k.D.Cmp(btcec.S256().N) >= 0 {
		return ErrInvalidSecp256k1PrivateKey
	}
	return nil
}

// GenerateSecp256r1Key generates an ECDSA private key using
// secp256k1 elliptic curve.
func GenerateSecp256r1Key() (*ecdsa.PrivateKey, error) {
	return ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
}

// EncodeSecp256r1PrivateKey encodes raw ECDSA private key.
func EncodeSecp256r1PrivateKey(k *ecdsa.PrivateKey) ([]byte, error) {
	return x509.MarshalECPrivateKey(k)
}

// DecodeSecp256r1PrivateKey decodes raw ECDSA private key.
func DecodeSecp256r1PrivateKey(data []byte) (*ecdsa.PrivateKey, error) {
	return x509.ParseECPrivateKey(data)
}

// Secp256k1PrivateKeyFromBytes returns an ECDSA private key based on
// the byte slice.
func Secp256k1PrivateKeyFromBytes(data []byte) *ecdsa.PrivateKey {
	pvk, _ := btcec.PrivKeyFromBytes(data)
	return pvk.ToECDSA()
}

// NewEthereumAddress returns a binary representation of ethereum blockchain address.
// This function is based on github.com/ethereum/go-ethereum/crypto.PubkeyToAddress.
func NewEthereumAddress(p ecdsa.PublicKey) ([]byte, error) {
	//nolint:staticcheck // SA1019: ecdsa fields are deprecated, but secp256k1 is not supported by crypto/ecdh
	if p.X == nil || p.Y == nil {
		return nil, errors.New("invalid public key")
	}
	//nolint:staticcheck // SA1019: ecdsa fields are deprecated, but secp256k1 is not supported by crypto/ecdh
	pubBytes := crypto.S256().Marshal(p.X, p.Y)
	pubHash, err := LegacyKeccak256(pubBytes[1:])
	if err != nil {
		return nil, err
	}
	return pubHash[12:], nil
}

func LegacyKeccak256(data []byte) ([]byte, error) {
	var err error
	hasher := sha3.NewLegacyKeccak256()
	_, err = hasher.Write(data)
	if err != nil {
		return nil, err
	}
	return hasher.Sum(nil), nil
}
