// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math/big"
	"path/filepath"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	chaincfg "github.com/ethersphere/bee/v2/pkg/config"
	filekeystore "github.com/ethersphere/bee/v2/pkg/keystore/file"
	"github.com/ethersphere/bee/v2/pkg/node"
	"github.com/ethersphere/bee/v2/pkg/settlement/swap/chequebook"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	"github.com/spf13/cobra"
)

const (
	optionNameChequebookAddress = "address"
	optionNameChequebookYes     = "yes"

	// tokenDecimals is the number of decimals of the BZZ token.
	tokenDecimals = 16
)

func (c *command) initChequebookCmd() {
	cmd := &cobra.Command{
		Use:   "chequebook",
		Short: "Manage chequebooks owned by the node's Ethereum account",
	}
	c.initChequebookRecoverCmd(cmd)
	c.root.AddCommand(cmd)
}

func (c *command) initChequebookRecoverCmd(parent *cobra.Command) {
	cmd := &cobra.Command{
		Use:   "recover",
		Short: "Withdraw funds from previous chequebooks to the node's wallet",
		Long: `Withdraw funds from previous chequebooks to the node's wallet.

Finds the chequebooks that were deployed by the current factory, are owned by
the node's Ethereum account and received a deposit from it. Shows how much can
be withdrawn from each and asks before sending any transaction.

Only the swarm key and a blockchain RPC endpoint are needed. The chequebook used
by the node in the data directory is left alone. Stop the node before running
this command.`,
		Args:              cobra.NoArgs,
		PersistentPreRunE: c.CheckUnknownParams,
		PreRunE: func(cmd *cobra.Command, args []string) error {
			if err := c.preRun(cmd); err != nil {
				return err
			}
			c.bindBlockchainRpcConfig(cmd)
			return nil
		},
		RunE: c.runChequebookRecover,
	}

	c.setAllFlags(cmd)
	cmd.Flags().StringSlice(optionNameChequebookAddress, nil, "chequebook to recover, instead of searching for them; can be repeated")
	cmd.Flags().Bool(optionNameChequebookYes, false, "withdraw without asking for confirmation")
	parent.AddCommand(cmd)
}

func (c *command) runChequebookRecover(cmd *cobra.Command, _ []string) (err error) {
	ctx := cmd.Context()

	flagValues, err := cmd.Flags().GetStringSlice(optionNameChequebookAddress)
	if err != nil {
		return fmt.Errorf("get address: %w", err)
	}
	addresses, err := parseChequebookAddresses(flagValues)
	if err != nil {
		return err
	}
	yes, err := cmd.Flags().GetBool(optionNameChequebookYes)
	if err != nil {
		return fmt.Errorf("get yes: %w", err)
	}

	endpoint := c.config.GetString(configKeyBlockchainRpcEndpoint)
	if endpoint == "" {
		return fmt.Errorf("no blockchain RPC endpoint; provide --%s", optionNameBlockchainRpcEndpoint)
	}

	// configureSigner creates a missing key, which would search the
	// chequebooks of a new and empty account
	dataDir := c.config.GetString(optionNameDataDir)
	keysDir := filepath.Join(dataDir, "keys")
	exists, err := filekeystore.New(keysDir).Exists("swarm")
	if err != nil {
		return fmt.Errorf("check swarm key: %w", err)
	}
	if dataDir == "" || !exists {
		return fmt.Errorf("no swarm key in %q; provide --%s", keysDir, optionNameDataDir)
	}

	signerConfig, err := c.configureSigner(cmd, c.logger)
	if err != nil {
		return err
	}

	stateStore, _, err := node.InitStateStore(c.logger, dataDir, 1000)
	if err != nil {
		return fmt.Errorf("open statestore, make sure that the node is stopped: %w", err)
	}
	defer func() { err = errors.Join(err, stateStore.Close()) }()

	backend, owner, chainID, monitor, transactionService, err := node.InitChain(
		ctx,
		c.logger,
		stateStore,
		-1, // any chain, the factory has to be known
		signerConfig.signer,
		blocktime*time.Second,
		true,
		c.config.GetUint64(optionNameMinimumGasTipCap),
		c.config.GetUint64(optionNameGasLimitFallback),
		node.BlockchainRPCConfig{
			Endpoint:    endpoint,
			DialTimeout: c.config.GetDuration(configKeyBlockchainRpcDialTimeout),
			TLSTimeout:  c.config.GetDuration(configKeyBlockchainRpcTLSTimeout),
			IdleTimeout: c.config.GetDuration(configKeyBlockchainRpcIdleTimeout),
			Keepalive:   c.config.GetDuration(configKeyBlockchainRpcKeepalive),
		},
		c.config.GetUint64(optionNameBlockSyncInterval),
		c.config.GetUint64(optionNameFeeHistoryBlockCount),
	)
	if err != nil {
		return fmt.Errorf("init chain: %w", err)
	}
	defer backend.Close()
	defer func() { err = errors.Join(err, transactionService.Close(), monitor.Close()) }()

	factory, err := node.InitChequebookFactory(c.logger, backend, chainID, transactionService, c.config.GetString(optionNameSwapFactoryAddress))
	if err != nil {
		return fmt.Errorf("init chequebook factory: %w", err)
	}

	current, hasCurrent, err := chequebook.StoredAddress(stateStore)
	if err != nil {
		return fmt.Errorf("read current chequebook: %w", err)
	}

	symbol := "BZZ"
	if cfg, ok := chaincfg.GetByChainID(chainID); ok {
		symbol = cfg.SwarmTokenSymbol
	}

	r := &chequebookRecovery{
		out:                cmd.OutOrStdout(),
		in:                 cmd.InOrStdin(),
		symbol:             symbol,
		owner:              owner,
		transactionService: transactionService,
	}

	var found []*chequebook.Owned
	if len(addresses) > 0 {
		for _, address := range addresses {
			if hasCurrent && address == current {
				return fmt.Errorf("chequebook %s is used by the node in this data directory; withdraw from it with POST /chequebook/withdraw", address)
			}
			owned, err := chequebook.LookupOwned(ctx, factory, transactionService, address, owner)
			if err != nil {
				return err
			}
			found = append(found, owned)
		}
	} else {
		r.printf("Searching for chequebooks owned by %s\n", owner)
		found, err = chequebook.FindOwned(ctx, backend, factory, transactionService, owner)
		if err != nil {
			return fmt.Errorf("find chequebooks, try another RPC endpoint or provide --%s: %w", optionNameChequebookAddress, err)
		}
	}

	return r.run(ctx, found, current, yes)
}

// chequebookRecovery withdraws funds from chequebooks to their owner.
type chequebookRecovery struct {
	out                io.Writer
	in                 io.Reader
	symbol             string
	owner              common.Address
	transactionService transaction.Service
}

func (r *chequebookRecovery) printf(format string, args ...any) {
	_, _ = fmt.Fprintf(r.out, format, args...)
}

// run shows the chequebooks and withdraws from those that hold funds, except
// from the current one.
func (r *chequebookRecovery) run(ctx context.Context, found []*chequebook.Owned, current common.Address, yes bool) error {
	var (
		funded []*chequebook.Owned
		total  = new(big.Int)
	)
	for _, cb := range found {
		if cb.Address == current {
			r.printf("  %s  %s  used by this node, skipped\n", cb.Address, r.amount(cb.Balance))
			continue
		}
		r.printf("  %s  %s\n", cb.Address, r.amount(cb.Balance))
		if cb.Balance.Sign() > 0 {
			funded = append(funded, cb)
			total.Add(total, cb.Balance)
		}
	}
	if len(funded) == 0 {
		r.printf("No previous chequebook with funds was found.\nIf you expected one, try another --%s, as some do not serve the full history, or provide --%s, which is needed when it was funded only from another account.\n", optionNameBlockchainRpcEndpoint, optionNameChequebookAddress)
		return nil
	}

	r.printf("\nThis withdraws %s to %s.\n", r.amount(total), r.owner)
	r.printf("Cheques that peers have not cashed yet will bounce. Do not continue if another node uses one of these chequebooks.\n")

	if !yes {
		r.printf("Continue? [y/N] ")
		answer, err := bufio.NewReader(r.in).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return fmt.Errorf("read confirmation: %w", err)
		}
		if a := strings.ToLower(strings.TrimSpace(answer)); a != "y" && a != "yes" {
			r.printf("\nNothing was withdrawn.\n")
			return nil
		}
	}

	for _, cb := range funded {
		txHash, amount, err := chequebook.WithdrawOwned(ctx, r.transactionService, cb.Address, cb.Balance)
		if err != nil {
			return fmt.Errorf("withdraw from chequebook %s: %w", cb.Address, err)
		}
		if amount.Sign() == 0 {
			r.printf("Skipped %s, its balance is now 0\n", cb.Address)
			continue
		}
		r.printf("Withdrawing from %s, transaction %s\n", cb.Address, txHash)

		receipt, err := r.transactionService.WaitForReceipt(ctx, txHash)
		if err != nil {
			return fmt.Errorf("wait for transaction %s: %w", txHash, err)
		}
		if receipt.Status != types.ReceiptStatusSuccessful {
			return fmt.Errorf("withdraw from chequebook %s, transaction %s: %w", cb.Address, txHash, transaction.ErrTransactionReverted)
		}
		r.printf("Withdrew %s from %s\n", r.amount(amount), cb.Address)
	}
	return nil
}

func (r *chequebookRecovery) amount(plur *big.Int) string {
	return formatTokenAmount(plur) + " " + r.symbol
}

// formatTokenAmount converts a non-negative amount in PLUR to BZZ without
// losing precision.
func formatTokenAmount(plur *big.Int) string {
	digits := fmt.Sprintf("%0*s", tokenDecimals+1, plur.String())
	i := len(digits) - tokenDecimals
	fraction := strings.TrimRight(digits[i:], "0")
	if fraction == "" {
		return digits[:i]
	}
	return digits[:i] + "." + fraction
}

// parseChequebookAddresses validates the addresses and drops duplicates.
func parseChequebookAddresses(values []string) ([]common.Address, error) {
	var addresses []common.Address
	seen := make(map[common.Address]struct{})
	for _, v := range values {
		if !common.IsHexAddress(v) {
			return nil, fmt.Errorf("invalid chequebook address %q", v)
		}
		address := common.HexToAddress(v)
		if _, ok := seen[address]; ok {
			continue
		}
		seen[address] = struct{}{}
		addresses = append(addresses, address)
	}
	return addresses, nil
}
