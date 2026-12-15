// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd_test

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/ethersphere/bee/v2/cmd/bee/cmd"
	"github.com/ethersphere/bee/v2/pkg/node"
	"github.com/ethersphere/bee/v2/pkg/postage"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"
)

func TestWithExtraCommands(t *testing.T) {
	extra := &cobra.Command{Use: "envinfo", Short: "extra"}
	c, err := cmd.NewCommand(cmd.WithHomeDir(homeDir), cmd.WithExtraCommands(extra))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Root().Find([]string{"envinfo"}); err != nil {
		t.Fatalf("extra command not mounted: %v", err)
	}
}

func TestWithCommandFlags(t *testing.T) {
	c, err := cmd.NewCommand(cmd.WithHomeDir(homeDir),
		cmd.WithCommandFlags("start", func(fs *pflag.FlagSet) {
			fs.String("extra-api-addr", ":1733", "extra api addr")
		}))
	if err != nil {
		t.Fatal(err)
	}
	start, _, err := c.Root().Find([]string{"start"})
	if err != nil {
		t.Fatal(err)
	}
	if start.Flags().Lookup("extra-api-addr") == nil {
		t.Fatal("flag not registered on start command")
	}
}

func TestWithRootName(t *testing.T) {
	c, err := cmd.NewCommand(cmd.WithHomeDir(homeDir), cmd.WithRootName("outer"))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Root().Use; got != "outer" {
		t.Fatalf("root name = %q, want %q", got, "outer")
	}
}

func TestWithPostNodeStartError(t *testing.T) {
	hookErr := errors.New("hook error")
	var called bool
	c, err := cmd.NewCommand(
		cmd.WithHomeDir(homeDir),
		cmd.WithArgs("start",
			"--data-dir", t.TempDir(),
			"--password", "test",
			"--mainnet=false",
			"--network-id", "10",
			"--node-mode", "ultra-light",
			"--bootnode", "",
			"--api-addr", "127.0.0.1:0",
			"--p2p-addr", "127.0.0.1:0",
			"--verbosity", "0",
		),
		cmd.WithOutput(io.Discard),
		cmd.WithPostNodeStart(func(context.Context, *node.Bee, *viper.Viper) error {
			called = true
			return hookErr
		}),
	)
	if err != nil {
		t.Fatal(err)
	}

	err = c.Execute()
	if !called {
		t.Fatal("post node start hook not called")
	}
	if !errors.Is(err, hookErr) {
		t.Fatalf("got error %v, want it to wrap %v", err, hookErr)
	}
}

// TestWithPreNodeShutdown checks that the pre-shutdown hook runs when a
// started node stops, also after the post-start hook failed, and before the
// node closes its stamping state.
func TestWithPreNodeShutdown(t *testing.T) {
	var (
		bee           *node.Bee
		called        bool
		storeReadErr  error
		hookErr       = errors.New("hook error")
		afterShutdown error
	)
	c, err := cmd.NewCommand(
		cmd.WithHomeDir(homeDir),
		cmd.WithArgs("start",
			"--data-dir", t.TempDir(),
			"--password", "test",
			"--mainnet=false",
			"--network-id", "10",
			"--node-mode", "ultra-light",
			"--bootnode", "",
			"--api-addr", "127.0.0.1:0",
			"--p2p-addr", "127.0.0.1:0",
			"--verbosity", "0",
		),
		cmd.WithOutput(io.Discard),
		// A failing post-start hook stops the node at once.
		cmd.WithPostNodeStart(func(_ context.Context, b *node.Bee, _ *viper.Viper) error {
			bee = b
			return hookErr
		}),
		cmd.WithPreNodeShutdown(func() error {
			called = true
			_, storeReadErr = bee.Stamping.Stamps.Count(&postage.StampIssuerItem{})
			return nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}

	if err := c.Execute(); !errors.Is(err, hookErr) {
		t.Fatalf("got error %v, want it to wrap %v", err, hookErr)
	}
	if !called {
		t.Fatal("pre node shutdown hook not called")
	}
	if storeReadErr != nil {
		t.Fatalf("stamper store read in the hook: %v; want the node's state still open", storeReadErr)
	}
	// The same read fails once the node has shut down: the hook ran first.
	if _, afterShutdown = bee.Stamping.Stamps.Count(&postage.StampIssuerItem{}); afterShutdown == nil {
		t.Fatal("stamper store still open after the node stopped; the check above proves nothing")
	}
}
