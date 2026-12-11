// Copyright 2020 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd

import (
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/node"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

// SubCommandForTest returns the registered subcommand with the given name.
func (c *Command) SubCommandForTest(name string) *cobra.Command {
	for _, sc := range c.root.Commands() {
		if sc.Name() == name {
			return sc
		}
	}
	return nil
}

// CheckUnknownParamsForTest exposes the unknown-parameter validation.
func (c *Command) CheckUnknownParamsForTest(cmd *cobra.Command) error {
	return c.CheckUnknownParams(cmd, nil)
}

var CheckPostageSnapshotOptions = checkPostageSnapshotOptions

// SetCfgFileForTest sets the config file path after command construction. It
// must be used instead of WithCfgFile because the global "config" flag's
// StringVar default resets c.cfgFile during flag registration.
func (c *Command) SetCfgFileForTest(f string) {
	c.cfgFile = f
}

// Config keys read by node-mode resolution.
const (
	OptionNameNodeMode                = optionNameNodeMode
	OptionNameFullNode                = optionNameFullNode
	OptionNameBootnodeMode            = optionNameBootnodeMode
	OptionNameSwapEnable              = optionNameSwapEnable
	OptionNameChequebookEnable        = optionNameChequebookEnable
	OptionNameStorageIncentivesEnable = optionNameStorageIncentivesEnable
	OptionNameChequebookVerification  = optionNameChequebookVerification
	OptionNameReserveCapacityDoubling = optionReserveCapacityDoubling
	ConfigKeyBlockchainRpcEndpoint    = configKeyBlockchainRpcEndpoint
)

// ResolveNodeModeForTest runs node-mode resolution against cfg, leaving the
// resolved option values in cfg.
func ResolveNodeModeForTest(cfg *viper.Viper) (node.NodeMode, error) {
	return ResolveNodeModeWithLoggerForTest(cfg, log.Noop)
}

// ResolveNodeModeWithLoggerForTest is ResolveNodeModeForTest with a logger, for
// tests that assert on the warnings resolution emits.
func ResolveNodeModeWithLoggerForTest(cfg *viper.Viper, logger log.Logger) (node.NodeMode, error) {
	c := &command{config: cfg, logger: logger}
	return c.resolveNodeMode(c.logger)
}

// BindStartFlagsForTest mirrors the start command's PreRunE: it binds cfg to
// the command flags, then maps the flat blockchain-rpc-* flags onto their
// nested config keys.
func BindStartFlagsForTest(cfg *viper.Viper, startCmd *cobra.Command) error {
	if err := cfg.BindPFlags(startCmd.Flags()); err != nil {
		return err
	}
	c := &command{config: cfg}
	c.bindBlockchainRpcConfig(startCmd)
	return nil
}

// LegacyMigrationForTest resolves a config without node-mode through the
// production path and returns the inferred mode with the migration the
// deprecation warning lists.
func LegacyMigrationForTest(cfg *viper.Viper) (mode node.NodeMode, set, remove, notes []string, err error) {
	c := &command{config: cfg, logger: log.Noop}
	mode, err = c.resolveNodeMode(c.logger)
	if err != nil {
		return "", nil, nil, nil, err
	}
	m := c.legacyMigration(mode)
	return mode, m.set, m.remove, m.notes, nil
}
