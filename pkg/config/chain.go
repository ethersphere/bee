// Copyright 2021 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package config

import (
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/go-storage-incentives-abi/abi"
	abimain "github.com/ethersphere/go-storage-incentives-abi/abi_main"
	abitest "github.com/ethersphere/go-storage-incentives-abi/abi_test"
)

// testnetRedistributionV095Round is the round at which testnet switches to the
// v0.9.5-rc1 redistribution contract. It starts at block 12315496, expected
// around 2026-12-11 11:50 UTC.
const testnetRedistributionV095Round = 81023

// mainnetRedistributionV095Round is the round at which mainnet switches to the
// v0.9.5 redistribution contract. Moved into the past (was 329983) so nodes
// switch as soon as they upgrade.
const mainnetRedistributionV095Round = 327969

// ContractVersion describes a contract address and ABI that become active
// at the given redistribution round.
type ContractVersion struct {
	Address   common.Address
	ABI       string
	FromRound uint64
}

// ErrInvalidContractVersions is returned when a list of contract versions is malformed.
var ErrInvalidContractVersions = errors.New("config: invalid contract versions")

// ValidateContractVersions checks that the list is non-empty, starts at round 0,
// has strictly increasing FromRound values and that every version after the
// first has a non-zero address. A zero address on the first version is allowed
// (unknown chains).
func ValidateContractVersions(vs []ContractVersion) error {
	if len(vs) == 0 {
		return fmt.Errorf("%w: empty list", ErrInvalidContractVersions)
	}
	if vs[0].FromRound != 0 {
		return fmt.Errorf("%w: first version must start at round 0", ErrInvalidContractVersions)
	}
	for i := 1; i < len(vs); i++ {
		if vs[i].FromRound <= vs[i-1].FromRound {
			return fmt.Errorf("%w: from_round must be strictly increasing at index %d", ErrInvalidContractVersions, i)
		}
		if vs[i].Address == (common.Address{}) {
			return fmt.Errorf("%w: zero address at index %d", ErrInvalidContractVersions, i)
		}
	}
	return nil
}

type ChainConfig struct {
	// General.
	ChainID                int64
	NetworkID              uint64
	PostageStampStartBlock uint64
	NativeTokenSymbol      string
	SwarmTokenSymbol       string

	// Addresses.
	PostageStampAddress    common.Address
	SwapPriceOracleAddress common.Address // Swap swear and swindle (S3) Contracts
	CurrentFactoryAddress  common.Address
	TokenContractAddress   common.Address

	// ABIs.
	PostageStampABI string

	// Versioned contracts. Each list is ordered by FromRound, starts at
	// round 0 and holds at least one entry.
	StakingVersions        []ContractVersion
	RedistributionVersions []ContractVersion

	// AcceptedChequebookBytecodeHashes is the set of Keccak256(eth_getCode)
	// hashes that the chequebook verifier accepts. One entry per factory
	// generation. Append-never-remove: removing a hash would reject
	// chequebooks deployed by that factory generation.
	// Derive: cast keccak $(cast code <any chequebook addr> --rpc-url <rpc>)
	AcceptedChequebookBytecodeHashes [][32]byte
}

// mustHash decodes a 64-character hex string (no 0x prefix) into a [32]byte.
// Panics on malformed input so misconfigured hashes are caught at startup.
func mustHash(hexStr string) [32]byte {
	b, err := hex.DecodeString(hexStr)
	if err != nil || len(b) != 32 {
		panic("config: invalid 32-byte hex hash: " + hexStr)
	}
	return [32]byte(b)
}

var (
	Testnet = ChainConfig{
		ChainID:                abi.TestnetChainID,
		NetworkID:              abi.TestnetNetworkID,
		PostageStampStartBlock: abi.TestnetPostageStampBlockNumber,
		NativeTokenSymbol:      "ETH",
		SwarmTokenSymbol:       "sBZZ",

		PostageStampAddress:    common.HexToAddress(abi.TestnetPostageStampAddress),
		SwapPriceOracleAddress: common.HexToAddress("0x1814e9b3951Df0CB8e12b2bB99c5594514588936"),
		CurrentFactoryAddress:  common.HexToAddress("0x0fF044F6bB4F684a5A149B46D7eC03ea659F98A1"),
		TokenContractAddress:   common.HexToAddress(abi.TestnetBzzTokenAddress),

		PostageStampABI: abi.TestnetPostageStampABI,

		StakingVersions: []ContractVersion{{Address: common.HexToAddress(abi.TestnetStakingAddress), ABI: abi.TestnetStakingABI}},
		RedistributionVersions: []ContractVersion{
			{Address: common.HexToAddress(abitest.RedistributionAddressv0_9_3_rc5), ABI: abitest.RedistributionABIv0_9_3_rc5},
			{Address: common.HexToAddress(abitest.RedistributionAddressv0_9_5_rc1), ABI: abitest.RedistributionABIv0_9_5_rc1, FromRound: testnetRedistributionV095Round},
		},

		AcceptedChequebookBytecodeHashes: [][32]byte{
			mustHash("ba50aa67c6e6f135a8ca57947c015c24192531d47e47a9ec212c0090e0486d46"),
		},
	}

	// LightTestnet runs on the Testnet chain with its own contracts.
	LightTestnet = ChainConfig{
		ChainID:                abitest.ChainIDv0_9_3_rc4,
		NetworkID:              abitest.NetworkIDv0_9_3_rc4,
		PostageStampStartBlock: abitest.PostageStampBlockNumberv0_9_3_rc4,
		NativeTokenSymbol:      Testnet.NativeTokenSymbol,
		SwarmTokenSymbol:       Testnet.SwarmTokenSymbol,

		PostageStampAddress:    common.HexToAddress(abitest.PostageStampAddressv0_9_3_rc4),
		SwapPriceOracleAddress: Testnet.SwapPriceOracleAddress,
		CurrentFactoryAddress:  Testnet.CurrentFactoryAddress,
		TokenContractAddress:   common.HexToAddress(abitest.BzzTokenAddressv0_9_3_rc4),

		PostageStampABI: abitest.PostageStampABIv0_9_3_rc4,

		StakingVersions:        []ContractVersion{{Address: common.HexToAddress(abitest.StakingAddressv0_9_3_rc4), ABI: abitest.StakingABIv0_9_3_rc4}},
		RedistributionVersions: []ContractVersion{{Address: common.HexToAddress(abitest.RedistributionAddressv0_9_3_rc4), ABI: abitest.RedistributionABIv0_9_3_rc4}},

		AcceptedChequebookBytecodeHashes: Testnet.AcceptedChequebookBytecodeHashes,
	}

	Mainnet = ChainConfig{
		ChainID:                abi.MainnetChainID,
		NetworkID:              abi.MainnetNetworkID,
		PostageStampStartBlock: abi.MainnetPostageStampBlockNumber,
		NativeTokenSymbol:      "xDAI",
		SwarmTokenSymbol:       "xBZZ",

		PostageStampAddress:    common.HexToAddress(abi.MainnetPostageStampAddress),
		SwapPriceOracleAddress: common.HexToAddress("0xA57A50a831B31c904A770edBCb706E03afCdbd94"),
		CurrentFactoryAddress:  common.HexToAddress("0xc2d5a532cf69aa9a1378737d8ccdef884b6e7420"),
		TokenContractAddress:   common.HexToAddress(abi.MainnetBzzTokenAddress),

		PostageStampABI: abi.MainnetPostageStampABI,

		StakingVersions: []ContractVersion{{Address: common.HexToAddress(abi.MainnetStakingAddress), ABI: abi.MainnetStakingABI}},
		RedistributionVersions: []ContractVersion{
			{Address: common.HexToAddress(abimain.RedistributionAddressv0_9_4), ABI: abimain.RedistributionABIv0_9_4},
			{Address: common.HexToAddress(abimain.RedistributionAddressv0_9_5), ABI: abimain.RedistributionABIv0_9_5, FromRound: mainnetRedistributionV095Round},
		},

		AcceptedChequebookBytecodeHashes: [][32]byte{
			mustHash("81d3de06cadb0970fc653f24cef4689243f9a3d702236370ecf4613673048145"),
		},
	}
)

// GetByNetwork is GetByChainID that also tells LightTestnet from Testnet.
func GetByNetwork(chainID int64, networkID uint64) (ChainConfig, bool) {
	if chainID == LightTestnet.ChainID && networkID == LightTestnet.NetworkID {
		return LightTestnet, true
	}
	return GetByChainID(chainID)
}

func GetByChainID(chainID int64) (ChainConfig, bool) {
	switch chainID {
	case Testnet.ChainID:
		return Testnet, true
	case Mainnet.ChainID:
		return Mainnet, true
	default:
		return ChainConfig{
			NativeTokenSymbol:      Testnet.NativeTokenSymbol,
			SwarmTokenSymbol:       Testnet.SwarmTokenSymbol,
			StakingVersions:        []ContractVersion{{ABI: abi.TestnetStakingABI}},
			PostageStampABI:        abi.TestnetPostageStampABI,
			RedistributionVersions: []ContractVersion{{ABI: abitest.RedistributionABIv0_9_3_rc5}},
		}, false
	}
}
