// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd

import (
	"bytes"
	"crypto/ecdsa"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/keystore"
	filekeystore "github.com/ethersphere/bee/v2/pkg/keystore/file"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/spf13/cobra"
)

const (
	// swarmKeyName is the keystore name of the key that controls the node's
	// Ethereum account.
	swarmKeyName = "swarm"

	optionNameKeyFormat = "format"
	optionNameKeyOutput = "output"

	keyFormatKeystore = "keystore"
	keyFormatHex      = "hex"
)

// checkSwarmKeyOptions rejects setting both ways of importing the swarm key,
// and a keystore password without a keystore.
func (c *command) checkSwarmKeyOptions() error {
	if c.config.GetString(optionNameSwarmKeyFile) != "" && c.config.GetString(optionNameSwarmPrivateKeyFile) != "" {
		return fmt.Errorf("%s and %s cannot be used together", optionNameSwarmKeyFile, optionNameSwarmPrivateKeyFile)
	}
	if c.config.GetString(optionNameSwarmKeyFilePasswordFile) != "" && c.config.GetString(optionNameSwarmKeyFile) == "" {
		return fmt.Errorf("%s requires %s", optionNameSwarmKeyFilePasswordFile, optionNameSwarmKeyFile)
	}
	return nil
}

// configuredPassword returns the password set with the password or
// password-file option. ok is false when neither is set.
func (c *command) configuredPassword() (password string, ok bool, err error) {
	if p := c.config.GetString(optionNamePassword); p != "" {
		return p, true, nil
	}
	if pf := c.config.GetString(optionNamePasswordFile); pf != "" {
		p, err := readPasswordFile(pf)
		if err != nil {
			return "", false, err
		}
		return p, true, nil
	}
	return "", false, nil
}

func readPasswordFile(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return string(bytes.Trim(b, "\n")), nil
}

// swarmKeyFileUsesNodePassword reports whether a keystore is imported that is
// decrypted with the node password.
func (c *command) swarmKeyFileUsesNodePassword() bool {
	return c.config.GetString(optionNameSwarmKeyFile) != "" && c.config.GetString(optionNameSwarmKeyFilePasswordFile) == ""
}

// swarmKey returns the node's swarm key. Without an import option it is read
// from the keystore, or created there on first start. With one, the imported
// key is saved in the keystore on first start, and on later starts it must be
// the key the keystore holds, so that a node never silently changes its
// Ethereum account.
func (c *command) swarmKey(ks keystore.Service, password string, logger log.Logger) (*ecdsa.PrivateKey, error) {
	imported, source, err := c.importedSwarmKey(password)
	if err != nil {
		return nil, err
	}
	if imported == nil {
		pk, _, err := ks.Key(swarmKeyName, password, crypto.EDGSecp256_K1)
		return pk, err
	}

	exists, err := ks.Exists(swarmKeyName)
	if err != nil {
		return nil, err
	}
	if !exists {
		if err := ks.ImportKey(swarmKeyName, password, imported, crypto.EDGSecp256_K1); err != nil {
			return nil, fmt.Errorf("save imported key: %w", err)
		}
		logger.Info("imported swarm key", "option", source)
		return imported, nil
	}

	stored, _, err := ks.Key(swarmKeyName, password, crypto.EDGSecp256_K1)
	if err != nil {
		return nil, err
	}
	if !stored.Equal(imported) {
		return nil, fmt.Errorf("the data directory holds a different swarm key: stored address 0x%s, address from %s 0x%s; "+
			"if this node has never been started (package installation creates a key), move %s to a safe place and start again; "+
			"otherwise use a new data directory for the imported key",
			ethereumAddressHex(stored), source, ethereumAddressHex(imported),
			filepath.Join(c.config.GetString(optionNameDataDir), "keys", swarmKeyName+".key"))
	}
	logger.Debug("imported swarm key matches the stored one", "option", source)
	return stored, nil
}

// importedSwarmKey reads the key given with swarm-keyfile or
// swarm-private-key-file, and returns the name of the option used. It returns
// a nil key when neither option is set. A keystore is decrypted with the
// password in swarm-keyfile-password-file, or with nodePassword if that option
// is not set.
func (c *command) importedSwarmKey(nodePassword string) (pk *ecdsa.PrivateKey, source string, err error) {
	if path := c.config.GetString(optionNameSwarmKeyFile); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, "", fmt.Errorf("read %s: %w", optionNameSwarmKeyFile, err)
		}
		password := nodePassword
		if pf := c.config.GetString(optionNameSwarmKeyFilePasswordFile); pf != "" {
			password, err = readPasswordFile(pf)
			if err != nil {
				return nil, "", fmt.Errorf("read %s: %w", optionNameSwarmKeyFilePasswordFile, err)
			}
		}
		pk, err := filekeystore.DecryptKey(data, password, crypto.EDGSecp256_K1)
		if errors.Is(err, keystore.ErrInvalidPassword) && c.swarmKeyFileUsesNodePassword() {
			return nil, "", fmt.Errorf("decrypt %s with the node password, set %s if its password differs: %w", optionNameSwarmKeyFile, optionNameSwarmKeyFilePasswordFile, err)
		}
		if err != nil {
			return nil, "", fmt.Errorf("decrypt %s: %w", optionNameSwarmKeyFile, err)
		}
		if err := crypto.CheckSecp256k1PrivateKey(pk); err != nil {
			return nil, "", fmt.Errorf("%s: %w", optionNameSwarmKeyFile, err)
		}
		return pk, optionNameSwarmKeyFile, nil
	}

	if path := c.config.GetString(optionNameSwarmPrivateKeyFile); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, "", fmt.Errorf("read %s: %w", optionNameSwarmPrivateKeyFile, err)
		}
		pk, err := crypto.DecodeSecp256k1PrivateKeyHex(string(data))
		if err != nil {
			return nil, "", fmt.Errorf("%s: %w", optionNameSwarmPrivateKeyFile, err)
		}
		return pk, optionNameSwarmPrivateKeyFile, nil
	}

	return nil, "", nil
}

func ethereumAddressHex(pk *ecdsa.PrivateKey) string {
	addr, err := crypto.NewEthereumAddress(pk.PublicKey)
	if err != nil {
		return "unknown"
	}
	return hex.EncodeToString(addr)
}

func (c *command) initKeysCmd() {
	cmd := &cobra.Command{
		Use:   "keys",
		Short: "Manage the node's keys",
	}
	c.initKeysExportCmd(cmd)
	c.root.AddCommand(cmd)
}

func (c *command) initKeysExportCmd(parent *cobra.Command) {
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Export the swarm key, which controls the node's Ethereum account",
		Long: `Export the swarm key, which controls the node's Ethereum account.

The keystore format is the encrypted JSON keystore file from the data
directory. Ethereum wallets import it with the node password, and bee
imports it with the swarm-keyfile option.

The hex format is the unencrypted private key. Anyone who has it controls
the account and its funds. Bee imports it with the swarm-private-key-file
option.

The key is written to standard output, or to a new file with the output
option. The node can keep running.`,
		Args: cobra.NoArgs,
		PreRunE: func(cmd *cobra.Command, args []string) error {
			// preRun is not used: its logger writes to standard output,
			// where the key goes.
			return c.config.BindPFlags(cmd.Flags())
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			return c.exportSwarmKey(cmd)
		},
	}

	cmd.Flags().String(optionNameDataDir, filepath.Join(c.homeDir, ".bee"), "data directory")
	cmd.Flags().String(optionNamePassword, "", "password for decrypting keys, used by the hex format")
	cmd.Flags().String(optionNamePasswordFile, "", "path to a file that contains password for decrypting keys, used by the hex format")
	cmd.Flags().String(optionNameKeyFormat, keyFormatKeystore, fmt.Sprintf("export format: %s or %s", keyFormatKeystore, keyFormatHex))
	cmd.Flags().String(optionNameKeyOutput, "", "path of a new file to write the key to, readable only by its owner, instead of standard output")
	parent.AddCommand(cmd)
}

func (c *command) exportSwarmKey(cmd *cobra.Command) error {
	format := c.config.GetString(optionNameKeyFormat)
	if format != keyFormatKeystore && format != keyFormatHex {
		return fmt.Errorf("unknown format %q, want %s or %s", format, keyFormatKeystore, keyFormatHex)
	}

	dataDir := c.config.GetString(optionNameDataDir)
	if dataDir == "" {
		return errors.New("data directory not provided")
	}
	keysDir := filepath.Join(dataDir, "keys")
	data, err := filekeystore.New(keysDir).Read(swarmKeyName)
	if errors.Is(err, filekeystore.ErrKeyNotFound) {
		return fmt.Errorf("no swarm key in %s", keysDir)
	}
	if err != nil {
		return err
	}

	out := data
	if format == keyFormatHex {
		password, ok, err := c.configuredPassword()
		if err != nil {
			return err
		}
		if !ok {
			password, err = terminalPromptPassword(cmd, c.passwordReader, "Password")
			if err != nil {
				return err
			}
		}
		pk, err := filekeystore.DecryptKey(data, password, crypto.EDGSecp256_K1)
		if err != nil {
			return fmt.Errorf("decrypt swarm key: %w", err)
		}
		b, err := crypto.EncodeSecp256k1PrivateKey(pk)
		if err != nil {
			return err
		}
		out = []byte("0x" + hex.EncodeToString(b))
	}
	out = append(bytes.TrimRight(out, "\n"), '\n')

	if path := c.config.GetString(optionNameKeyOutput); path != "" {
		return writeNewFile(path, out)
	}
	_, err = cmd.OutOrStdout().Write(out)
	return err
}

// writeNewFile writes data to a file that must not exist yet, readable only by
// its owner.
func writeNewFile(path string, data []byte) (err error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}()
	_, err = f.Write(data)
	return err
}
