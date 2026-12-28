// Copyright 2020 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	chaincfg "github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/node"
	"github.com/ethersphere/bee/v2/pkg/postage/listener"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/transaction/wrapped"
	p2pforge "github.com/ipshipyard/p2p-forge/client"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"
)

const (
	optionNameDataDir                      = "data-dir"
	optionNameCacheCapacity                = "cache-capacity"
	optionNameDBOpenFilesLimit             = "db-open-files-limit"
	optionNameDBBlockCacheCapacity         = "db-block-cache-capacity"
	optionNameDBWriteBufferSize            = "db-write-buffer-size"
	optionNameDBDisableSeeksCompaction     = "db-disable-seeks-compaction"
	optionNamePassword                     = "password"
	optionNamePasswordFile                 = "password-file"
	optionNameAPIAddr                      = "api-addr"
	optionNameChunkSocket                  = "chunk-socket"
	optionNameP2PAddr                      = "p2p-addr"
	optionNameNATAddr                      = "nat-addr"
	optionNameP2PWSEnable                  = "p2p-ws-enable"
	optionNameBootnodes                    = "bootnode"
	optionNameNetworkID                    = "network-id"
	optionWelcomeMessage                   = "welcome-message"
	optionCORSAllowedOrigins               = "cors-allowed-origins"
	optionNameTracingEnabled               = "tracing-enable"
	optionNameTracingEndpoint              = "tracing-endpoint"
	optionNameTracingInsecure              = "tracing-insecure"
	optionNameTracingCAFile                = "tracing-ca-file"
	optionNameTracingProtocol              = "tracing-protocol"
	optionNameTracingSamplingRatio         = "tracing-sampling-ratio"
	optionNameTracingServiceName           = "tracing-service-name"
	optionNameVerbosity                    = "verbosity"
	optionNameLogCaller                    = "log-caller"
	optionNamePaymentThreshold             = "payment-threshold"
	optionNamePaymentTolerance             = "payment-tolerance-percent"
	optionNamePaymentEarly                 = "payment-early-percent"
	optionNameResolverEndpoints            = "resolver-options"
	optionNameBootnodeMode                 = "bootnode-mode"
	optionNameBzzTokenAddress              = "bzz-token-address"
	optionNameSwapFactoryAddress           = "swap-factory-address"
	optionNameSwapInitialDeposit           = "swap-initial-deposit"
	optionNameNodeMode                     = "node-mode"
	optionNameSwapEnable                   = "swap-enable"
	optionNameChequebookEnable             = "chequebook-enable"
	optionNameChequebookVerification       = "chequebook-verification"
	optionNameChequebookMinBalance         = "chequebook-min-balance"
	optionNameFullNode                     = "full-node" // Deprecated: use node-mode instead.
	optionNameBpsBroker                    = "bps-broker"
	optionNameLightNodeLimit               = "light-node-limit"
	optionNamePostageContractAddress       = "postage-stamp-address"
	optionNamePostageContractStartBlock    = "postage-stamp-start-block"
	optionNamePostageSyncBlockRange        = "postage-sync-block-range"
	optionNamePriceOracleAddress           = "price-oracle-address"
	optionNameRedistributionAddress        = "redistribution-address"
	optionNameStakingAddress               = "staking-address"
	optionNameBlockTime                    = "block-time"
	optionNameBlockSyncInterval            = "block-sync-interval"
	optionWarmUpTime                       = "warmup-time"
	optionNameMainNet                      = "mainnet"
	optionNameRetrievalCaching             = "cache-retrieval"
	optionNameResync                       = "resync"
	optionNamePProfBlock                   = "pprof-profile"
	optionNamePProfMutex                   = "pprof-mutex"
	optionNameStaticNodes                  = "static-nodes"
	optionNameAllowPrivateCIDRs            = "allow-private-cidrs"
	optionNameSleepAfter                   = "sleep-after"
	optionNameStorageIncentivesEnable      = "storage-incentives-enable"
	optionNameStateStoreCacheCapacity      = "statestore-cache-capacity"
	optionNameTargetNeighborhood           = "target-neighborhood"
	optionNameNeighborhoodSuggester        = "neighborhood-suggester"
	optionNameWhitelistedWithdrawalAddress = "withdrawal-addresses-whitelist"
	optionNameTransactionDebugMode         = "transaction-debug-mode"
	optionMinimumStorageRadius             = "minimum-storage-radius"
	optionReserveCapacityDoubling          = "reserve-capacity-doubling"
	optionSkipPostageSnapshot              = "skip-postage-snapshot"
	optionPostageSnapshotFile              = "postage-snapshot-file"
	optionNameMinimumGasTipCap             = "minimum-gas-tip-cap"
	optionNameGasLimitFallback             = "gas-limit-fallback"
	optionNameFeeHistoryBlockCount         = "fee-history-block-count"
	optionNameRedistributionFeePriority    = "redistribution-game-fee-priority"
	optionNameTransactionFeePriorityMin    = "transaction-fee-priority-min"
	optionNameTransactionFeePriorityMax    = "transaction-fee-priority-max"
	optionNameP2PWSSEnable                 = "p2p-wss-enable"
	optionP2PWSSAddr                       = "p2p-wss-addr"
	optionNATWSSAddr                       = "nat-wss-addr"
	optionAutoTLSDomain                    = "autotls-domain"
	optionAutoTLSRegistrationEndpoint      = "autotls-registration-endpoint"
	optionAutoTLSCAEndpoint                = "autotls-ca-endpoint"
	optionUseSIMD                          = "use-simd-hashing"

	// blockchain-rpc
	optionNameBlockchainRpcEndpoint    = "blockchain-rpc-endpoint"
	optionNameBlockchainRpcDialTimeout = "blockchain-rpc-dial-timeout"
	optionNameBlockchainRpcTLSTimeout  = "blockchain-rpc-tls-timeout"
	optionNameBlockchainRpcIdleTimeout = "blockchain-rpc-idle-timeout"
	optionNameBlockchainRpcKeepalive   = "blockchain-rpc-keepalive"
	configKeyBlockchainRpcEndpoint     = "blockchain-rpc.endpoint"
	configKeyBlockchainRpcDialTimeout  = "blockchain-rpc.dial-timeout"
	configKeyBlockchainRpcTLSTimeout   = "blockchain-rpc.tls-timeout"
	configKeyBlockchainRpcIdleTimeout  = "blockchain-rpc.idle-timeout"
	configKeyBlockchainRpcKeepalive    = "blockchain-rpc.keepalive"

	// tracing
	configKeyTracingEnabled       = "tracing.enable"
	configKeyTracingEndpoint      = "tracing.endpoint"
	configKeyTracingInsecure      = "tracing.insecure"
	configKeyTracingCAFile        = "tracing.ca-file"
	configKeyTracingProtocol      = "tracing.protocol"
	configKeyTracingSamplingRatio = "tracing.sampling-ratio"
	configKeyTracingServiceName   = "tracing.service-name"
)

var blockchainRpcConfigPairs = []struct{ flat, dotted string }{
	{optionNameBlockchainRpcEndpoint, configKeyBlockchainRpcEndpoint},
	{optionNameBlockchainRpcDialTimeout, configKeyBlockchainRpcDialTimeout},
	{optionNameBlockchainRpcTLSTimeout, configKeyBlockchainRpcTLSTimeout},
	{optionNameBlockchainRpcIdleTimeout, configKeyBlockchainRpcIdleTimeout},
	{optionNameBlockchainRpcKeepalive, configKeyBlockchainRpcKeepalive},
}

var tracingConfigPairs = []struct{ flat, dotted string }{
	{optionNameTracingEnabled, configKeyTracingEnabled},
	{optionNameTracingEndpoint, configKeyTracingEndpoint},
	{optionNameTracingInsecure, configKeyTracingInsecure},
	{optionNameTracingCAFile, configKeyTracingCAFile},
	{optionNameTracingProtocol, configKeyTracingProtocol},
	{optionNameTracingSamplingRatio, configKeyTracingSamplingRatio},
	{optionNameTracingServiceName, configKeyTracingServiceName},
}

// Deprecated tracing options, removed in the OpenTelemetry migration. They are
// kept only as hidden no-op flags so that existing configs do not break node
// startup; their values are ignored (see deprecatedTracingKeys).
//
// Note: tracing-endpoint is intentionally NOT here — it is reused as the active
// OTLP endpoint flag (see optionNameTracingEndpoint). Its meaning changed from a
// Jaeger agent address to an OTLP collector endpoint.
const (
	optionNameTracingHost = "tracing-host"
	optionNameTracingPort = "tracing-port"
)

// deprecatedTracingKeys are the pre-OpenTelemetry tracing options. They are
// registered as hidden no-op flags so stale configs still start the node, but
// their values are ignored; operators should migrate to the tracing-* keys.
var deprecatedTracingKeys = []string{
	optionNameTracingHost,
	optionNameTracingPort,
}

var knownNestedKeys = func() map[string]bool {
	m := make(map[string]bool, len(blockchainRpcConfigPairs)+len(tracingConfigPairs))
	for _, p := range blockchainRpcConfigPairs {
		m[p.dotted] = true
	}
	for _, p := range tracingConfigPairs {
		m[p.dotted] = true
	}
	return m
}()

// nolint:gochecknoinits
func init() {
	cobra.EnableCommandSorting = false
}

type command struct {
	root             *cobra.Command
	config           *viper.Viper
	logger           log.Logger
	passwordReader   passwordReader
	cfgFile          string
	homeDir          string
	isWindowsService bool
	extraCommands    []*cobra.Command
	commandFlags     map[string][]func(*pflag.FlagSet)
	preNodeStart     func(ctx context.Context, cfg *viper.Viper) error
	postNodeStart    func(ctx context.Context, b *node.Bee, cfg *viper.Viper) error
	preNodeShutdown  func() error
	openStamping     node.OpenStampingFunc
	rootName         string
}

type option func(*command)

func newCommand(opts ...option) (c *command, err error) {
	c = &command{
		root: &cobra.Command{
			Use:           "bee",
			Short:         "Ethereum Swarm Bee",
			SilenceErrors: true,
			SilenceUsage:  true,
			PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
				return c.initConfig()
			},
		},
	}

	for _, o := range opts {
		o(c)
	}
	if c.rootName != "" {
		c.root.Use = c.rootName
	}
	if c.passwordReader == nil {
		c.passwordReader = new(stdInPasswordReader)
	}

	// Find home directory.
	if err := c.setHomeDir(); err != nil {
		return nil, err
	}

	c.initGlobalFlags()

	if err := c.initCommandVariables(); err != nil {
		return nil, err
	}

	if err := c.initStartCmd(); err != nil {
		return nil, err
	}

	if err := c.initInitCmd(); err != nil {
		return nil, err
	}

	if err := c.initDeployCmd(); err != nil {
		return nil, err
	}

	c.initVersionCmd()
	c.initDBCmd()
	if err := c.initSplitCmd(); err != nil {
		return nil, err
	}

	if err := c.initConfigurateOptionsCmd(); err != nil {
		return nil, err
	}

	for _, ec := range c.extraCommands {
		c.root.AddCommand(ec)
	}
	for name, registers := range c.commandFlags {
		for _, sub := range c.root.Commands() {
			if sub.Name() != name {
				continue
			}
			for _, register := range registers {
				if err := addCommandFlags(sub, register); err != nil {
					return nil, err
				}
			}
		}
	}

	return c, nil
}

// addCommandFlags adds the flags register defines to cmd, or returns an
// error if one is already defined there (pflag panics on a redefinition).
func addCommandFlags(cmd *cobra.Command, register func(*pflag.FlagSet)) error {
	fs := pflag.NewFlagSet(cmd.Name(), pflag.ContinueOnError)
	register(fs)
	var err error
	fs.VisitAll(func(f *pflag.Flag) {
		if err != nil {
			return
		}
		for _, defined := range []*pflag.FlagSet{cmd.Flags(), cmd.InheritedFlags()} {
			if defined.Lookup(f.Name) != nil {
				err = fmt.Errorf("command %s: flag --%s is already defined", cmd.Name(), f.Name)
				return
			}
			if f.Shorthand != "" && defined.ShorthandLookup(f.Shorthand) != nil {
				err = fmt.Errorf("command %s: flag -%s (--%s) is already defined", cmd.Name(), f.Shorthand, f.Name)
				return
			}
		}
	})
	if err != nil {
		return err
	}
	cmd.Flags().AddFlagSet(fs)
	return nil
}

func (c *command) Execute() (err error) {
	return c.root.Execute()
}

// Execute parses command line arguments and runs appropriate functions.
func Execute() (err error) {
	c, err := newCommand()
	if err != nil {
		return err
	}
	return c.Execute()
}

func (c *command) initGlobalFlags() {
	globalFlags := c.root.PersistentFlags()
	globalFlags.StringVar(&c.cfgFile, "config", "", "config file (default is $HOME/.bee.yaml)")
}

func (c *command) initCommandVariables() error {
	isWindowsService, err := isWindowsService()
	if err != nil {
		return fmt.Errorf("failed to determine if we are running in service: %w", err)
	}

	c.isWindowsService = isWindowsService

	return nil
}

func (c *command) initConfig() (err error) {
	config := viper.New()
	configName := ".bee"
	if c.cfgFile != "" {
		// Use config file from the flag.
		config.SetConfigFile(c.cfgFile)
	} else {
		// Search config in home directory with name ".bee" (without extension).
		config.AddConfigPath(c.homeDir)
		config.SetConfigName(configName)
	}

	// Environment
	config.SetEnvPrefix("bee")
	config.AutomaticEnv() // read in environment variables that match
	config.SetEnvKeyReplacer(strings.NewReplacer("-", "_", ".", "_"))

	if c.homeDir != "" && c.cfgFile == "" {
		c.cfgFile = filepath.Join(c.homeDir, configName+".yaml")
	}

	// If a config file is found, read it in.
	if err := config.ReadInConfig(); err != nil {
		if _, ok := errors.AsType[viper.ConfigFileNotFoundError](err); !ok {
			return err
		}
	}
	c.config = config
	return nil
}

func (c *command) setHomeDir() (err error) {
	if c.homeDir != "" {
		return
	}
	dir, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	c.homeDir = dir
	return nil
}

func (c *command) setAllFlags(cmd *cobra.Command) {
	cmd.Flags().String(optionNameDataDir, filepath.Join(c.homeDir, ".bee"), "data directory")
	cmd.Flags().Uint64(optionNameCacheCapacity, 1_000_000, fmt.Sprintf("cache capacity in chunks, multiply by %d to get approximate capacity in bytes", swarm.ChunkSize))
	cmd.Flags().Uint64(optionNameDBOpenFilesLimit, 200, "number of open files allowed by database")
	cmd.Flags().Uint64(optionNameDBBlockCacheCapacity, 32*1024*1024, "size of block cache of the database in bytes")
	cmd.Flags().Uint64(optionNameDBWriteBufferSize, 32*1024*1024, "size of the database write buffer in bytes")
	cmd.Flags().Bool(optionNameDBDisableSeeksCompaction, true, "disables db compactions triggered by seeks")
	cmd.Flags().String(optionNamePassword, "", "password for decrypting keys")
	cmd.Flags().String(optionNamePasswordFile, "", "path to a file that contains password for decrypting keys")
	cmd.Flags().String(optionNameAPIAddr, "127.0.0.1:1633", "HTTP API listen address")
	cmd.Flags().String(optionNameChunkSocket, "", "unix socket for the SWIP-89 chunk RPC (Get/Put); empty disables it")
	cmd.Flags().String(optionNameP2PAddr, ":1634", "P2P listen address")
	cmd.Flags().String(optionNameNATAddr, "", "NAT exposed address")
	cmd.Flags().Bool(optionNameP2PWSEnable, false, "enable P2P WebSocket transport")
	cmd.Flags().StringSlice(optionNameBootnodes, []string{"/dnsaddr/mainnet.ethswarm.org"}, "initial nodes to connect to")
	cmd.Flags().Uint64(optionNameNetworkID, chaincfg.Mainnet.NetworkID, "ID of the Swarm network")
	cmd.Flags().StringSlice(optionCORSAllowedOrigins, []string{}, "origins with CORS headers enabled")
	cmd.Flags().Bool(optionNameTracingEnabled, false, "enable tracing")
	cmd.Flags().String(optionNameTracingEndpoint, "127.0.0.1:4318", "OTLP collector endpoint to send tracing data (host:port); default port is 4318 for http, 4317 for grpc")
	cmd.Flags().Bool(optionNameTracingInsecure, false, "disable TLS for the OTLP exporter (useful for a local collector); when false, set --tracing-ca-file to verify the collector certificate against a private CA")
	cmd.Flags().String(optionNameTracingCAFile, "", "path to a PEM-encoded CA bundle used to verify the OTLP collector certificate; ignored when --tracing-insecure=true")
	cmd.Flags().String(optionNameTracingProtocol, "http", "OTLP exporter transport: http or grpc")
	cmd.Flags().Float64(optionNameTracingSamplingRatio, 1.0, "head-based sampling ratio in [0,1]; 0 samples nothing, 1 samples everything")
	cmd.Flags().String(optionNameTracingServiceName, "bee", "service name identifier for tracing")
	// Deprecated, no-op tracing flags kept for backward compatibility so that
	// existing configs do not break node startup. Their values are ignored.
	for _, name := range deprecatedTracingKeys {
		cmd.Flags().String(name, "", "deprecated and ignored; use the tracing-* options")
		_ = cmd.Flags().MarkDeprecated(name, "no longer used after the OpenTelemetry migration; use the tracing-* options")
	}
	cmd.Flags().String(optionNameVerbosity, "info", "log verbosity level 0=silent, 1=error, 2=warn, 3=info, 4=debug, 5=trace")
	cmd.Flags().Bool(optionNameLogCaller, false, "add caller file:line to log lines (development only)")
	cmd.Flags().String(optionWelcomeMessage, "", "send a welcome message string during handshakes")
	cmd.Flags().String(optionNamePaymentThreshold, "13500000", "threshold in BZZ where you expect to get paid from your peers")
	cmd.Flags().Int64(optionNamePaymentTolerance, 25, "excess debt above payment threshold in percentages where you disconnect from your peer")
	cmd.Flags().Int64(optionNamePaymentEarly, 50, "percentage below the peers payment threshold when we initiate settlement")
	cmd.Flags().StringSlice(optionNameResolverEndpoints, []string{}, "ENS compatible API endpoint for a TLD and with Universal Resolver address, can be repeated, format [tld:][contract-addr@]url. Default contract is the ENS Universal Resolver, not the registry")
	cmd.Flags().Bool(optionNameBootnodeMode, false, "cause the node to always accept incoming connections (deprecated: use --node-mode=bootnode)")
	_ = cmd.Flags().MarkDeprecated(optionNameBootnodeMode, "use --node-mode=bootnode instead")
	cmd.Flags().String(optionNameBlockchainRpcEndpoint, "", "rpc blockchain endpoint")
	cmd.Flags().Duration(optionNameBlockchainRpcDialTimeout, 30*time.Second, "blockchain rpc TCP dial timeout")
	cmd.Flags().Duration(optionNameBlockchainRpcTLSTimeout, 10*time.Second, "blockchain rpc TLS handshake timeout")
	cmd.Flags().Duration(optionNameBlockchainRpcIdleTimeout, 90*time.Second, "blockchain rpc idle connection timeout")
	cmd.Flags().Duration(optionNameBlockchainRpcKeepalive, 30*time.Second, "blockchain rpc TCP keepalive interval")
	cmd.Flags().String(optionNameSwapFactoryAddress, "", "swap factory addresses")
	cmd.Flags().String(optionNameBzzTokenAddress, "", "bzz token contract address")
	cmd.Flags().String(optionNameSwapInitialDeposit, "0", "initial deposit if deploying a new chequebook")
	cmd.Flags().String(optionNameNodeMode, "", "node operational mode: full, light, ultra-light, or bootnode (unset: inferred from deprecated full-node, bootnode-mode and blockchain-rpc-endpoint)")
	cmd.Flags().Bool(optionNameSwapEnable, false, "enable swap")
	cmd.Flags().Bool(optionNameChequebookEnable, true, "enable chequebook")
	cmd.Flags().Bool(optionNameChequebookVerification, false, "reject full-node hive/handshake records that carry no chequebook address")
	cmd.Flags().String(optionNameChequebookMinBalance, "110000000000000000", "minimum chequebook token balance required for verification, in token small units (default 11 BZZ)")
	cmd.Flags().Bool(optionNameFullNode, false, "cause the node to start in full mode (deprecated: use --node-mode=full)")
	_ = cmd.Flags().MarkDeprecated(optionNameFullNode, "use --node-mode=full instead")
	cmd.Flags().Bool(optionNameBpsBroker, false, "enable the bps broker (requires full node)")
	cmd.Flags().Int(optionNameLightNodeLimit, 100, "light node limit")
	cmd.Flags().String(optionNamePostageContractAddress, "", "postage stamp contract address")
	cmd.Flags().Uint64(optionNamePostageContractStartBlock, 0, "postage stamp contract start block number")
	cmd.Flags().Uint64(optionNamePostageSyncBlockRange, listener.DefaultBlockPage, "maximum number of blocks per eth_getLogs request when syncing postage contract events")
	cmd.Flags().String(optionNamePriceOracleAddress, "", "price oracle contract address")
	cmd.Flags().String(optionNameRedistributionAddress, "", "redistribution contract address")
	cmd.Flags().String(optionNameStakingAddress, "", "staking contract address")
	cmd.Flags().Uint64(optionNameBlockTime, 5, "chain block time")
	cmd.Flags().Uint64(optionNameBlockSyncInterval, 10, "block number cache sync interval in blocks")
	cmd.Flags().Uint64(optionNameFeeHistoryBlockCount, wrapped.DefaultFeeHistoryBlockCount, fmt.Sprintf("eth_feeHistory block count for fee hints; values above %d are capped", wrapped.MaxFeeHistoryBlockCount))
	cmd.Flags().Duration(optionWarmUpTime, time.Minute*5, "maximum node warmup duration; proceeds when stable or after this time")
	cmd.Flags().Bool(optionNameMainNet, true, "triggers connect to main net bootnodes.")
	cmd.Flags().Bool(optionNameRetrievalCaching, true, "enable forwarded content caching")
	cmd.Flags().Bool(optionNameResync, false, "forces the node to resync postage contract data")
	cmd.Flags().Bool(optionNamePProfBlock, false, "enable pprof block profile")
	cmd.Flags().Bool(optionNamePProfMutex, false, "enable pprof mutex profile")
	cmd.Flags().StringSlice(optionNameStaticNodes, []string{}, "protect nodes from getting kicked out on bootnode")
	cmd.Flags().Bool(optionNameAllowPrivateCIDRs, false, "allow to advertise private CIDRs to the public network and to dial peers at private addresses, including DNS names that resolve to them")
	cmd.Flags().Bool(optionNameStorageIncentivesEnable, true, "enable storage incentives feature")
	cmd.Flags().Uint64(optionNameStateStoreCacheCapacity, 100_000, "lru memory caching capacity in number of statestore entries")
	cmd.Flags().String(optionNameTargetNeighborhood, "", "neighborhood to target in binary format (ex: 111111001) for mining the initial overlay")
	cmd.Flags().String(optionNameNeighborhoodSuggester, "https://api.swarmscan.io/v1/network/neighborhoods/suggestion", "suggester for target neighborhood")
	cmd.Flags().StringSlice(optionNameWhitelistedWithdrawalAddress, []string{}, "withdrawal target addresses")
	cmd.Flags().Bool(optionNameTransactionDebugMode, false, "skips the gas estimate step for contract transactions")
	cmd.Flags().Uint(optionMinimumStorageRadius, 0, "minimum radius storage threshold")
	cmd.Flags().Int(optionReserveCapacityDoubling, 0, "reserve capacity doubling")
	cmd.Flags().Bool(optionSkipPostageSnapshot, false, "skip postage snapshot")
	cmd.Flags().String(optionPostageSnapshotFile, "", "path to a postage batch snapshot (NDJSON, optionally gzip-compressed); overrides the embedded snapshot")
	cmd.Flags().Uint64(optionNameMinimumGasTipCap, 0, "minimum gas tip cap in wei for transactions, 0 means use suggested gas tip cap")
	cmd.Flags().Uint64(optionNameGasLimitFallback, 900_000, "gas limit fallback when estimation fails for contract transactions")
	cmd.Flags().String(optionNameRedistributionFeePriority, "", "fee priority for redistribution game transactions (low, market, aggressive); empty keeps the default tip suggestion")
	cmd.Flags().String(optionNameTransactionFeePriorityMin, "low", "minimum Fee-Priority header on API requests (low, market, aggressive); does not apply to redistribution")
	cmd.Flags().String(optionNameTransactionFeePriorityMax, "aggressive", "maximum Fee-Priority header on API requests (low, market, aggressive); does not apply to redistribution")
	cmd.Flags().Bool(optionNameP2PWSSEnable, false, "Enable Secure WebSocket P2P connections")
	cmd.Flags().String(optionP2PWSSAddr, ":1635", "p2p wss address")
	cmd.Flags().String(optionNATWSSAddr, "", "WSS NAT exposed address")
	cmd.Flags().String(optionAutoTLSDomain, p2pforge.DefaultForgeDomain, "autotls domain")
	cmd.Flags().String(optionAutoTLSRegistrationEndpoint, p2pforge.DefaultForgeEndpoint, "autotls registration endpoint")
	cmd.Flags().String(optionAutoTLSCAEndpoint, p2pforge.DefaultCAEndpoint, "autotls certificate authority endpoint")
	cmd.Flags().Bool(optionUseSIMD, false, "use SIMD BMT hasher (available only on linux amd64 platforms)")
}

// preRun must be called from every command's PreRunE, after which c.logger is
// ready for use in RunE. It binds CLI flags to viper and initialises the logger.
func (c *command) preRun(cmd *cobra.Command) error {
	if err := c.config.BindPFlags(cmd.Flags()); err != nil {
		return err
	}
	return c.initLogger(cmd)
}

func (c *command) initLogger(cmd *cobra.Command) error {
	v := strings.ToLower(c.config.GetString(optionNameVerbosity))
	var opts []log.Option
	if c.config.GetBool(optionNameLogCaller) {
		opts = append(opts, log.WithCaller(log.CategoryAll))
	}
	logger, err := newLogger(cmd, v, opts...)
	if err != nil {
		return fmt.Errorf("new logger: %w", err)
	}
	if c.isWindowsService {
		logger, err = createWindowsEventLogger(serviceName, logger)
		if err != nil {
			return fmt.Errorf("new windows logger: %w", err)
		}
	}
	c.logger = logger
	return nil
}

// bindBlockchainRpcConfig supports both flat (blockchain-rpc-endpoint) and
// nested (blockchain-rpc.endpoint) YAML forms, with nested taking precedence.
func (c *command) bindBlockchainRpcConfig(cmd *cobra.Command) {
	c.bindNestedConfig(cmd, blockchainRpcConfigPairs)
}

// bindTracingConfig supports both flat (tracing-endpoint) and nested
// (tracing.endpoint) YAML forms, with nested taking precedence.
func (c *command) bindTracingConfig(cmd *cobra.Command) {
	c.bindNestedConfig(cmd, tracingConfigPairs)
}

// warnDeprecatedTracingKeys logs a warning for each pre-OpenTelemetry tracing
// key found in the config file. The keys are accepted to keep stale configs
// bootable, but their values are ignored. Keys passed on the command line are
// already handled by cobra's deprecation notice.
func (c *command) warnDeprecatedTracingKeys() {
	for _, key := range deprecatedTracingKeys {
		if c.config.InConfig(key) {
			c.logger.Warning("deprecated tracing config key is ignored; use the tracing-* options", "key", key)
		}
	}
}

// warnTracingTLSWithoutCA warns when tracing runs over TLS without an explicit
// CA bundle, in which case the OTLP exporter falls back to the system root CAs.
func (c *command) warnTracingTLSWithoutCA() {
	if c.config.GetBool(configKeyTracingEnabled) &&
		!c.config.GetBool(configKeyTracingInsecure) &&
		c.config.GetString(configKeyTracingCAFile) == "" {
		c.logger.Warning("tracing: TLS is enabled but no CA bundle is configured; the OTLP exporter will rely on the system root CAs. Provide --tracing-ca-file, set --tracing-insecure=true for a plaintext local collector, or disable tracing.")
	}
}

func (c *command) bindNestedConfig(cmd *cobra.Command, pairs []struct{ flat, dotted string }) {
	for _, p := range pairs {
		nested := c.config.Get(p.dotted)
		conflict := c.config.InConfig(p.flat) && c.config.IsSet(p.dotted)
		_ = c.config.BindPFlag(p.dotted, cmd.Flags().Lookup(p.flat))
		c.config.RegisterAlias(p.flat, p.dotted)
		if conflict {
			c.logger.Warning("config key conflict: nested form takes precedence", "ignored", p.flat, "used", p.dotted)
			c.config.Set(p.dotted, nested)
		}
	}
}

func newLogger(cmd *cobra.Command, verbosity string, opts ...log.Option) (log.Logger, error) {
	var (
		sink   = cmd.OutOrStdout()
		vLevel = log.VerbosityNone
	)

	switch verbosity {
	case "0", "silent":
		sink = io.Discard
	case "1", "error":
		vLevel = log.VerbosityError
	case "2", "warn":
		vLevel = log.VerbosityWarning
	case "3", "info":
		vLevel = log.VerbosityInfo
	case "4", "debug":
		vLevel = log.VerbosityDebug
	case "5", "trace":
		vLevel = log.VerbosityDebug + 1 // For backwards compatibility, just enable v1 debugging as trace.
	default:
		return nil, fmt.Errorf("unknown verbosity level %q", verbosity)
	}

	log.ModifyDefaults(append([]log.Option{
		log.WithTimestamp(),
		log.WithLogMetrics(),
	}, opts...)...)

	return log.NewLogger(
		node.LoggerName,
		log.WithSink(sink),
		log.WithVerbosity(vLevel),
	).Register(), nil
}

func (c *command) CheckUnknownParams(cmd *cobra.Command, args []string) error {
	if err := c.initConfig(); err != nil {
		return err
	}
	var unknownParams []string
	for _, v := range c.config.AllKeys() {
		if cmd.Flags().Lookup(v) != nil {
			continue
		}
		// Only accept the dotted→hyphenated form for explicitly registered
		// nested config keys.
		if knownNestedKeys[v] && cmd.Flags().Lookup(strings.ReplaceAll(v, ".", "-")) != nil {
			continue
		}
		unknownParams = append(unknownParams, v)
	}

	if len(unknownParams) > 0 {
		return fmt.Errorf("unknown parameters:\n\t%v", strings.Join(unknownParams, "\n\t"))
	}

	return nil
}

// Command is the exported alias of the internal command type, allowing
// external programs to embed and extend the bee CLI.
type Command = command

// Option configures a Command during construction.
type Option = option

// PasswordReader reads a password (exported for embedders/tests).
type PasswordReader = passwordReader

// NewCommand builds the bee command tree with the given options.
func NewCommand(opts ...Option) (*Command, error) {
	return newCommand(opts...)
}

// Root returns the root cobra command (for inspection/embedding).
func (c *command) Root() *cobra.Command {
	return c.root
}

// WithExtraCommands mounts additional top-level commands onto the root.
func WithExtraCommands(cmds ...*cobra.Command) Option {
	return func(c *command) {
		c.extraCommands = append(c.extraCommands, cmds...)
	}
}

// WithCommandFlags registers extra flags onto an existing command (e.g.
// "start"). Multiple registrations for the same command compose (all are applied).
// The flags become Viper-bound and pass the unknown-params guard. A flag the
// command already has, its own or inherited, makes NewCommand return an error.
// Only top-level commands are matched by name; if commandName matches no
// top-level command the registration is silently ignored.
func WithCommandFlags(commandName string, register func(*pflag.FlagSet)) Option {
	return func(c *command) {
		if c.commandFlags == nil {
			c.commandFlags = make(map[string][]func(*pflag.FlagSet))
		}
		c.commandFlags[commandName] = append(c.commandFlags[commandName], register)
	}
}

// WithPreNodeStart registers a hook fired before the node is built, with
// the node's context, which is canceled on shutdown, and the resolved
// config. Use it for work that must run while the node starts, which can
// take long (funding the chequebook, syncing postage): for example an API
// that forwards to bee's, which answers from the start.
//
// The hook must return promptly: launch long-running work in a background
// goroutine bound to ctx. An error stops the start before the node is built.
// The pre-node-shutdown hook doesn't run for a node that was never built, so
// work the hook started must also stop when ctx ends.
func WithPreNodeStart(fn func(ctx context.Context, cfg *viper.Viper) error) Option {
	return func(c *command) {
		c.preNodeStart = fn
	}
}

// WithPostNodeStart registers a hook fired once the node is built and
// running, with the live node handle and resolved config.
//
// The hook is called synchronously on the node's main start path, so it must
// return promptly: launch any long-running work (e.g. serving an API) in a
// background goroutine bound to ctx, which is canceled on shutdown. A hook
// that blocks would stall the node's shutdown-wait loop.
func WithPostNodeStart(fn func(ctx context.Context, b *node.Bee, cfg *viper.Viper) error) Option {
	return func(c *command) {
		c.postNodeStart = fn
	}
}

// WithPreNodeShutdown registers a hook fired when a started node is stopped,
// before the node shuts down. Use it to stop work that uses the node, such as
// an API serving requests with the node's stamping state, while the node is
// still whole: the node closes that state during its shutdown. The hook runs
// even if the post-node-start hook failed. It may block until that work has
// stopped; a second interrupt signal ends the wait, as for the node's own
// shutdown. An error is logged and the node shuts down anyway.
func WithPreNodeShutdown(fn func() error) Option {
	return func(c *command) {
		c.preNodeShutdown = fn
	}
}

// WithOpenStamping makes the start command open the node's stamping state
// with fn instead of bee's own node.OpenStamping (see node.OpenStampingFunc).
func WithOpenStamping(fn node.OpenStampingFunc) Option {
	return func(c *command) {
		c.openStamping = fn
	}
}

// WithRootName overrides the root command name (default "bee").
func WithRootName(name string) Option {
	return func(c *command) {
		c.rootName = name
	}
}

// WithCfgFile sets the config file path.
func WithCfgFile(f string) Option { return func(c *command) { c.cfgFile = f } }

// WithHomeDir sets the home directory.
func WithHomeDir(dir string) Option { return func(c *command) { c.homeDir = dir } }

// WithArgs sets the command-line arguments.
func WithArgs(a ...string) Option { return func(c *command) { c.root.SetArgs(a) } }

// WithInput sets the input reader.
func WithInput(r io.Reader) Option { return func(c *command) { c.root.SetIn(r) } }

// WithOutput sets the output writer.
func WithOutput(w io.Writer) Option { return func(c *command) { c.root.SetOut(w) } }

// WithErrorOutput sets the error output writer.
func WithErrorOutput(w io.Writer) Option { return func(c *command) { c.root.SetErr(w) } }

// WithPasswordReader sets the password reader.
func WithPasswordReader(r PasswordReader) Option { return func(c *command) { c.passwordReader = r } }
