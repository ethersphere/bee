// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd_test

import (
	"testing"

	"github.com/ethersphere/bee/v2/cmd/bee/cmd"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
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
