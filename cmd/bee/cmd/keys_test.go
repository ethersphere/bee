// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd_test

import (
	"bytes"
	"crypto/ecdsa"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ethersphere/bee/v2/cmd/bee/cmd"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/keystore"
	filekeystore "github.com/ethersphere/bee/v2/pkg/keystore/file"
)

const testPassword = "node-password"

// run executes the bee command with args and returns what it wrote to
// standard output.
func run(t *testing.T, args []string, opts ...cmd.Option) (string, error) {
	t.Helper()

	var out bytes.Buffer
	opts = append([]cmd.Option{cmd.WithArgs(args...), cmd.WithOutput(&out), cmd.WithErrorOutput(io.Discard)}, opts...)
	err := newCommand(t, opts...).Execute()
	return out.String(), err
}

// initNode runs bee init on dataDir with the node password.
func initNode(t *testing.T, dataDir string) error {
	t.Helper()

	_, err := run(t, []string{"init", "--data-dir", dataDir, "--password", testPassword})
	return err
}

// storedSwarmKey decrypts the swarm key saved in dataDir.
func storedSwarmKey(t *testing.T, dataDir string) *ecdsa.PrivateKey {
	t.Helper()

	data, err := filekeystore.New(filepath.Join(dataDir, "keys")).Read("swarm")
	if err != nil {
		t.Fatal(err)
	}
	pk, err := filekeystore.DecryptKey(data, testPassword, crypto.EDGSecp256_K1)
	if err != nil {
		t.Fatal(err)
	}
	return pk
}

// writeKeystoreFile writes pk as a JSON keystore file encrypted with password
// and returns its path.
func writeKeystoreFile(t *testing.T, pk *ecdsa.PrivateKey, password string) string {
	t.Helper()

	dir := t.TempDir()
	if err := filekeystore.New(dir).ImportKey("external", password, pk, crypto.EDGSecp256_K1); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "external.key")
}

// writeHexKeyFile writes pk hex-encoded, the way wallets export it, and returns
// the file path.
func writeHexKeyFile(t *testing.T, pk *ecdsa.PrivateKey) string {
	t.Helper()

	b, err := crypto.EncodeSecp256k1PrivateKey(pk)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "key.hex")
	if err := os.WriteFile(path, []byte("0x"+hex.EncodeToString(b)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// writePasswordFile writes password followed by a newline and returns the file
// path.
func writePasswordFile(t *testing.T, password string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(path, []byte(password+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()

	pk, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}
	return pk
}

func swarmKeyExists(t *testing.T, dataDir string) bool {
	t.Helper()

	exists, err := filekeystore.New(filepath.Join(dataDir, "keys")).Exists("swarm")
	if err != nil {
		t.Fatal(err)
	}
	return exists
}

// importKey runs bee keys import on dataDir with the node password and extra
// args, and returns the output.
func importKey(t *testing.T, dataDir string, args ...string) (string, error) {
	t.Helper()

	return run(t, append([]string{"keys", "import", "--data-dir", dataDir, "--password", testPassword}, args...))
}

func TestKeysImport(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		format string
		file   func(t *testing.T, pk *ecdsa.PrivateKey) string
	}{
		{
			format: "keystore",
			file: func(t *testing.T, pk *ecdsa.PrivateKey) string {
				t.Helper()
				return writeKeystoreFile(t, pk, testPassword)
			},
		},
		{format: "hex", file: writeHexKeyFile},
	} {
		t.Run(tc.format, func(t *testing.T) {
			t.Parallel()

			pk := newKey(t)
			file := tc.file(t, pk)
			dataDir := t.TempDir()

			// the same key again is accepted
			for _, want := range []string{"imported swarm key", "already imported"} {
				out, err := importKey(t, dataDir, "--format", tc.format, "--input", file)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(out, want) {
					t.Fatalf("got output %q, want %q", out, want)
				}
				if !storedSwarmKey(t, dataDir).Equal(pk) {
					t.Fatal("imported key is not saved in the data directory")
				}
			}

			// the node uses the imported key
			if err := initNode(t, dataDir); err != nil {
				t.Fatal(err)
			}
			if !storedSwarmKey(t, dataDir).Equal(pk) {
				t.Fatal("saved key changed")
			}

			// a different key is refused and does not replace the saved one
			_, err := importKey(t, dataDir, "--format", tc.format, "--input", tc.file(t, newKey(t)))
			if err == nil || !strings.Contains(err.Error(), "different swarm key") {
				t.Fatalf("got error %v, want a different swarm key error", err)
			}
			if !storedSwarmKey(t, dataDir).Equal(pk) {
				t.Fatal("saved key was replaced")
			}
		})
	}
}

// TestKeysImportAfterInstall follows the steps in the different swarm key error
// on a node that was only initialized, as package installation does.
func TestKeysImportAfterInstall(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	if err := initNode(t, dataDir); err != nil {
		t.Fatal(err)
	}

	pk := newKey(t)
	file := writeKeystoreFile(t, pk, testPassword)
	keyPath := filepath.Join(dataDir, "keys", "swarm.key")

	_, err := importKey(t, dataDir, "--input", file)
	if err == nil || !strings.Contains(err.Error(), "move "+keyPath+" to a safe place") {
		t.Fatalf("got error %v, want one that says to move %s", err, keyPath)
	}

	if err := os.Rename(keyPath, filepath.Join(t.TempDir(), "swarm.key")); err != nil {
		t.Fatal(err)
	}

	// the other keys of the node are encrypted with a different password
	_, err = run(t, []string{"keys", "import", "--data-dir", dataDir, "--password", "wrong", "--format", "hex", "--input", writeHexKeyFile(t, pk)})
	if !errors.Is(err, keystore.ErrInvalidPassword) {
		t.Fatalf("got error %v, want %v", err, keystore.ErrInvalidPassword)
	}
	if swarmKeyExists(t, dataDir) {
		t.Fatal("key saved with a password that does not unlock the other keys")
	}

	if _, err := importKey(t, dataDir, "--input", file); err != nil {
		t.Fatal(err)
	}
	if err := initNode(t, dataDir); err != nil {
		t.Fatal(err)
	}
	if !storedSwarmKey(t, dataDir).Equal(pk) {
		t.Fatal("imported key is not saved in the data directory")
	}
}

func TestKeysImportInvalid(t *testing.T) {
	t.Parallel()

	missing := filepath.Join(t.TempDir(), "missing")
	notHex := filepath.Join(t.TempDir(), "not-hex")
	if err := os.WriteFile(notHex, []byte("not a key\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		args []string
		want error
	}{
		{name: "no input"},
		{name: "unknown format", args: []string{"--input", missing, "--format", "pem"}},
		{name: "missing input", args: []string{"--input", missing}, want: os.ErrNotExist},
		{name: "wrong password", args: []string{"--input", writeKeystoreFile(t, newKey(t), "other-password")}, want: keystore.ErrInvalidPassword},
		{name: "wrong input password", args: []string{"--input", writeKeystoreFile(t, newKey(t), testPassword), "--input-password-file", writePasswordFile(t, "wrong")}, want: keystore.ErrInvalidPassword},
		{name: "missing input password file", args: []string{"--input", writeKeystoreFile(t, newKey(t), testPassword), "--input-password-file", missing}, want: os.ErrNotExist},
		{name: "input password with hex", args: []string{"--input", writeHexKeyFile(t, newKey(t)), "--format", "hex", "--input-password-file", writePasswordFile(t, testPassword)}},
		{name: "not a hex key", args: []string{"--input", notHex, "--format", "hex"}, want: crypto.ErrInvalidSecp256k1PrivateKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dataDir := t.TempDir()
			_, err := importKey(t, dataDir, tc.args...)
			if err == nil {
				t.Fatal("expected an error")
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("got error %v, want %v", err, tc.want)
			}
			if swarmKeyExists(t, dataDir) {
				t.Fatal("a swarm key was created")
			}
		})
	}
}

// countingPasswordReader returns password and counts how often it was asked.
type countingPasswordReader struct {
	password string
	calls    int
}

func (r *countingPasswordReader) ReadPassword() (string, error) {
	r.calls++
	return r.password, nil
}

// TestKeysImportPrompt checks how often the node password is asked: once when
// it already unlocks a key, twice when it is a new one.
func TestKeysImportPrompt(t *testing.T) {
	t.Parallel()

	const keystorePassword = "wallet-password"
	pk := newKey(t)

	for _, tc := range []struct {
		name string
		args []string
		want int
	}{
		{name: "keystore", args: []string{"--input", writeKeystoreFile(t, pk, testPassword)}, want: 1},
		{name: "keystore with own password", args: []string{"--input", writeKeystoreFile(t, pk, keystorePassword), "--input-password-file", writePasswordFile(t, keystorePassword)}, want: 2},
		{name: "hex", args: []string{"--input", writeHexKeyFile(t, pk), "--format", "hex"}, want: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dataDir := t.TempDir()
			reader := &countingPasswordReader{password: testPassword}
			if _, err := run(t, append([]string{"keys", "import", "--data-dir", dataDir}, tc.args...), cmd.WithPasswordReader(reader)); err != nil {
				t.Fatal(err)
			}
			if reader.calls != tc.want {
				t.Fatalf("password asked %d times, want %d", reader.calls, tc.want)
			}
			if !storedSwarmKey(t, dataDir).Equal(pk) {
				t.Fatal("imported key is not saved in the data directory")
			}

			// the first start asks for the password of the imported key
			reader = &countingPasswordReader{password: testPassword}
			if _, err := run(t, []string{"init", "--data-dir", dataDir}, cmd.WithPasswordReader(reader)); err != nil {
				t.Fatal(err)
			}
			if reader.calls != 1 {
				t.Fatalf("password asked %d times on first start, want 1", reader.calls)
			}
		})
	}
}

func TestKeysExport(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	if err := initNode(t, dataDir); err != nil {
		t.Fatal(err)
	}
	pk := storedSwarmKey(t, dataDir)
	export := []string{"keys", "export", "--data-dir", dataDir}

	t.Run("keystore", func(t *testing.T) {
		t.Parallel()

		out, err := run(t, export)
		if err != nil {
			t.Fatal(err)
		}
		got, err := filekeystore.DecryptKey([]byte(out), testPassword, crypto.EDGSecp256_K1)
		if err != nil {
			t.Fatal(err)
		}
		if !got.Equal(pk) {
			t.Fatal("exported keystore holds a different key")
		}
	})

	t.Run("hex", func(t *testing.T) {
		t.Parallel()

		out, err := run(t, append(export, "--format", "hex", "--password", testPassword))
		if err != nil {
			t.Fatal(err)
		}
		got, err := crypto.DecodeSecp256k1PrivateKeyHex(out)
		if err != nil {
			t.Fatal(err)
		}
		if !got.Equal(pk) {
			t.Fatal("exported hex holds a different key")
		}
	})

	t.Run("hex wrong password", func(t *testing.T) {
		t.Parallel()

		out, err := run(t, append(export, "--format", "hex", "--password", "wrong"))
		if !errors.Is(err, keystore.ErrInvalidPassword) {
			t.Fatalf("got error %v, want %v", err, keystore.ErrInvalidPassword)
		}
		if out != "" {
			t.Fatal("output written on error")
		}
	})

	t.Run("output file", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(t.TempDir(), "key.hex")
		out, err := run(t, append(export, "--format", "hex", "--password", testPassword, "--output", path))
		if err != nil {
			t.Fatal(err)
		}
		if out != "" {
			t.Fatal("key written to standard output")
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		// Windows does not report Unix permission bits
		if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o600 {
			t.Fatalf("got file mode %o, want 600", perm)
		}

		// an existing file is not overwritten
		_, err = run(t, append(export, "--output", path))
		if !errors.Is(err, os.ErrExist) {
			t.Fatalf("got error %v, want %v", err, os.ErrExist)
		}
	})

	t.Run("unknown format", func(t *testing.T) {
		t.Parallel()

		if _, err := run(t, append(export, "--format", "pem")); err == nil {
			t.Fatal("expected an error")
		}
	})

	t.Run("no key", func(t *testing.T) {
		t.Parallel()

		emptyDir := t.TempDir()
		_, err := run(t, []string{"keys", "export", "--data-dir", emptyDir})
		if err == nil || !strings.Contains(err.Error(), "no swarm key") {
			t.Fatalf("got error %v, want a no swarm key error", err)
		}
		if swarmKeyExists(t, emptyDir) {
			t.Fatal("export created a swarm key")
		}
	})
}

// TestKeysExportImport moves a key from one node to another in both formats.
func TestKeysExportImport(t *testing.T) {
	t.Parallel()

	source := t.TempDir()
	if err := initNode(t, source); err != nil {
		t.Fatal(err)
	}
	pk := storedSwarmKey(t, source)

	for _, format := range []string{"keystore", "hex"} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()

			file := filepath.Join(t.TempDir(), "exported")
			if _, err := run(t, []string{"keys", "export", "--data-dir", source, "--format", format, "--password", testPassword, "--output", file}); err != nil {
				t.Fatal(err)
			}

			target := t.TempDir()
			if _, err := importKey(t, target, "--format", format, "--input", file); err != nil {
				t.Fatal(err)
			}
			if !storedSwarmKey(t, target).Equal(pk) {
				t.Fatal("moved key differs")
			}
		})
	}
}
