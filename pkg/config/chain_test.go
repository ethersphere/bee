// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package config_test

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"testing"

	gethabi "github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethersphere/go-storage-incentives-abi/abi"

	"github.com/ethersphere/bee/v2/pkg/config"
)

func TestChainConfigTokenContractAddress(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		cfg  config.ChainConfig
		want common.Address
	}{
		{
			name: "mainnet",
			cfg:  config.Mainnet,
			want: common.HexToAddress(abi.MainnetBzzTokenAddress),
		},
		{
			name: "testnet",
			cfg:  config.Testnet,
			want: common.HexToAddress(abi.TestnetBzzTokenAddress),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if (tc.want == common.Address{}) {
				t.Fatal("expected a non-zero bzz token address")
			}
			if tc.cfg.TokenContractAddress != tc.want {
				t.Fatalf("got token contract address %s, want %s", tc.cfg.TokenContractAddress, tc.want)
			}
		})
	}
}

func TestGetByChainIDTokenContractAddress(t *testing.T) {
	t.Parallel()

	t.Run("known chain", func(t *testing.T) {
		t.Parallel()

		cfg, found := config.GetByChainID(config.Mainnet.ChainID)
		if !found {
			t.Fatal("expected mainnet to be a known chain")
		}
		if cfg.TokenContractAddress != common.HexToAddress(abi.MainnetBzzTokenAddress) {
			t.Fatalf("got token contract address %s, want %s", cfg.TokenContractAddress, abi.MainnetBzzTokenAddress)
		}
	})

	t.Run("unknown chain", func(t *testing.T) {
		t.Parallel()

		cfg, found := config.GetByChainID(-1)
		if found {
			t.Fatal("expected unknown chain to be reported as not found")
		}
		if (cfg.TokenContractAddress != common.Address{}) {
			t.Fatalf("expected zero token contract address for unknown chain, got %s", cfg.TokenContractAddress)
		}
	})
}

func TestGetByNetwork(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		chainID     int64
		networkID   uint64
		wantPostage common.Address
		wantStaking common.Address
		wantStart   uint64
		wantFound   bool
	}{
		{
			name:        "light testnet",
			chainID:     11155111,
			networkID:   5,
			wantPostage: common.HexToAddress("0x44598B43216eCe3C0eB0dd8e3006d23B40E0554c"),
			wantStaking: common.HexToAddress("0xf07F80335f7D2401E8535204CcEF0De9e9e17040"),
			wantStart:   6852192,
			wantFound:   true,
		},
		{
			name:        "testnet",
			chainID:     11155111,
			networkID:   10,
			wantPostage: config.Testnet.PostageStampAddress,
			wantStaking: config.Testnet.StakingVersions[0].Address,
			wantStart:   config.Testnet.PostageStampStartBlock,
			wantFound:   true,
		},
		{
			name:        "other network on testnet chain",
			chainID:     11155111,
			networkID:   333,
			wantPostage: config.Testnet.PostageStampAddress,
			wantStaking: config.Testnet.StakingVersions[0].Address,
			wantStart:   config.Testnet.PostageStampStartBlock,
			wantFound:   true,
		},
		{
			name:        "mainnet",
			chainID:     100,
			networkID:   1,
			wantPostage: config.Mainnet.PostageStampAddress,
			wantStaking: config.Mainnet.StakingVersions[0].Address,
			wantStart:   config.Mainnet.PostageStampStartBlock,
			wantFound:   true,
		},
		{
			name:      "light testnet network id on unknown chain",
			chainID:   -1,
			networkID: 5,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg, found := config.GetByNetwork(tc.chainID, tc.networkID)
			if found != tc.wantFound {
				t.Fatalf("got found %t, want %t", found, tc.wantFound)
			}
			if cfg.PostageStampAddress != tc.wantPostage {
				t.Fatalf("got postage address %s, want %s", cfg.PostageStampAddress, tc.wantPostage)
			}
			if got := cfg.StakingVersions[0].Address; got != tc.wantStaking {
				t.Fatalf("got staking address %s, want %s", got, tc.wantStaking)
			}
			if cfg.PostageStampStartBlock != tc.wantStart {
				t.Fatalf("got postage start block %d, want %d", cfg.PostageStampStartBlock, tc.wantStart)
			}
		})
	}
}

// TestDeriveChequebookBytecodeHash derives the keccak256(eth_getCode) hash for
// a known-good chequebook deployed by a factory. Run this manually after a
// factory upgrade to get the new hash for AcceptedChequebookBytecodeHashes.
//
// Usage:
//
//	RPC_URL=https://... CHEQUEBOOK_ADDR=0x... go test ./pkg/config/... -run TestDeriveChequebookBytecodeHash -v
func TestDeriveChequebookBytecodeHash(t *testing.T) {
	rpcURL := os.Getenv("RPC_URL")
	addrStr := os.Getenv("CHEQUEBOOK_ADDR")
	if rpcURL == "" || addrStr == "" {
		t.Skip("set RPC_URL and CHEQUEBOOK_ADDR to run")
	}

	client, err := ethclient.Dial(rpcURL)
	if err != nil {
		t.Fatalf("dial %s: %v", rpcURL, err)
	}
	defer client.Close()

	addr := common.HexToAddress(addrStr)
	code, err := client.CodeAt(context.Background(), addr, nil)
	if err != nil {
		t.Fatalf("CodeAt %s: %v", addr, err)
	}
	if len(code) == 0 {
		t.Fatalf("no deployed code at %s", addr)
	}

	hash := crypto.Keccak256Hash(code)
	t.Logf("add to AcceptedChequebookBytecodeHashes in pkg/config/chain.go:")
	t.Logf("\tmustHash(%q)", hex.EncodeToString(hash[:]))
}

func TestValidateContractVersions(t *testing.T) {
	t.Parallel()

	a1 := common.HexToAddress("0x01")
	a2 := common.HexToAddress("0x02")

	tests := []struct {
		name    string
		vs      []config.ContractVersion
		wantErr bool
	}{
		{name: "nil", vs: nil, wantErr: true},
		{name: "first not at round zero", vs: []config.ContractVersion{{FromRound: 1}}, wantErr: true},
		{name: "duplicate rounds", vs: []config.ContractVersion{{}, {FromRound: 5, Address: a1}, {FromRound: 5, Address: a2}}, wantErr: true},
		{name: "non-first zero address", vs: []config.ContractVersion{{}, {FromRound: 5}}, wantErr: true},
		{name: "valid two versions", vs: []config.ContractVersion{{Address: a1}, {FromRound: 5, Address: a2}}},
		{name: "first zero address allowed", vs: []config.ContractVersion{{}}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := config.ValidateContractVersions(tc.vs)
			if tc.wantErr {
				if !errors.Is(err, config.ErrInvalidContractVersions) {
					t.Fatalf("got error %v, want ErrInvalidContractVersions", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestKnownChainContractVersionsValid(t *testing.T) {
	t.Parallel()

	for name, cfg := range map[string]config.ChainConfig{"mainnet": config.Mainnet, "testnet": config.Testnet, "light testnet": config.LightTestnet} {
		for list, vs := range map[string][]config.ContractVersion{
			"staking":        cfg.StakingVersions,
			"redistribution": cfg.RedistributionVersions,
		} {
			if err := config.ValidateContractVersions(vs); err != nil {
				t.Fatalf("%s %s: %v", name, list, err)
			}
			if vs[0].Address == (common.Address{}) {
				t.Fatalf("%s %s: zero first address", name, list)
			}
		}
	}
}

// TestRedistributionVersionSchedule pins the redistribution contracts and their
// switchover rounds, so that bumping the ABI dependency cannot change them.
func TestRedistributionVersionSchedule(t *testing.T) {
	t.Parallel()

	type version struct {
		address   common.Address
		fromRound uint64
	}

	for _, tc := range []struct {
		name string
		vs   []config.ContractVersion
		want []version
	}{
		{
			name: "mainnet",
			vs:   config.Mainnet.RedistributionVersions,
			want: []version{
				{address: common.HexToAddress("0x5069cdfB3D9E56d23B1cAeE83CE6109A7E4fd62d")},
				{address: common.HexToAddress("0xf33A7b949C077b5c88534180B84876E07F8A4d06"), fromRound: 327969},
			},
		},
		{
			name: "testnet",
			vs:   config.Testnet.RedistributionVersions,
			want: []version{
				{address: common.HexToAddress("0x5b718E36F5Ce2F2F7e25A397040436Ce6af3e89e")},
				{address: common.HexToAddress("0x2a6A4940ceAc3c3ebeae13a819AAcE7EBEC256Ea"), fromRound: 81023},
			},
		},
		{
			name: "light testnet",
			vs:   config.LightTestnet.RedistributionVersions,
			want: []version{
				{address: common.HexToAddress("0x0c6f0cecbdb46281281cbdd1cf1e886b89d73334")},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if len(tc.vs) != len(tc.want) {
				t.Fatalf("got %d versions, want %d", len(tc.vs), len(tc.want))
			}
			for i, want := range tc.want {
				if got := tc.vs[i]; got.Address != want.address || got.FromRound != want.fromRound {
					t.Fatalf("version %d: got address %s from round %d, want address %s from round %d", i, got.Address, got.FromRound, want.address, want.fromRound)
				}
				if _, err := gethabi.JSON(strings.NewReader(tc.vs[i].ABI)); err != nil {
					t.Fatalf("version %d: parse abi: %v", i, err)
				}
			}
		})
	}
}
