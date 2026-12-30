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
	"github.com/spf13/cobra"
)

const (
	// swarmKeyName is the keystore name of the key that controls the node's
	// Ethereum account.
	swarmKeyName = "swarm"

	optionNameKeyFormat            = "format"
	optionNameKeyInput             = "input"
	optionNameKeyInputPasswordFile = "input-password-file"
	optionNameKeyOutput            = "output"

	keyFormatKeystore = "keystore"
	keyFormatHex      = "hex"
)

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

// anyKeyExists reports whether at least one of the keys is stored.
func anyKeyExists(ks keystore.Service, names ...string) (bool, error) {
	for _, name := range names {
		exists, err := ks.Exists(name)
		if err != nil || exists {
			return exists, err
		}
	}
	return false, nil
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
	c.initKeysImportCmd(cmd)
	c.root.AddCommand(cmd)
}

func (c *command) initKeysExportCmd(parent *cobra.Command) {
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Export the swarm key, which controls the node's Ethereum account",
		Long: `Export the swarm key, which controls the node's Ethereum account.

The keystore format is the encrypted JSON keystore file from the data
directory. Ethereum wallets import it with the node password, and bee
imports it with the keys import command.

The hex format is the unencrypted private key. Anyone who has it controls
the account and its funds.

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

func (c *command) initKeysImportCmd(parent *cobra.Command) {
	cmd := &cobra.Command{
		Use:   "import",
		Short: "Import an Ethereum key as the swarm key, before the first start of the node",
		Long: `Import an Ethereum key as the swarm key, before the first start of the node.

The keystore format is an encrypted JSON keystore file, as written by the keys
export command and by Ethereum wallets. It is decrypted with the node password,
unless the input-password-file option is set.

The hex format is a file with the unencrypted private key.

The key is saved in the data directory, encrypted with the node password. A
different swarm key that is already there is never replaced. Run the command as
the user that runs the node, which must be able to read the saved key.`,
		Args: cobra.NoArgs,
		PreRunE: func(cmd *cobra.Command, args []string) error {
			return c.config.BindPFlags(cmd.Flags())
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			return c.importSwarmKey(cmd)
		},
	}

	cmd.Flags().String(optionNameDataDir, filepath.Join(c.homeDir, ".bee"), "data directory")
	cmd.Flags().String(optionNamePassword, "", "password for encrypting keys")
	cmd.Flags().String(optionNamePasswordFile, "", "path to a file that contains password for encrypting keys")
	cmd.Flags().String(optionNameKeyFormat, keyFormatKeystore, fmt.Sprintf("format of the input file: %s or %s", keyFormatKeystore, keyFormatHex))
	cmd.Flags().String(optionNameKeyInput, "", "path of the file with the key to import")
	cmd.Flags().String(optionNameKeyInputPasswordFile, "", "path to a file that contains password for decrypting the input keystore, if it differs from the node password")
	parent.AddCommand(cmd)
}

func (c *command) importSwarmKey(cmd *cobra.Command) error {
	format := c.config.GetString(optionNameKeyFormat)
	if format != keyFormatKeystore && format != keyFormatHex {
		return fmt.Errorf("unknown format %q, want %s or %s", format, keyFormatKeystore, keyFormatHex)
	}
	inputPasswordFile := c.config.GetString(optionNameKeyInputPasswordFile)
	if format == keyFormatHex && inputPasswordFile != "" {
		return fmt.Errorf("%s cannot be used with the %s format", optionNameKeyInputPasswordFile, keyFormatHex)
	}
	input := c.config.GetString(optionNameKeyInput)
	if input == "" {
		return fmt.Errorf("no key to import; provide --%s", optionNameKeyInput)
	}
	dataDir := c.config.GetString(optionNameDataDir)
	if dataDir == "" {
		return errors.New("data directory not provided")
	}

	data, err := os.ReadFile(input)
	if err != nil {
		return fmt.Errorf("read %s: %w", optionNameKeyInput, err)
	}

	ks := filekeystore.New(filepath.Join(dataDir, "keys"))
	password, ok, err := c.configuredPassword()
	if err != nil {
		return err
	}
	if !ok {
		exists, err := anyKeyExists(ks, libp2pPKFilename, swarmKeyName)
		if err != nil {
			return err
		}
		// a keystore without its own password is decrypted with the node
		// password, so it is an existing password, not a new one
		if exists || (format == keyFormatKeystore && inputPasswordFile == "") {
			password, err = terminalPromptPassword(cmd, c.passwordReader, "Password")
		} else {
			password, err = terminalPromptCreatePassword(cmd, c.passwordReader)
		}
		if err != nil {
			return err
		}
	}

	var pk *ecdsa.PrivateKey
	if format == keyFormatHex {
		pk, err = crypto.DecodeSecp256k1PrivateKeyHex(string(data))
	} else {
		pk, err = decryptInputKeystore(data, password, inputPasswordFile)
	}
	if err != nil {
		return err
	}

	return saveSwarmKey(cmd, ks, password, pk, filepath.Join(dataDir, "keys", swarmKeyName+".key"))
}

// decryptInputKeystore decrypts a keystore with the password in passwordFile,
// or with nodePassword if passwordFile is empty.
func decryptInputKeystore(data []byte, nodePassword, passwordFile string) (*ecdsa.PrivateKey, error) {
	password := nodePassword
	if passwordFile != "" {
		var err error
		password, err = readPasswordFile(passwordFile)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", optionNameKeyInputPasswordFile, err)
		}
	}
	pk, err := filekeystore.DecryptKey(data, password, crypto.EDGSecp256_K1)
	if errors.Is(err, keystore.ErrInvalidPassword) && passwordFile == "" {
		return nil, fmt.Errorf("decrypt input keystore with the node password, set --%s if its password differs: %w", optionNameKeyInputPasswordFile, err)
	}
	if err != nil {
		return nil, fmt.Errorf("decrypt input keystore: %w", err)
	}
	if err := crypto.CheckSecp256k1PrivateKey(pk); err != nil {
		return nil, fmt.Errorf("input keystore: %w", err)
	}
	return pk, nil
}

// saveSwarmKey stores pk as the swarm key. A different stored key is an error,
// so that a node never silently changes its Ethereum account.
func saveSwarmKey(cmd *cobra.Command, ks *filekeystore.Service, password string, pk *ecdsa.PrivateKey, path string) error {
	// a node unlocks all its keys with one password
	exists, err := ks.Exists(libp2pPKFilename)
	if err != nil {
		return err
	}
	if exists {
		if _, _, err := ks.Key(libp2pPKFilename, password, crypto.EDGSecp256_R1); err != nil {
			return fmt.Errorf("unlock the keys in the data directory with the node password: %w", err)
		}
	}

	err = ks.ImportKey(swarmKeyName, password, pk, crypto.EDGSecp256_K1)
	if err == nil {
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "imported swarm key, address 0x%s\n", ethereumAddressHex(pk))
		return err
	}
	if !errors.Is(err, filekeystore.ErrKeyExists) {
		return fmt.Errorf("save swarm key: %w", err)
	}

	stored, _, err := ks.Key(swarmKeyName, password, crypto.EDGSecp256_K1)
	if err != nil {
		return fmt.Errorf("stored swarm key: %w", err)
	}
	if !stored.Equal(pk) {
		return fmt.Errorf("the data directory holds a different swarm key: stored address 0x%s, imported address 0x%s; "+
			"if this node has never been started (package installation creates a key), move %s to a safe place and import again; "+
			"otherwise use a new data directory for the imported key",
			ethereumAddressHex(stored), ethereumAddressHex(pk), path)
	}
	_, err = fmt.Fprintf(cmd.OutOrStdout(), "swarm key is already imported, address 0x%s\n", ethereumAddressHex(pk))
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
