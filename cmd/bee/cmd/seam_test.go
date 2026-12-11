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
