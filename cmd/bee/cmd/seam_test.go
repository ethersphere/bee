// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"io"
	"math/big"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ethersphere/bee/v2/cmd/bee/cmd"
	"github.com/ethersphere/bee/v2/pkg/accesscontrol"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/file/loadsave"
	"github.com/ethersphere/bee/v2/pkg/file/pipeline"
	"github.com/ethersphere/bee/v2/pkg/file/pipeline/builder"
	"github.com/ethersphere/bee/v2/pkg/file/redundancy"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/node"
	"github.com/ethersphere/bee/v2/pkg/postage"
	"github.com/ethersphere/bee/v2/pkg/storage"
	testingc "github.com/ethersphere/bee/v2/pkg/storage/testing"
	"github.com/ethersphere/bee/v2/pkg/storer"
	mockstorer "github.com/ethersphere/bee/v2/pkg/storer/mock"
	"github.com/ethersphere/bee/v2/pkg/swarm"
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

// TestWithCommandFlagsDuplicate checks that a flag the command already has
// is an error from NewCommand, not a panic.
func TestWithCommandFlagsDuplicate(t *testing.T) {
	extra := func(fs *pflag.FlagSet) { fs.StringP("extra", "x", "", "extra") }
	for _, tc := range []struct {
		name string
		opts []cmd.Option
		want string
	}{{
		name: "start's own flag",
		opts: []cmd.Option{cmd.WithCommandFlags("start", func(fs *pflag.FlagSet) { fs.String("data-dir", "", "") })},
		want: "--data-dir",
	}, {
		name: "inherited flag",
		opts: []cmd.Option{cmd.WithCommandFlags("start", func(fs *pflag.FlagSet) { fs.String("config", "", "") })},
		want: "--config",
	}, {
		name: "registered twice",
		opts: []cmd.Option{cmd.WithCommandFlags("start", extra), cmd.WithCommandFlags("start", extra)},
		want: "--extra",
	}, {
		name: "shorthand",
		opts: []cmd.Option{
			cmd.WithCommandFlags("start", extra),
			cmd.WithCommandFlags("start", func(fs *pflag.FlagSet) { fs.BoolP("other", "x", false, "") }),
		},
		want: "-x (--other)",
	}} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := cmd.NewCommand(append([]cmd.Option{cmd.WithHomeDir(homeDir)}, tc.opts...)...)
			if err == nil || !strings.Contains(err.Error(), tc.want+" is already defined") {
				t.Fatalf("got error %v, want one naming %s", err, tc.want)
			}
		})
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

// TestWithPreNodeStart checks that the pre-start hook runs before the node is
// built, with the resolved config and a context the node's shutdown cancels.
func TestWithPreNodeStart(t *testing.T) {
	var (
		order     []string
		hookCtx   context.Context
		apiAddr   string
		ctxBefore error
		hookErr   = errors.New("hook error")
	)
	c, err := cmd.NewCommand(
		cmd.WithHomeDir(homeDir),
		startArgs(t, "0"),
		cmd.WithOutput(io.Discard),
		cmd.WithPreNodeStart(func(ctx context.Context, cfg *viper.Viper) error {
			order = append(order, "pre")
			hookCtx, ctxBefore, apiAddr = ctx, ctx.Err(), cfg.GetString("api-addr")
			return nil
		}),
		cmd.WithOpenStamping(func(p node.StampingParams) (storage.Store, postage.Service, error) {
			order = append(order, "build")
			return node.OpenStamping(p)
		}),
		// A failing post-start hook stops the node at once.
		cmd.WithPostNodeStart(func(context.Context, *node.Bee, *viper.Viper) error {
			order = append(order, "post")
			return hookErr
		}),
	)
	if err != nil {
		t.Fatal(err)
	}

	if err := c.Execute(); !errors.Is(err, hookErr) {
		t.Fatalf("got error %v, want it to wrap %v", err, hookErr)
	}
	if want := []string{"pre", "build", "post"}; !slices.Equal(order, want) {
		t.Fatalf("hooks ran in order %v, want %v", order, want)
	}
	if ctxBefore != nil {
		t.Fatalf("context already done in the hook: %v", ctxBefore)
	}
	if apiAddr != "127.0.0.1:0" {
		t.Fatalf("api-addr in the hook = %q, want the resolved 127.0.0.1:0", apiAddr)
	}
	if hookCtx.Err() == nil {
		t.Fatal("the hook's context is not canceled after the node stopped")
	}
}

// TestWithPreNodeStartError checks that a failing pre-start hook stops the
// start before the node is built, and that its error is returned.
func TestWithPreNodeStartError(t *testing.T) {
	hookErr := errors.New("hook error")
	var built, started bool
	c, err := cmd.NewCommand(
		cmd.WithHomeDir(homeDir),
		startArgs(t, "0"),
		cmd.WithOutput(io.Discard),
		cmd.WithPreNodeStart(func(context.Context, *viper.Viper) error {
			return hookErr
		}),
		cmd.WithOpenStamping(func(p node.StampingParams) (storage.Store, postage.Service, error) {
			built = true
			return node.OpenStamping(p)
		}),
		cmd.WithPostNodeStart(func(context.Context, *node.Bee, *viper.Viper) error {
			started = true
			return nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}

	if err := c.Execute(); !errors.Is(err, hookErr) {
		t.Fatalf("got error %v, want it to wrap %v", err, hookErr)
	}
	if built || started {
		t.Fatalf("node built %v, post-start hook run %v; want neither", built, started)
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
			_, storeReadErr = stampOnce(bee.Stamping)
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
		t.Fatalf("stamp in the hook: %v; want the node's state still open", storeReadErr)
	}
	// The same stamp fails once the node has shut down: the hook ran first.
	if _, afterShutdown = stampOnce(bee.Stamping); afterShutdown == nil {
		t.Fatal("stamper store still open after the node stopped; the check above proves nothing")
	}
}

// startArgs starts an ultra-light node with no chain on loopback ports,
// logging at verbosity.
func startArgs(t *testing.T, verbosity string) cmd.Option {
	t.Helper()
	return cmd.WithArgs("start",
		"--data-dir", t.TempDir(),
		"--password", "test",
		"--mainnet=false",
		"--network-id", "10",
		"--node-mode", "ultra-light",
		"--bootnode", "",
		"--api-addr", "127.0.0.1:0",
		"--p2p-addr", "127.0.0.1:0",
		"--verbosity", verbosity,
	)
}

// TestWithOpenStamping checks that the node opens its stamping state with
// the given opener, and that node.Stamping reaches the store and stamp
// issuers it returned through narrow types that can't close or write them;
// without a chain there is no postage contract.
func TestWithOpenStamping(t *testing.T) {
	var (
		opened      bool
		stamps      storage.Store
		issuers     postage.Service
		got         *node.Stamping
		stamped     int
		labelErr    error
		batchesErr  error
		usable      bool
		openedBatch = testingc.GenerateTestRandomChunk().Address().Bytes()
		stampErr    error
		stopErr     = errors.New("stop")
	)
	c, err := cmd.NewCommand(
		cmd.WithHomeDir(homeDir),
		startArgs(t, "0"),
		cmd.WithOutput(io.Discard),
		cmd.WithOpenStamping(func(p node.StampingParams) (storage.Store, postage.Service, error) {
			opened = true
			var err error
			stamps, issuers, err = node.OpenStamping(p)
			if err == nil {
				err = issuers.Add(postage.NewStampIssuer("opened", "", openedBatch, big.NewInt(1), 17, 16, 1, true))
			}
			return stamps, issuers, err
		}),
		cmd.WithPostNodeStart(func(_ context.Context, b *node.Bee, _ *viper.Viper) error {
			got = b.Stamping
			// A stamp from node.Stamping lands in the opener's store.
			if _, stampErr = stampOnce(b.Stamping); stampErr == nil {
				stamped, stampErr = stamps.Count(&postage.StampItem{})
			}
			// The other methods reach the opener's issuers and the node's
			// batch store (empty without a chain).
			labelErr = b.Stamping.Issuers.UpdateIssuerLabel(openedBatch, "relabeled")
			// Without a chain the batch isn't usable, so GetStampIssuer
			// refuses it: that refusal shows the call reaches the issuers.
			if _, _, err := b.Stamping.Issuers.GetStampIssuer(openedBatch); err == nil {
				labelErr = errors.New("GetStampIssuer gave an issuer for a batch with no chain")
			}
			for _, issuer := range b.Stamping.Issuers.StampIssuers() {
				usable = usable || b.Stamping.Issuers.IssuerUsable(issuer)
			}
			batchesErr = checkBatchReader(b.Stamping.Batches)
			return stopErr
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Execute(); !errors.Is(err, stopErr) {
		t.Fatalf("got error %v, want it to wrap %v", err, stopErr)
	}
	if stampErr != nil {
		t.Fatal(stampErr)
	}
	if stamped != 1 {
		t.Fatalf("%d stamps in the opener's store, want the one node.Stamping issued", stamped)
	}
	if !opened {
		t.Fatal("opener not called")
	}
	if got == nil {
		t.Fatal("node.Stamping not set")
	}
	if got.Issuers == nil || !slices.ContainsFunc(got.Issuers.StampIssuers(), func(i *postage.StampIssuer) bool {
		return bytes.Equal(i.ID(), openedBatch)
	}) {
		t.Fatal("node.Stamping.Issuers does not hold the issuers the opener returned")
	}
	if labelErr != nil {
		t.Fatalf("label through node.Stamping.Issuers: %v", labelErr)
	}
	if i := slices.IndexFunc(issuers.StampIssuers(), func(i *postage.StampIssuer) bool {
		return bytes.Equal(i.ID(), openedBatch) && i.Label() == "relabeled"
	}); i < 0 {
		t.Fatal("the label set through node.Stamping is not in the opener's issuers")
	}
	if usable {
		t.Error("node.Stamping.Issuers calls a batch with no chain usable")
	}
	if batchesErr != nil {
		t.Error(batchesErr)
	}
	// What the node hands out can't be closed or written to: the node owns it.
	if _, ok := got.Issuers.(io.Closer); ok {
		t.Error("node.Stamping.Issuers can be closed")
	}
	if _, ok := got.Issuers.(interface {
		Add(*postage.StampIssuer) error
	}); ok {
		t.Error("node.Stamping.Issuers can add issuers")
	}
	if _, ok := got.Batches.(interface{ Save(*postage.Batch) error }); ok {
		t.Error("node.Stamping.Batches can save batches")
	}
	if got.Contract != nil {
		t.Fatalf("contract %v: want none without a chain", got.Contract)
	}
}

// TestWithOpenStampingError checks that the node doesn't start when the
// opener fails, and logs why. (A node that fails to build logs the error
// and start returns nil, opener or not.)
func TestWithOpenStampingError(t *testing.T) {
	openErr := errors.New("open error")
	var (
		started bool
		out     bytes.Buffer
	)
	c, err := cmd.NewCommand(
		cmd.WithHomeDir(homeDir),
		startArgs(t, "error"),
		cmd.WithOutput(&out),
		cmd.WithOpenStamping(func(node.StampingParams) (storage.Store, postage.Service, error) {
			return nil, nil, openErr
		}),
		cmd.WithPostNodeStart(func(context.Context, *node.Bee, *viper.Viper) error {
			started = true
			return nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Execute(); err != nil {
		t.Fatal(err)
	}
	if started {
		t.Fatal("node started without its stamping state")
	}
	if got := out.String(); !strings.Contains(got, "failed to build bee node") || !strings.Contains(got, openErr.Error()) {
		t.Fatalf("log %q: want the opener's error", got)
	}
}

// closeStore and closeIssuers record that the node closed what they wrap.
type closeStore struct {
	storage.Store
	closed bool
}

func (s *closeStore) Close() error { s.closed = true; return s.Store.Close() }

type closeIssuers struct {
	postage.Service
	closed bool
}

func (s *closeIssuers) Close() error { s.closed = true; return s.Service.Close() }

// TestWithOpenStampingNil checks that the node doesn't start when the opener
// returns no error but no store or no issuers, and closes the half it got.
func TestWithOpenStampingNil(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		keepStore, keepIssuers bool
	}{
		{name: "neither"},
		{name: "no issuers", keepStore: true},
		{name: "no store", keepIssuers: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var (
				started bool
				out     bytes.Buffer
				stamps  *closeStore
				issuers *closeIssuers
			)
			c, err := cmd.NewCommand(
				cmd.WithHomeDir(homeDir),
				startArgs(t, "error"),
				cmd.WithOutput(&out),
				cmd.WithOpenStamping(func(p node.StampingParams) (storage.Store, postage.Service, error) {
					s, i, err := node.OpenStamping(p)
					if err != nil {
						return nil, nil, err
					}
					stamps, issuers = &closeStore{Store: s}, &closeIssuers{Service: i}
					var (
						retStore   storage.Store
						retIssuers postage.Service
					)
					if tc.keepStore {
						retStore = stamps
					}
					if tc.keepIssuers {
						retIssuers = issuers
					}
					return retStore, retIssuers, nil
				}),
				cmd.WithPostNodeStart(func(context.Context, *node.Bee, *viper.Viper) error {
					started = true
					return nil
				}),
			)
			if err != nil {
				t.Fatal(err)
			}
			if err := c.Execute(); err != nil {
				t.Fatal(err)
			}
			if started {
				t.Fatal("node started without its stamping state")
			}
			if got := out.String(); !strings.Contains(got, node.ErrNoStampingState.Error()) {
				t.Fatalf("log %q: want %v", got, node.ErrNoStampingState)
			}
			if stamps == nil {
				t.Fatal("opener not called")
			}
			if stamps.closed != tc.keepStore {
				t.Errorf("store closed %t, want %t: the node closes only what it got", stamps.closed, tc.keepStore)
			}
			if issuers.closed != tc.keepIssuers {
				t.Errorf("issuers closed %t, want %t: the node closes only what it got", issuers.closed, tc.keepIssuers)
			}
			// Close what the opener kept back.
			if !tc.keepIssuers {
				_ = issuers.Service.Close()
			}
			if !tc.keepStore {
				_ = stamps.Store.Close()
			}
		})
	}
}

// TestNodeUploads checks that node.Bee.Uploads is the node's own upload
// store: a chunk put in a session under a new tag is counted in that tag
// (pushing it is the pusher's job, later), an unknown tag is not found, and
// the chunk is in the store the node's chunk service reads from; the tag is
// listed and can be deleted, as bee's tag API needs.
func TestNodeUploads(t *testing.T) {
	stopErr := errors.New("stop")
	ch := testingc.GenerateTestRandomChunk()
	var checkErr error
	c, err := cmd.NewCommand(
		cmd.WithHomeDir(homeDir),
		startArgs(t, "0"),
		cmd.WithOutput(io.Discard),
		cmd.WithPostNodeStart(func(ctx context.Context, b *node.Bee, _ *viper.Viper) error {
			checkErr = checkUploads(ctx, b, ch)
			return stopErr
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Execute(); !errors.Is(err, stopErr) {
		t.Fatalf("got error %v, want it to wrap %v", err, stopErr)
	}
	if checkErr != nil {
		t.Fatal(checkErr)
	}
}

func checkUploads(ctx context.Context, b *node.Bee, ch swarm.Chunk) error {
	if b.Uploads == nil {
		return errors.New("node.Uploads not set")
	}
	tag, err := b.Uploads.NewSession()
	if err != nil {
		return fmt.Errorf("new session: %w", err)
	}
	if _, err := b.Uploads.Session(tag.TagID + 1); !errors.Is(err, storage.ErrNotFound) {
		return fmt.Errorf("unknown tag: got %w, want storage.ErrNotFound", err)
	}
	session, err := b.Uploads.Upload(ctx, false, tag.TagID)
	if err != nil {
		return fmt.Errorf("upload: %w", err)
	}
	if err := session.Put(ctx, ch); err != nil {
		return fmt.Errorf("put: %w", err)
	}
	if err := session.Done(ch.Address()); err != nil {
		return fmt.Errorf("done: %w", err)
	}
	got, err := b.Uploads.Session(tag.TagID)
	if err != nil {
		return fmt.Errorf("session: %w", err)
	}
	if got.Split != 1 || !got.Address.Equal(ch.Address()) {
		return fmt.Errorf("tag split %d, root %s: want one chunk split, root %s", got.Split, got.Address, ch.Address())
	}
	read, err := b.Chunks.Get(ctx, ch.Address())
	if err != nil {
		return fmt.Errorf("read back through the chunk service: %w", err)
	}
	if !bytes.Equal(read.Data(), ch.Data()) {
		return errors.New("read back other data")
	}
	listed, err := b.Uploads.ListSessions(ctx, 0, 0, 100)
	if err != nil {
		return fmt.Errorf("list sessions: %w", err)
	}
	if !slices.ContainsFunc(listed, func(s storer.SessionInfo) bool { return s.TagID == tag.TagID }) {
		return fmt.Errorf("tag %d not listed in %v", tag.TagID, listed)
	}
	if err := b.Uploads.DeleteSession(tag.TagID); err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	if _, err := b.Uploads.Session(tag.TagID); !errors.Is(err, storage.ErrNotFound) {
		return fmt.Errorf("deleted tag: got %w, want storage.ErrNotFound", err)
	}
	return nil
}

// TestNodeCache checks that node.Bee.Cache puts chunks in the node's own
// store: a chunk put there is read back through the node's chunk service.
func TestNodeCache(t *testing.T) {
	stopErr := errors.New("stop")
	ch := testingc.GenerateTestRandomChunk()
	var checkErr error
	c, err := cmd.NewCommand(
		cmd.WithHomeDir(homeDir),
		startArgs(t, "0"),
		cmd.WithOutput(io.Discard),
		cmd.WithPostNodeStart(func(ctx context.Context, b *node.Bee, _ *viper.Viper) error {
			checkErr = checkCache(ctx, b, ch)
			return stopErr
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Execute(); !errors.Is(err, stopErr) {
		t.Fatalf("got error %v, want it to wrap %v", err, stopErr)
	}
	if checkErr != nil {
		t.Fatal(checkErr)
	}
}

func checkCache(ctx context.Context, b *node.Bee, ch swarm.Chunk) error {
	if b.Cache == nil {
		return errors.New("node.Cache not set")
	}
	if _, err := b.Chunks.Get(ctx, ch.Address()); err == nil {
		return errors.New("chunk found before it was cached")
	}
	if err := b.Cache.Put(ctx, ch); err != nil {
		return fmt.Errorf("put: %w", err)
	}
	read, err := b.Chunks.Get(ctx, ch.Address())
	if err != nil {
		return fmt.Errorf("read back through the chunk service: %w", err)
	}
	if !bytes.Equal(read.Data(), ch.Data()) {
		return errors.New("read back other data")
	}
	return nil
}

// TestNodeStewardship checks that a started node gives embedding programs its
// retrievability check, and that the check asks the network only: a chunk the
// node holds itself, with no peers to fetch it from, is not retrievable.
func TestNodeStewardship(t *testing.T) {
	stopErr := errors.New("stop")
	ch := testingc.GenerateTestRandomChunk()
	var checkErr error
	c, err := cmd.NewCommand(
		cmd.WithHomeDir(homeDir),
		startArgs(t, "0"),
		cmd.WithOutput(io.Discard),
		cmd.WithPostNodeStart(func(ctx context.Context, b *node.Bee, _ *viper.Viper) error {
			checkErr = checkStewardship(ctx, b, ch)
			return stopErr
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Execute(); !errors.Is(err, stopErr) {
		t.Fatalf("got error %v, want it to wrap %v", err, stopErr)
	}
	if checkErr != nil {
		t.Fatal(checkErr)
	}
}

func checkStewardship(ctx context.Context, b *node.Bee, ch swarm.Chunk) error {
	if b.Stewardship == nil {
		return errors.New("node.Stewardship not set")
	}
	tag, err := b.Uploads.NewSession()
	if err != nil {
		return fmt.Errorf("new session: %w", err)
	}
	session, err := b.Uploads.Upload(ctx, false, tag.TagID)
	if err != nil {
		return fmt.Errorf("upload: %w", err)
	}
	if err := session.Put(ctx, ch); err != nil {
		return fmt.Errorf("put: %w", err)
	}
	if err := session.Done(ch.Address()); err != nil {
		return fmt.Errorf("done: %w", err)
	}
	if _, err := b.Chunks.Get(ctx, ch.Address()); err != nil {
		return fmt.Errorf("the chunk is not in the local store: %w", err)
	}
	ok, err := b.Stewardship.IsRetrievable(ctx, ch.Address(), redundancy.NONE)
	if err != nil {
		return fmt.Errorf("is retrievable: %w", err)
	}
	if ok {
		return errors.New("a chunk only in the local store is retrievable; want the network asked only")
	}
	return nil
}

// TestNodeAccessControl checks that a started node gives embedding programs
// its access control with the node's key as publisher: the publisher is the
// key the node signs with, and a reference encrypted for it decrypts again.
func TestNodeAccessControl(t *testing.T) {
	stopErr := errors.New("stop")
	var checkErr error
	c, err := cmd.NewCommand(
		cmd.WithHomeDir(homeDir),
		startArgs(t, "0"),
		cmd.WithOutput(io.Discard),
		cmd.WithPostNodeStart(func(ctx context.Context, b *node.Bee, _ *viper.Viper) error {
			checkErr = checkAccessControl(ctx, b)
			return stopErr
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Execute(); !errors.Is(err, stopErr) {
		t.Fatalf("got error %v, want it to wrap %v", err, stopErr)
	}
	if checkErr != nil {
		t.Fatal(checkErr)
	}
}

func checkAccessControl(ctx context.Context, b *node.Bee) error {
	if b.AccessControl == nil || b.AccessControl.AccessController == nil {
		return errors.New("node.AccessControl not set")
	}
	if _, ok := b.AccessControl.AccessController.(io.Closer); ok {
		return errors.New("node.AccessControl hands out a controller that can be closed")
	}
	if b.AccessControl.Publisher == nil {
		return errors.New("access control publisher not set")
	}
	publisher, err := crypto.NewEthereumAddress(*b.AccessControl.Publisher)
	if err != nil {
		return fmt.Errorf("publisher address: %w", err)
	}
	if !bytes.Equal(publisher, b.Stamping.Owner.Bytes()) {
		return errors.New("access control publisher is not the node key")
	}

	st := mockstorer.New()
	ls := loadsave.New(st.ChunkStore(), st.Cache(), func() pipeline.Interface {
		return builder.NewPipelineBuilder(ctx, st.Cache(), false, redundancy.NONE)
	}, redundancy.DefaultDownloadLevel)
	// ACT encrypts references of encrypted content only: an address and a
	// key, 64 bytes.
	ref := swarm.NewAddress(append(testingc.GenerateTestRandomChunk().Address().Bytes(), testingc.GenerateTestRandomChunk().Address().Bytes()...))
	_, history, encrypted, err := b.AccessControl.UploadHandler(ctx, ls, ref, b.AccessControl.Publisher, swarm.ZeroAddress)
	if err != nil {
		return fmt.Errorf("upload handler: %w", err)
	}
	got, err := b.AccessControl.DownloadHandler(ctx, ls, encrypted, b.AccessControl.Publisher, history, accesscontrol.LatestTimestamp)
	if err != nil {
		return fmt.Errorf("download handler: %w", err)
	}
	if !got.Equal(ref) {
		return fmt.Errorf("decrypted %s, want %s", got, ref)
	}

	// The grantee list: add one, read it back.
	granteeKey, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		return err
	}
	// The list is stored encrypted, as bee's API stores it.
	gls := loadsave.New(st.ChunkStore(), st.Cache(), func() pipeline.Interface {
		return builder.NewPipelineBuilder(ctx, st.Cache(), true, redundancy.NONE)
	}, redundancy.DefaultDownloadLevel)
	// Only the encrypted list reference is needed.
	//nolint:dogsled
	_, encryptedList, _, _, err := b.AccessControl.UpdateHandler(ctx, ls, gls, swarm.ZeroAddress, swarm.ZeroAddress, b.AccessControl.Publisher, []*ecdsa.PublicKey{&granteeKey.PublicKey}, nil)
	if err != nil {
		return fmt.Errorf("update grantees: %w", err)
	}
	grantees, err := b.AccessControl.Get(ctx, gls, b.AccessControl.Publisher, encryptedList)
	if err != nil {
		return fmt.Errorf("get grantees: %w", err)
	}
	if len(grantees) != 1 || !grantees[0].Equal(&granteeKey.PublicKey) {
		return fmt.Errorf("grantees %v, want the one added", grantees)
	}
	return nil
}

// TestNodePinning checks that node.Bee.Pinning is the node's own pin store:
// a chunk put in a new collection is pinned under its root, listed, counted
// by the pin check (alone, and among all pins with a second one) and readable through the RPC
// service; unpinning removes it, as bee's pin API needs.
func TestNodePinning(t *testing.T) {
	stopErr := errors.New("stop")
	ch := testingc.GenerateTestRandomChunk()
	var checkErr error
	c, err := cmd.NewCommand(
		cmd.WithHomeDir(homeDir),
		startArgs(t, "0"),
		cmd.WithOutput(io.Discard),
		cmd.WithPostNodeStart(func(ctx context.Context, b *node.Bee, _ *viper.Viper) error {
			checkErr = checkPinning(ctx, b, ch)
			return stopErr
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Execute(); !errors.Is(err, stopErr) {
		t.Fatalf("got error %v, want it to wrap %v", err, stopErr)
	}
	if checkErr != nil {
		t.Fatal(checkErr)
	}
}

func checkPinning(ctx context.Context, b *node.Bee, ch swarm.Chunk) error {
	if b.Pinning == nil {
		return errors.New("node.Pinning not set")
	}
	root := ch.Address()
	// A second pin, so a check of one pin is told from a check of all.
	other := testingc.GenerateTestRandomChunk()
	for _, c := range []swarm.Chunk{ch, other} {
		collection, err := b.Pinning.NewCollection(ctx)
		if err != nil {
			return fmt.Errorf("new collection: %w", err)
		}
		if err := collection.Put(ctx, c); err != nil {
			return fmt.Errorf("put: %w", err)
		}
		if err := collection.Done(c.Address()); err != nil {
			return fmt.Errorf("done: %w", err)
		}
	}
	if has, err := b.Pinning.HasPin(root); err != nil || !has {
		return fmt.Errorf("has pin: %v, %w; want true", has, err)
	}
	pins, err := b.Pinning.Pins()
	if err != nil {
		return fmt.Errorf("pins: %w", err)
	}
	if !slices.ContainsFunc(pins, root.Equal) {
		return fmt.Errorf("root %s not in pins %v", root, pins)
	}
	check := func(of swarm.Address) []storer.PinStat {
		out := make(chan storer.PinStat)
		go b.Pinning.CheckPins(ctx, log.Noop, of, out)
		var stats []storer.PinStat
		for s := range out {
			stats = append(stats, s)
		}
		return stats
	}
	want := storer.PinStat{Ref: root, Total: 1}
	same := func(s storer.PinStat) bool {
		return s.Ref.Equal(want.Ref) && s.Total == want.Total && s.Missing == want.Missing && s.Invalid == want.Invalid
	}
	if got := check(root); len(got) != 1 || !same(got[0]) {
		return fmt.Errorf("check of the pin: %v, want [%v]", got, want)
	}
	if got := check(swarm.ZeroAddress); len(got) != 2 || !slices.ContainsFunc(got, same) {
		return fmt.Errorf("check of all pins: %v, want %v among them", got, want)
	}
	read, err := b.Chunks.Get(ctx, root)
	if err != nil {
		return fmt.Errorf("read back through the chunk service: %w", err)
	}
	if !bytes.Equal(read.Data(), ch.Data()) {
		return errors.New("read back other data")
	}
	if err := b.Pinning.DeletePin(ctx, root); err != nil {
		return fmt.Errorf("delete pin: %w", err)
	}
	if has, err := b.Pinning.HasPin(root); err != nil || has {
		return fmt.Errorf("has pin after delete: %v, %w; want false", has, err)
	}
	return nil
}

// lockedBuffer is a buffer that takes writes from several goroutines.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestNodeOverlay checks that node.Bee.Overlay is the overlay address the
// node uses, as it logs it at start.
func TestNodeOverlay(t *testing.T) {
	stopErr := errors.New("stop")
	var (
		out     lockedBuffer // the node logs from several goroutines
		overlay swarm.Address
	)
	c, err := cmd.NewCommand(
		cmd.WithHomeDir(homeDir),
		startArgs(t, "info"),
		cmd.WithOutput(&out),
		cmd.WithPostNodeStart(func(_ context.Context, b *node.Bee, _ *viper.Viper) error {
			overlay = b.Overlay
			return stopErr
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Execute(); !errors.Is(err, stopErr) {
		t.Fatalf("got error %v, want it to wrap %v", err, stopErr)
	}
	if overlay.IsZero() {
		t.Fatal("node.Overlay not set")
	}
	want := fmt.Sprintf(`"msg"="using overlay address" "address"="%s"`, overlay)
	if !strings.Contains(out.String(), want) {
		t.Fatalf("node.Overlay %s is not the overlay the node logged", overlay)
	}
}

// TestNodeStabilized checks that node.Bee.Stabilized reports the node's
// startup warmup: a node that just started is still in it.
func TestNodeStabilized(t *testing.T) {
	stopErr := errors.New("stop")
	var checkErr error
	c, err := cmd.NewCommand(
		cmd.WithHomeDir(homeDir),
		startArgs(t, "0"),
		cmd.WithOutput(io.Discard),
		cmd.WithPostNodeStart(func(_ context.Context, b *node.Bee, _ *viper.Viper) error {
			switch {
			case b.Stabilized == nil:
				checkErr = errors.New("node.Stabilized not set")
			case b.Stabilized():
				checkErr = errors.New("a node that just started reports it is past its warmup")
			}
			return stopErr
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Execute(); !errors.Is(err, stopErr) {
		t.Fatalf("got error %v, want it to wrap %v", err, stopErr)
	}
	if checkErr != nil {
		t.Fatal(checkErr)
	}
}

// stampOnce stamps a random chunk with st.NewStamper for a new batch, and
// checks that the stamp is signed by st.Owner.
func stampOnce(st *node.Stamping) (*postage.Stamp, error) {
	const depth, bucketDepth = 17, 16
	batchID := testingc.GenerateTestRandomChunk().Address().Bytes()
	issuer := postage.NewStampIssuer("test", "", batchID, big.NewInt(1), depth, bucketDepth, 1, true)
	addr := testingc.GenerateTestRandomChunk().Address()
	stamp, err := st.NewStamper(issuer).Stamp(addr, addr)
	if err != nil {
		return nil, fmt.Errorf("stamp: %w", err)
	}
	if err := stamp.Valid(addr, st.Owner.Bytes(), depth, bucketDepth, true); err != nil {
		return nil, fmt.Errorf("stamp not signed by the node's owner: %w", err)
	}
	return stamp, nil
}

// checkBatchReader checks node.Stamping.Batches on a node without a chain:
// no batches, and a chain state.
func checkBatchReader(b node.BatchReader) error {
	id := testingc.GenerateTestRandomChunk().Address().Bytes()
	exists, err := b.Exists(id)
	if err != nil {
		return fmt.Errorf("exists: %w", err)
	}
	if exists {
		return errors.New("exists: a batch with no chain")
	}
	if _, err := b.Get(id); err == nil {
		return errors.New("get: a batch with no chain")
	}
	n := 0
	if err := b.Iterate(func(*postage.Batch) (bool, error) { n++; return false, nil }); err != nil {
		return fmt.Errorf("iterate: %w", err)
	}
	if n != 0 {
		return fmt.Errorf("iterate: %d batches, want none", n)
	}
	if b.GetChainState() == nil {
		return errors.New("no chain state")
	}
	return nil
}
