// Copyright 2020 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package node defines the concept of a Bee node
// by bootstrapping and injecting all necessary
// dependencies.
package node

import (
	"context"
	"crypto/ecdsa"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	stdlog "log"
	"math/big"
	"net"
	"net/http"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	bee "github.com/ethersphere/bee/v2"
	"github.com/ethersphere/bee/v2/pkg/accesscontrol"
	"github.com/ethersphere/bee/v2/pkg/accounting"
	"github.com/ethersphere/bee/v2/pkg/addressbook"
	"github.com/ethersphere/bee/v2/pkg/api"
	"github.com/ethersphere/bee/v2/pkg/bps"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/contractversion"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/feeds/factory"
	"github.com/ethersphere/bee/v2/pkg/gsoc"
	"github.com/ethersphere/bee/v2/pkg/hive"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/metrics"
	"github.com/ethersphere/bee/v2/pkg/p2p"
	"github.com/ethersphere/bee/v2/pkg/p2p/libp2p"
	"github.com/ethersphere/bee/v2/pkg/pingpong"
	"github.com/ethersphere/bee/v2/pkg/postage"
	"github.com/ethersphere/bee/v2/pkg/postage/batchservice"
	"github.com/ethersphere/bee/v2/pkg/postage/batchstore"
	"github.com/ethersphere/bee/v2/pkg/postage/listener"
	"github.com/ethersphere/bee/v2/pkg/postage/postagecontract"
	"github.com/ethersphere/bee/v2/pkg/postage/snapshot"
	"github.com/ethersphere/bee/v2/pkg/postage/snapshot/archive"
	"github.com/ethersphere/bee/v2/pkg/pricer"
	"github.com/ethersphere/bee/v2/pkg/pricing"
	"github.com/ethersphere/bee/v2/pkg/pss"
	"github.com/ethersphere/bee/v2/pkg/puller"
	"github.com/ethersphere/bee/v2/pkg/pullsync"
	"github.com/ethersphere/bee/v2/pkg/pusher"
	"github.com/ethersphere/bee/v2/pkg/pushsync"
	"github.com/ethersphere/bee/v2/pkg/resolver/multiresolver"
	"github.com/ethersphere/bee/v2/pkg/retrieval"
	"github.com/ethersphere/bee/v2/pkg/salud"
	"github.com/ethersphere/bee/v2/pkg/settlement/pseudosettle"
	"github.com/ethersphere/bee/v2/pkg/settlement/swap"
	"github.com/ethersphere/bee/v2/pkg/settlement/swap/chequebook"
	"github.com/ethersphere/bee/v2/pkg/settlement/swap/erc20"
	"github.com/ethersphere/bee/v2/pkg/settlement/swap/priceoracle"
	"github.com/ethersphere/bee/v2/pkg/stabilization"
	"github.com/ethersphere/bee/v2/pkg/status"
	"github.com/ethersphere/bee/v2/pkg/steward"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/storageincentives"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/staking"
	"github.com/ethersphere/bee/v2/pkg/storer"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/topology"
	"github.com/ethersphere/bee/v2/pkg/topology/kademlia"
	"github.com/ethersphere/bee/v2/pkg/topology/lightnode"
	"github.com/ethersphere/bee/v2/pkg/tracing"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	"github.com/ethersphere/bee/v2/pkg/util/abiutil"
	"github.com/ethersphere/bee/v2/pkg/util/ioutil"
	"github.com/ethersphere/bee/v2/pkg/util/nbhdutil"
	"github.com/ethersphere/bee/v2/pkg/util/syncutil"
	"github.com/hashicorp/go-multierror"
	ma "github.com/multiformats/go-multiaddr"
	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/crypto/sha3"
	"golang.org/x/net/idna"
	"golang.org/x/sync/errgroup"
)

// LoggerName is the tree path name of the logger for this package.
const LoggerName = "node"

type Bee struct {
	// Overlay is the node's overlay address, for embedding programs that
	// need to know a receipt is the node's own. It is set once NewBee
	// returns.
	Overlay swarm.Address
	// Stabilized reports whether the node is past its startup warmup: until
	// then the pusher holds pushes back and push sync refuses them, as
	// bee's PSS send does. It is set once NewBee returns.
	Stabilized func() bool
	// Chunks is the node's in-process service for embedding programs.
	// It is set once NewBee returns.
	Chunks Chunks
	// Stamping is the node's stamping state for embedding programs that
	// stamp chunks themselves. It is set once NewBee returns.
	Stamping *Stamping
	// Uploads is the node's upload store and tags, for embedding programs
	// that serve deferred and pinned uploads. It is set once NewBee returns.
	Uploads Uploads
	// Pinning is the node's pin store, for embedding programs that serve
	// the pin API. It is set once NewBee returns.
	Pinning Pinning
	// Cache puts chunks in the node's cache, for embedding programs that
	// read content as bee's API does: redundancy recovery stores the chunks
	// it rebuilds there, so a later read finds them instead of recovering
	// them again. It is set once NewBee returns.
	Cache storage.Putter
	// Stewardship is the node's network retrievability check, for embedding
	// programs that serve GET /stewardship. It is set once NewBee returns.
	Stewardship Stewardship
	// AccessControl is the node's access control (ACT), for embedding
	// programs that serve ACT uploads and downloads. It is set once NewBee
	// returns.
	AccessControl *AccessControl

	logger                   log.Logger
	p2pService               io.Closer
	p2pHalter                p2p.Halter
	ctxCancel                context.CancelFunc
	apiCloser                io.Closer
	apiServer                *http.Server
	apiServiceCloser         io.Closer
	chunkRPCStop             func() // stops the chunk RPC; nil when none is served
	resolverCloser           io.Closer
	errorLogWriter           io.Writer
	tracerCloser             io.Closer
	stateStoreCloser         io.Closer
	stamperStoreCloser       io.Closer
	localstoreCloser         io.Closer
	topologyCloser           io.Closer
	topologyHalter           topology.Halter
	pusherCloser             io.Closer
	pullerCloser             io.Closer
	accountingCloser         io.Closer
	pullSyncCloser           io.Closer
	pssCloser                io.Closer
	gsocCloser               io.Closer
	bpsCloser                io.Closer
	transactionMonitorCloser io.Closer
	transactionCloser        io.Closer
	listenerCloser           io.Closer
	postageServiceCloser     io.Closer
	priceOracleCloser        io.Closer
	hiveCloser               io.Closer
	saludCloser              io.Closer
	storageIncetivesCloser   io.Closer
	pushSyncCloser           io.Closer
	retrievalCloser          io.Closer
	stabilizationDetector    io.Closer
	shutdownInProgress       bool
	shutdownMutex            sync.Mutex
	syncingStopped           *syncutil.Signaler
	accesscontrolCloser      io.Closer
	ethClientCloser          func()
}

// NodeMode represents the operational mode of a Bee node as configured by the operator.
type NodeMode string

const (
	FullMode       NodeMode = "full"
	LightMode      NodeMode = "light"
	UltraLightMode NodeMode = "ultra-light"
)

func (m NodeMode) IsValid() bool {
	switch m {
	case FullMode, LightMode, UltraLightMode:
		return true
	}
	return false
}

type Options struct {
	// OpenStamping opens the node's stamping state; nil means OpenStamping.
	OpenStamping                  OpenStampingFunc
	Addr                          string
	AllowPrivateCIDRs             bool
	APIAddr                       string
	EnableWSS                     bool
	WSSAddr                       string
	AutoTLSStorageDir             string
	BlockchainRpcEndpoint         string
	BlockchainRpcDialTimeout      time.Duration
	BlockchainRpcTLSTimeout       time.Duration
	BlockchainRpcIdleTimeout      time.Duration
	BlockchainRpcKeepalive        time.Duration
	BzzTokenAddress               common.Address
	BlockProfile                  bool
	BlockTime                     time.Duration
	BlockSyncInterval             uint64
	FeeHistoryBlockCount          uint64
	RedistributionGameFeePriority string
	TransactionFeePriorityMin     string
	TransactionFeePriorityMax     string
	BootnodeMode                  bool
	Bootnodes                     []string
	CacheCapacity                 uint64
	AutoTLSCAEndpoint             string
	ChainID                       int64
	ChequebookEnable              bool
	ChequebookVerification        bool
	ChequebookMinBalance          string
	CORSAllowedOrigins            []string
	DataDir                       string
	DBBlockCacheCapacity          uint64
	DBDisableSeeksCompaction      bool
	DBOpenFilesLimit              uint64
	DBWriteBufferSize             uint64
	EnableStorageIncentives       bool
	EnableWS                      bool
	AutoTLSDomain                 string
	AutoTLSRegistrationEndpoint   string
	NodeMode                      NodeMode
	BpsBroker                     bool
	LightNodeLimit                int
	GasLimitFallback              uint64
	Logger                        log.Logger
	MinimumGasTipCap              uint64
	MinimumStorageRadius          uint
	MutexProfile                  bool
	NATAddr                       string
	NATWSSAddr                    string
	NeighborhoodSuggester         string
	PaymentEarly                  int64
	PaymentThreshold              string
	PaymentTolerance              int64
	PostageContractAddress        string
	PostageContractStartBlock     uint64
	PostageSnapshotFile           string
	PostageSyncBlockRange         uint64
	PriceOracleAddress            string
	RedistributionContractAddress string
	ReserveCapacityDoubling       int
	ResolverConnectionCfgs        []multiresolver.ConnectionConfig
	Resync                        bool
	RetrievalCaching              bool
	SkipPostageSnapshot           bool
	StakingContractAddress        string
	StatestoreCacheCapacity       uint64
	StaticNodes                   []swarm.Address
	SwapEnable                    bool
	SwapFactoryAddress            string
	SwapInitialDeposit            string
	TargetNeighborhood            string
	TracingEnabled                bool
	TracingEndpoint               string
	TracingInsecure               bool
	TracingCAFile                 string
	TracingProtocol               string
	TracingSamplingRatio          float64
	TracingServiceName            string
	TrxDebugMode                  bool
	WarmupTime                    time.Duration
	WelcomeMessage                string
	WhitelistedWithdrawalAddress  []string
	// ChunkSocket is the unix socket the chunk RPC (Get/Put) listens on;
	// empty serves none.
	ChunkSocket string
	// ServeChunks starts the chunk RPC on ChunkSocket over the node's chunk
	// service and returns the function that stops it. It is set by the
	// command, since the package that serves it imports this one.
	ServeChunks func(chunks Chunks, socket string) (stop func(), err error)
}

const (
	refreshRate                   = int64(4_500_000)          // accounting units refreshed per second
	lightFactor                   = 10                        // downscale payment thresholds and their change rate, and refresh rates by this for light nodes
	lightRefreshRate              = refreshRate / lightFactor // refresh rate used by / for light nodes
	basePrice                     = 10_000                    // minimal price for retrieval and pushsync requests of maximum proximity
	postageSyncingStallingTimeout = 10 * time.Minute          //
	postageSyncingBackoffTimeout  = 5 * time.Second           //
	startupBlockHeightChecks      = 3                         // number of probes at startup before declaring stored chainstate ahead of backend
	startupBlockHeightBackoff     = 5 * time.Second           // wait between startup block-height probes
	minPaymentThreshold           = 2 * refreshRate           // minimal accepted payment threshold of full nodes
	maxPaymentThreshold           = 24 * refreshRate          // maximal accepted payment threshold of full nodes
	mainnetNetworkID              = uint64(1)                 //
	reserveWakeUpDuration         = 15 * time.Minute          // time to wait before waking up reserveWorker; must exceed puller.DefaultHistRateWindow
	reserveMinEvictCount          = 1_000
	cacheMinEvictCount            = 10_000
	maxAllowedDoubling            = 1
)

// tracingEnvironment maps a network id to the deployment.environment trace
// attribute. Unknown ids are reported as "private".
func tracingEnvironment(networkID uint64) string {
	switch networkID {
	case config.Mainnet.NetworkID:
		return "mainnet"
	case config.Testnet.NetworkID:
		return "testnet"
	default:
		return "private"
	}
}

func NewBee(
	ctx context.Context,
	addr string,
	publicKey *ecdsa.PublicKey,
	signer crypto.Signer,
	networkID uint64,
	logger log.Logger,
	libp2pPrivateKey,
	pssPrivateKey *ecdsa.PrivateKey,
	session accesscontrol.Session,
	o *Options,
) (b *Bee, err error) {
	// start time for node warmup duration measurement
	warmupStartTime := time.Now()
	var pullSyncStartTime time.Time

	nodeMetrics := newMetrics()

	if err := validatePublicAddress(o.NATAddr); err != nil {
		return nil, fmt.Errorf("invalid NAT address %s: %w", o.NATAddr, err)
	}

	if err := validatePublicAddress(o.NATWSSAddr); err != nil {
		return nil, fmt.Errorf("invalid NAT WSS address %s: %w", o.NATWSSAddr, err)
	}

	ctx, ctxCancel := context.WithCancel(ctx)
	defer func() {
		// if there's been an error on this function
		// we'd like to cancel the p2p context so that
		// incoming connections will not be possible
		if err != nil {
			ctxCancel()
		}
	}()

	// light nodes have zero warmup time for pull/pushsync protocols
	warmupTime := o.WarmupTime
	if o.NodeMode != FullMode {
		warmupTime = 0
	}

	sink := ioutil.WriterFunc(func(p []byte) (int, error) {
		logger.Error(nil, string(p))
		return len(p), nil
	})

	b = &Bee{
		logger:         logger,
		ctxCancel:      ctxCancel,
		errorLogWriter: sink,
		syncingStopped: syncutil.NewSignaler(),
	}

	defer func(b *Bee) {
		if err != nil {
			logger.Error(err, "got error, shutting down...")
			if err2 := b.Shutdown(); err2 != nil {
				logger.Error(err2, "got error while shutting down")
			}
		}
	}(b)

	if o.NodeMode != FullMode && o.BpsBroker {
		return nil, fmt.Errorf("bps broker is only allowed for full nodes")
	}

	if o.NodeMode != FullMode && o.ReserveCapacityDoubling != 0 {
		return nil, fmt.Errorf("reserve capacity doubling is only allowed for full nodes")
	}

	if o.ReserveCapacityDoubling < 0 || o.ReserveCapacityDoubling > maxAllowedDoubling {
		return nil, fmt.Errorf("config reserve capacity doubling has to be between default: 0 and maximum: %d", maxAllowedDoubling)
	}

	reserveCapacity := (1 << o.ReserveCapacityDoubling) * storer.DefaultReserveCapacity

	stateStore, stateStoreMetrics, err := InitStateStore(logger, o.DataDir, o.StatestoreCacheCapacity)
	if err != nil {
		return nil, fmt.Errorf("init state store: %w", err)
	}

	pubKey, err := signer.PublicKey()
	if err != nil {
		return nil, fmt.Errorf("signer public key: %w", err)
	}

	nonce, nonceExists, err := overlayNonceExists(stateStore)
	if err != nil {
		return nil, fmt.Errorf("check presence of nonce: %w", err)
	}

	swarmAddress, err := crypto.NewOverlayAddress(*pubKey, networkID, nonce)
	if err != nil {
		return nil, fmt.Errorf("compute overlay address: %w", err)
	}

	targetNeighborhood := o.TargetNeighborhood
	if targetNeighborhood == "" && !nonceExists && o.NeighborhoodSuggester != "" {
		logger.Info("fetching target neighborhood from suggester", "url", o.NeighborhoodSuggester)
		targetNeighborhood, err = nbhdutil.FetchNeighborhood(&http.Client{}, o.NeighborhoodSuggester)
		if err != nil {
			return nil, fmt.Errorf("neighborhood suggestion: %w", err)
		}
	}

	var changedOverlay, resetReserve bool
	if targetNeighborhood != "" {
		neighborhood, err := swarm.ParseBitStrAddress(targetNeighborhood)
		if err != nil {
			return nil, fmt.Errorf("invalid neighborhood. %s", targetNeighborhood)
		}

		if swarm.Proximity(swarmAddress.Bytes(), neighborhood.Bytes()) < uint8(len(targetNeighborhood)) {
			// mine the overlay
			logger.Info("mining a new overlay address to target the selected neighborhood", "target", targetNeighborhood)
			newSwarmAddress, newNonce, err := nbhdutil.MineOverlay(ctx, *pubKey, networkID, targetNeighborhood)
			if err != nil {
				return nil, fmt.Errorf("mine overlay address: %w", err)
			}

			if nonceExists {
				logger.Info("Override nonce and clean state for neighborhood", "old_none", hex.EncodeToString(nonce), "new_nonce", hex.EncodeToString(newNonce))
				logger.Warning("you have another 10 seconds to change your mind and kill this process with CTRL-C...")
				time.Sleep(10 * time.Second)

				err := ioutil.RemoveContent(filepath.Join(o.DataDir, ioutil.DataPathKademlia))
				if err != nil {
					return nil, fmt.Errorf("delete %s: %w", ioutil.DataPathKademlia, err)
				}

				if err := stateStore.ClearForHopping(); err != nil {
					return nil, fmt.Errorf("clearing stateStore %w", err)
				}
				resetReserve = true
			}

			swarmAddress = newSwarmAddress
			nonce = newNonce
			err = setOverlay(stateStore, swarmAddress, nonce)
			if err != nil {
				return nil, fmt.Errorf("statestore: save new overlay: %w", err)
			}
			changedOverlay = true
		}
	}

	b.stateStoreCloser = stateStore
	// Check if the batchstore exists. If not, we can assume it's missing
	// due to a migration or it's a fresh install.
	batchStoreExists, err := batchStoreExists(stateStore)
	if err != nil {
		return nil, fmt.Errorf("batchstore: exists: %w", err)
	}
	// The batch service resets the store after a dirty shutdown, so a snapshot
	// applies then just as it does on a resync.
	dirtyShutdown, err := batchservice.DirtyShutdown(stateStore)
	if err != nil {
		return nil, fmt.Errorf("batchstore: dirty shutdown: %w", err)
	}
	rebuildBatchStore := o.Resync || dirtyShutdown

	addressbook := addressbook.New(stateStore)

	logger.Info("using overlay address", "address", swarmAddress)

	// this will set overlay if it was not set before
	if err = checkOverlay(stateStore, swarmAddress); err != nil {
		return nil, fmt.Errorf("check overlay address: %w", err)
	}

	tracer, tracerCloser, err := tracing.NewTracer(&tracing.Options{
		Enabled:        o.TracingEnabled,
		Endpoint:       o.TracingEndpoint,
		Insecure:       o.TracingInsecure,
		CAFile:         o.TracingCAFile,
		Protocol:       o.TracingProtocol,
		SamplingRatio:  o.TracingSamplingRatio,
		ServiceName:    o.TracingServiceName,
		ServiceVersion: bee.Version,
		Environment:    tracingEnvironment(networkID),
		InstanceID:     swarmAddress.String(),
		Logger:         logger,
	})
	if err != nil {
		return nil, fmt.Errorf("tracer: %w", err)
	}
	b.tracerCloser = tracerCloser

	var (
		chequebookService chequebook.Service = new(noOpChequebookService)
		chequeStore       chequebook.ChequeStore
		cashoutService    chequebook.CashoutService
		erc20Service      erc20.Service
	)

	chainEnabled := isChainEnabled(o, logger)

	if o.SwapEnable && !chainEnabled {
		return nil, errors.New("swap is enabled but the chain backend is not; provide --blockchain-rpc-endpoint or disable swap")
	}

	// The verifier checks peers' chequebooks over the chain backend; it does
	// not use this node's own chequebook.
	if o.ChequebookVerification && (o.NodeMode != FullMode || !chainEnabled) {
		return nil, fmt.Errorf("chequebook-verification requires full-node mode and an enabled chain backend (full_node=%t, chain_enabled=%t)", o.NodeMode == FullMode, chainEnabled)
	}

	var batchStore postage.Storer = new(postage.NoOpBatchStore)
	var evictFn func([]byte) error

	if chainEnabled {
		batchStore, err = batchstore.New(
			stateStore,
			func(id []byte) error {
				return evictFn(id)
			},
			reserveCapacity,
			logger,
		)
		if err != nil {
			return nil, fmt.Errorf("batchstore: %w", err)
		}
	}

	redistributionFeePriority, err := transaction.ParseFeePriority(o.RedistributionGameFeePriority)
	if err != nil {
		return nil, fmt.Errorf("redistribution game fee priority: %w", err)
	}
	minFeePriority, err := transaction.ParseFeePriority(o.TransactionFeePriorityMin)
	if err != nil {
		return nil, fmt.Errorf("transaction fee priority min: %w", err)
	}
	maxFeePriority, err := transaction.ParseFeePriority(o.TransactionFeePriorityMax)
	if err != nil {
		return nil, fmt.Errorf("transaction fee priority max: %w", err)
	}
	if minFeePriority == 0 {
		minFeePriority = transaction.FeePriorityLow
	}
	if maxFeePriority == 0 {
		maxFeePriority = transaction.FeePriorityAggressive
	}
	if minFeePriority > maxFeePriority {
		return nil, fmt.Errorf("transaction fee priority min %q is above max %q", transaction.FeePriorityName(minFeePriority), transaction.FeePriorityName(maxFeePriority))
	}

	chainBackend, overlayEthAddress, chainID, transactionMonitor, transactionService, err := InitChain(
		ctx,
		logger,
		stateStore,
		o.ChainID,
		signer,
		o.BlockTime,
		chainEnabled,
		o.MinimumGasTipCap,
		o.GasLimitFallback,
		BlockchainRPCConfig{
			Endpoint:    o.BlockchainRpcEndpoint,
			DialTimeout: o.BlockchainRpcDialTimeout,
			TLSTimeout:  o.BlockchainRpcTLSTimeout,
			IdleTimeout: o.BlockchainRpcIdleTimeout,
			Keepalive:   o.BlockchainRpcKeepalive,
		},
		o.BlockSyncInterval,
		o.FeeHistoryBlockCount,
	)
	if err != nil {
		return nil, fmt.Errorf("init chain: %w", err)
	}

	logger.Info("using chain with network", "chain_id", chainID, "network_id", networkID)

	b.ethClientCloser = chainBackend.Close
	b.transactionCloser = tracerCloser
	b.transactionMonitorCloser = transactionMonitor

	var beeNodeMode api.BeeNodeMode
	switch o.NodeMode {
	case FullMode:
		beeNodeMode = api.FullMode
	case LightMode:
		beeNodeMode = api.LightMode
	default:
		beeNodeMode = api.UltraLightMode
	}

	// Create api.Probe in healthy state and switch to ready state after all components have been constructed
	probe := api.NewProbe()
	probe.SetHealthy(api.ProbeStatusOK)
	defer func(probe *api.Probe) {
		if err != nil {
			probe.SetHealthy(api.ProbeStatusNOK)
		} else {
			probe.SetReady(api.ProbeStatusOK)
		}
	}(probe)

	openStamping := o.OpenStamping
	if openStamping == nil {
		openStamping = OpenStamping
	}
	stamperStore, post, err := openStamping(StampingParams{Logger: logger, DataDir: o.DataDir, Batches: batchStore, ChainID: chainID})
	if err != nil {
		return nil, fmt.Errorf("stamping state: %w", err)
	}
	if stamperStore == nil || post == nil {
		// Close the half that was opened: the node won't.
		if stamperStore != nil {
			_ = stamperStore.Close()
		}
		if post != nil {
			_ = post.Close()
		}
		return nil, fmt.Errorf("stamping state: %w", ErrNoStampingState)
	}
	b.stamperStoreCloser = stamperStore
	b.postageServiceCloser = post
	batchStore.SetBatchExpiryHandler(post)

	var apiService *api.Service

	if o.APIAddr != "" {
		if o.MutexProfile {
			_ = runtime.SetMutexProfileFraction(1)
		}
		if o.BlockProfile {
			runtime.SetBlockProfileRate(1)
		}

		apiListener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", o.APIAddr)
		if err != nil {
			return nil, fmt.Errorf("api listener: %w", err)
		}

		apiService = api.New(
			*publicKey,
			pssPrivateKey.PublicKey,
			overlayEthAddress,
			o.WhitelistedWithdrawalAddress,
			logger,
			transactionService,
			batchStore,
			beeNodeMode,
			o.ChequebookEnable,
			o.SwapEnable,
			chainBackend,
			o.CORSAllowedOrigins,
			stamperStore,
		)

		apiService.Mount()
		apiService.SetMinFeePriority(minFeePriority)
		apiService.SetMaxFeePriority(maxFeePriority)
		apiService.SetProbe(probe)
		apiService.SetIsWarmingUp(true)
		apiService.SetSwarmAddress(&swarmAddress)

		apiServer := &http.Server{
			IdleTimeout:       30 * time.Second,
			ReadHeaderTimeout: 3 * time.Second,
			Handler:           apiService,
			ErrorLog:          stdlog.New(b.errorLogWriter, "", 0),
		}

		go func() {
			logger.Info("starting debug & api server", "address", apiListener.Addr())

			if err := apiServer.Serve(apiListener); err != nil && !errors.Is(err, http.ErrServerClosed) {
				logger.Debug("debug & api server failed to start", "error", err)
				logger.Error(nil, "debug & api server failed to start")
			}
		}()

		b.apiServer = apiServer
		b.apiCloser = apiServer
	}

	if chainEnabled {
		// Sync the with the given Ethereum backend:
		isSynced, _, err := transaction.IsSynced(ctx, chainBackend, maxDelay)
		if err != nil {
			return nil, fmt.Errorf("is synced: %w", err)
		}
		if !isSynced {
			logger.Info("waiting to sync with the blockchain backend")

			err := transaction.WaitSynced(ctx, logger, chainBackend, maxDelay)
			if err != nil {
				return nil, fmt.Errorf("waiting backend sync: %w", err)
			}
		}
	}

	chainCfg, knownChain := config.GetByChainID(chainID)

	bzzTokenAddress := chainCfg.TokenContractAddress
	if o.BzzTokenAddress != (common.Address{}) {
		bzzTokenAddress = o.BzzTokenAddress
	}

	if chainEnabled {
		if bzzTokenAddress == (common.Address{}) {
			return nil, errors.New("no known bzz token address for this network; provide --bzz-token-address")
		}
		logger.Info("using bzz token address", "address", bzzTokenAddress)
		erc20Service = erc20.New(transactionService, bzzTokenAddress)
	}

	if o.SwapEnable {
		chequebookFactory, err := InitChequebookFactory(logger, chainBackend, chainID, transactionService, o.SwapFactoryAddress)
		if err != nil {
			return nil, fmt.Errorf("init chequebook factory: %w", err)
		}

		if o.ChequebookEnable {
			chequebookService, err = InitChequebookService(
				ctx,
				logger,
				stateStore,
				signer,
				chainID,
				chainBackend,
				overlayEthAddress,
				transactionService,
				chequebookFactory,
				o.SwapInitialDeposit,
				erc20Service,
				o.BlockTime,
			)
			if err != nil {
				return nil, fmt.Errorf("init chequebook service: %w", err)
			}
		}

		chequeStore, cashoutService = initChequeStoreCashout(
			stateStore,
			chequebookFactory,
			chainID,
			overlayEthAddress,
			transactionService,
		)
	}

	lightNodes := lightnode.NewContainer(swarmAddress)

	bootnodes := make([]ma.Multiaddr, 0, len(o.Bootnodes))

	for _, a := range o.Bootnodes {
		addr, err := ma.NewMultiaddr(a)
		if err != nil {
			logger.Debug("create bootnode multiaddress from string failed", "string", a, "error", err)
			logger.Warning("create bootnode multiaddress from string failed", "string", a)
			continue
		}

		bootnodes = append(bootnodes, addr)
	}

	// Perform checks related to payment threshold calculations here to not duplicate
	// the checks in bootstrap process
	paymentThreshold, ok := new(big.Int).SetString(o.PaymentThreshold, 10)
	if !ok {
		return nil, fmt.Errorf("invalid payment threshold: %s", paymentThreshold)
	}

	if paymentThreshold.Cmp(big.NewInt(minPaymentThreshold)) < 0 {
		return nil, fmt.Errorf("payment threshold below minimum generally accepted value, need at least %d", minPaymentThreshold)
	}

	if paymentThreshold.Cmp(big.NewInt(maxPaymentThreshold)) > 0 {
		return nil, fmt.Errorf("payment threshold above maximum generally accepted value, needs to be reduced to at most %d", maxPaymentThreshold)
	}

	if o.PaymentTolerance < 0 {
		return nil, fmt.Errorf("invalid payment tolerance: %d", o.PaymentTolerance)
	}

	if o.PaymentEarly > 100 || o.PaymentEarly < 0 {
		return nil, fmt.Errorf("invalid payment early: %d", o.PaymentEarly)
	}

	detector, err := stabilization.NewDetector(stabilization.Config{
		PeriodDuration:             2 * time.Second,
		NumPeriodsForStabilization: 5,
		StabilizationFactor:        3,
		MinimumPeriods:             2,
		WarmupTime:                 warmupTime,
	})
	if err != nil {
		return nil, fmt.Errorf("rate stabilizer configuration failed: %w", err)
	}
	b.stabilizationDetector = detector
	b.Stabilized = detector.IsStabilized

	detector.OnMonitoringStart = func(t time.Time) {
		logger.Info("node warmup check initiated. monitoring activity rate to determine readiness.", "startTime", t)
	}

	warmupMeasurement := func(t time.Time, totalCount int) {
		warmupDuration := t.Sub(warmupStartTime).Seconds()
		logger.Info("node warmup complete. system is considered stable and ready.",
			"stabilizationTime", t,
			"totalMonitoredEvents", totalCount,
			"warmupDurationSeconds", warmupDuration)

		nodeMetrics.WarmupDuration.Observe(warmupDuration)
		pullSyncStartTime = t
	}
	detector.OnStabilized = warmupMeasurement

	detector.OnPeriodComplete = func(t time.Time, periodCount int, stDev float64) {
		logger.Debug("node warmup check: period complete.", "periodEndTime", t, "eventsInPeriod", periodCount, "rateStdDev", stDev)
	}

	var registry *prometheus.Registry

	if apiService != nil {
		registry = apiService.MetricsRegistry()
	}

	var (
		cbVerifier chequebook.Verifier
		cbRegistry *chequebook.Registry
	)
	if o.ChequebookVerification {
		minBalance, ok := new(big.Int).SetString(o.ChequebookMinBalance, 10)
		if !ok {
			return nil, fmt.Errorf("chequebook min balance %q cannot be parsed as base-10 integer", o.ChequebookMinBalance)
		}
		cbRegistry = chequebook.NewRegistry()
		var err error
		cbVerifier, err = chequebook.NewVerifier(transactionService, chainBackend, cbRegistry, chequebook.VerifierConfig{
			AcceptedBytecodeHashes: chainCfg.AcceptedChequebookBytecodeHashes,
			MinBalance:             minBalance,
		})
		if err != nil {
			return nil, fmt.Errorf("new chequebook verifier: %w", err)
		}
	}

	libp2pOpts := libp2p.Options{
		PrivateKey:                  libp2pPrivateKey,
		NATAddr:                     o.NATAddr,
		NATWSSAddr:                  o.NATWSSAddr,
		EnableWS:                    o.EnableWS,
		EnableWSS:                   o.EnableWSS,
		WSSAddr:                     o.WSSAddr,
		AutoTLSStorageDir:           o.AutoTLSStorageDir,
		AutoTLSDomain:               o.AutoTLSDomain,
		AutoTLSRegistrationEndpoint: o.AutoTLSRegistrationEndpoint,
		AutoTLSCAEndpoint:           o.AutoTLSCAEndpoint,
		WelcomeMessage:              o.WelcomeMessage,
		FullNode:                    o.NodeMode == FullMode,
		LightNodeLimit:              o.LightNodeLimit,
		Nonce:                       nonce,
		AllowPrivateCIDRs:           o.AllowPrivateCIDRs,
		Registry:                    registry,
		ChequebookVerifier:          cbVerifier,
	}
	if cbRegistry != nil {
		libp2pOpts.ChequebookStorer = cbRegistry
	}
	p2ps, err := libp2p.New(ctx, signer, networkID, swarmAddress, addr, addressbook, stateStore, lightNodes, logger, tracer, libp2pOpts)
	if err != nil {
		return nil, fmt.Errorf("p2p service: %w", err)
	}

	apiService.SetP2P(p2ps)

	b.p2pService = p2ps
	b.p2pHalter = p2ps

	// Publish the local chequebook so handshake records carry it.
	// noOpChequebookService returns the zero address — meaning "absent" by
	// construction, so no conditional is needed here.
	p2ps.SetChequebookAddress(chequebookService.Address())

	var (
		postageStampContractService postagecontract.Interface
		batchSvc                    postage.EventUpdater
		eventListener               postage.Listener
	)

	postageStampContractAddress, postageSyncStart := chainCfg.PostageStampAddress, chainCfg.PostageStampStartBlock
	if o.PostageContractAddress != "" {
		if !common.IsHexAddress(o.PostageContractAddress) {
			return nil, errors.New("malformed postage stamp address")
		}
		postageStampContractAddress = common.HexToAddress(o.PostageContractAddress)
		if o.PostageContractStartBlock == 0 {
			return nil, errors.New("postage contract start block option not provided")
		}
		postageSyncStart = o.PostageContractStartBlock
	} else if !knownChain {
		return nil, errors.New("no known postage stamp addresses for this network")
	}

	postageStampContractABI := abiutil.MustParseABI(chainCfg.PostageStampABI)

	// Compute gas limit for contract transactions: when TrxDebugMode is enabled,
	// gas estimation is skipped and DefaultGasLimit is used for all contract calls.
	var contractGasLimit uint64
	if o.TrxDebugMode {
		contractGasLimit = transaction.DefaultGasLimit
	}

	postageStampContractService = postagecontract.New(
		overlayEthAddress,
		postageStampContractAddress,
		postageStampContractABI,
		bzzTokenAddress,
		transactionService,
		post,
		batchStore,
		chainEnabled,
		contractGasLimit,
	)

	eventListener = listener.New(b.syncingStopped, logger, chainBackend, postageStampContractAddress, postageStampContractABI, o.BlockTime, postageSyncingStallingTimeout, postageSyncingBackoffTimeout, o.PostageSyncBlockRange)
	b.listenerCloser = eventListener

	// Construct protocols.
	pingPong := pingpong.New(p2ps, logger, tracer)

	if err = p2ps.AddProtocol(pingPong.Protocol()); err != nil {
		return nil, fmt.Errorf("pingpong service: %w", err)
	}

	hiveOpts := hive.Options{
		BootnodeMode:       o.BootnodeMode,
		AllowPrivateCIDRs:  o.AllowPrivateCIDRs,
		ChequebookVerifier: cbVerifier,
	}
	if cbRegistry != nil {
		hiveOpts.ChequebookStorer = cbRegistry
	}
	hive := hive.New(p2ps, addressbook, networkID, swarmAddress, logger, hiveOpts)

	if err = p2ps.AddProtocol(hive.Protocol()); err != nil {
		return nil, fmt.Errorf("hive service: %w", err)
	}
	b.hiveCloser = hive

	var swapService *swap.Service

	kad, err := kademlia.New(swarmAddress, addressbook, hive, p2ps, detector, logger,
		kademlia.Options{Bootnodes: bootnodes, BootnodeMode: o.BootnodeMode, StaticNodes: o.StaticNodes, DataDir: o.DataDir})
	if err != nil {
		return nil, fmt.Errorf("unable to create kademlia: %w", err)
	}
	b.topologyCloser = kad
	b.topologyHalter = kad
	hive.SetAddPeersHandler(kad.AddPeers)
	p2ps.SetPickyNotifier(kad)

	var path string

	if o.DataDir != "" {
		logger.Info("using datadir", "path", o.DataDir)
		path = filepath.Join(o.DataDir, ioutil.DataPathLocalstore)
	}

	lo := &storer.Options{
		Address:                   swarmAddress,
		CacheCapacity:             o.CacheCapacity,
		LdbOpenFilesLimit:         o.DBOpenFilesLimit,
		LdbBlockCacheCapacity:     o.DBBlockCacheCapacity,
		LdbWriteBufferSize:        o.DBWriteBufferSize,
		LdbDisableSeeksCompaction: o.DBDisableSeeksCompaction,
		Batchstore:                batchStore,
		StateStore:                stateStore,
		RadiusSetter:              kad,
		StartupStabilizer:         detector,
		Logger:                    logger,
		Tracer:                    tracer,
		CacheMinEvictCount:        cacheMinEvictCount,
		MinimumStorageRadius:      o.MinimumStorageRadius,
	}

	if o.NodeMode == FullMode && !o.BootnodeMode {
		// configure reserve only for full node
		lo.ReserveCapacity = reserveCapacity
		lo.ReserveWakeUpDuration = reserveWakeUpDuration
		lo.ReserveMinEvictCount = reserveMinEvictCount
		lo.RadiusSetter = kad
		lo.ReserveCapacityDoubling = o.ReserveCapacityDoubling
	}

	localStore, err := storer.New(ctx, path, lo)
	if err != nil {
		return nil, fmt.Errorf("localstore: %w", err)
	}
	b.localstoreCloser = localStore

	// The postage sync status, for bee's API, the chunk service and programs
	// that use b.Stamping.
	var (
		syncErr    atomic.Value
		syncStatus atomic.Value

		syncStatusFn = func() (isDone bool, err error) {
			iErr := syncErr.Load()
			if iErr != nil {
				err = iErr.(error)
			}
			isDone = syncStatus.Load() != nil
			return isDone, err
		}
	)
	self := rpcSelf{
		signer:    signer,
		nonce:     nonce,
		networkID: networkID,
		radius:    localStore.StorageRadius,
	}
	if err := self.check(swarmAddress); err != nil {
		return nil, err
	}
	b.Overlay = swarmAddress
	b.Chunks = newChunks(localStore.Download, localStore, batchStore, self, syncStatusFn)
	b.Uploads = localStore
	b.Pinning = pinning{db: localStore}
	b.Cache = localStore.Cache()
	evictFn = func(id []byte) error { return localStore.EvictBatch(context.Background(), id) }

	if resetReserve {
		logger.Warning("resetting the reserve")
		err := localStore.ResetReserve(ctx)
		if err != nil {
			return nil, fmt.Errorf("reset reserve: %w", err)
		}
	}

	actLogic := accesscontrol.NewLogic(session)
	accesscontrol := accesscontrol.NewController(actLogic)
	b.accesscontrolCloser = accesscontrol
	b.AccessControl = &AccessControl{AccessController: accessController{c: accesscontrol}, Publisher: publicKey}

	b.Stamping = &Stamping{
		Issuers: stampIssuers{s: post},
		Batches: batchReader{s: batchStore},
		Owner:   overlayEthAddress,
		NewStamper: func(issuer *postage.StampIssuer) postage.Stamper {
			return postage.NewStamper(stamperStore, issuer, signer)
		},
		BlockTime:  o.BlockTime,
		SyncStatus: syncStatusFn,
	}
	if chainEnabled {
		b.Stamping.Contract = &PostageContract{
			Client:         postageStampContractService,
			MinFeePriority: minFeePriority,
			MaxFeePriority: maxFeePriority,
		}
	}
	postageWrites := sharePostageWrites(b.Stamping)

	var batchSnapshot *batchservice.Snapshot
	snapshotSource, skipReason := chooseSnapshotSource(o.PostageSnapshotFile, o.SkipPostageSnapshot, batchStoreExists, rebuildBatchStore, networkID, beeNodeMode)
	if skipReason != "" {
		logger.Warning("postage snapshot file will not be used", "path", o.PostageSnapshotFile, "reason", skipReason)
	}
	if snapshotSource != nil {
		snap, info, err := snapshot.Load(logger, snapshotSource, snapshot.Config{
			Contract:        postageStampContractAddress,
			ABI:             postageStampContractABI,
			StartBlock:      postageSyncStart,
			BlockTime:       o.BlockTime,
			StallingTimeout: postageSyncingStallingTimeout,
			BackoffTimeout:  postageSyncingBackoffTimeout,
		})
		switch {
		case err != nil && o.PostageSnapshotFile != "":
			// The operator asked for this file explicitly, so do not start without it.
			return nil, fmt.Errorf("postage snapshot file %q: %w", o.PostageSnapshotFile, err)
		case err != nil:
			// A corrupt embedded snapshot is not fatal: rebuild from the chain instead.
			logger.Error(err, "postage snapshot unavailable, syncing from chain instead")
		default:
			batchSnapshot = snap
			logger.Info("using postage snapshot", "source", snapshotSource.Name(), "path", o.PostageSnapshotFile, "log_count", info.LogCount, "max_block", info.MaxBlock)
		}
	}

	var snapshotLoaded bool
	batchSvc, snapshotLoaded, err = batchservice.New(ctx, stateStore, batchStore, logger, eventListener, overlayEthAddress.Bytes(), post, sha3.New256, batchSnapshot, o.Resync)
	if err != nil {
		return nil, fmt.Errorf("init batch service: %w", err)
	}
	if batchSnapshot != nil && o.PostageSnapshotFile != "" && !snapshotLoaded {
		// The replay failed and the batch service fell back to the chain, but the
		// operator asked for this file explicitly, so do not start without it.
		return nil, fmt.Errorf("postage snapshot file %q: replay failed", o.PostageSnapshotFile)
	}
	if snapshotLoaded {
		// The snapshot rebuilt the store up to its block height, so the node can
		// already serve postage requests while the remaining gap syncs live.
		syncStatus.Store(true)
	}

	if batchSvc != nil && chainEnabled {
		logger.Info("waiting to sync postage contract data, this may take a while... more info available in Debug loglevel")

		paused, err := postageStampContractService.Paused(ctx)
		if err != nil {
			logger.Error(err, "Error checking postage contract is paused")
		}

		if paused {
			return nil, errors.New("postage contract is paused")
		}

		// Refuse to start if the last-synced postage block sits ahead of the
		// block number reported by the backend. The persisted state was
		// advanced from earlier RPC responses, so a persistent gap means the
		// configured blockchain-rpc-endpoint is now returning data for a
		// different chain than it was previously (a misrouted public RPC, a
		// changed endpoint, or a load-balancer serving the wrong backend).
		// Probe a few times with a short backoff so a single bad response
		// (transient RPC blip, brief failover) does not lock the node out.
		// Without this guard the postage listener loop would spin until the
		// 10-minute stalling timeout fires, surfacing as /stamps returning
		// 503 "syncing in progress" the whole time (issue #4941).
		if cs := batchStore.GetChainState(); cs.Block > 0 {
			var (
				blockHeight uint64
				blockErr    error
			)
			for range startupBlockHeightChecks {
				blockHeight, blockErr = chainBackend.BlockNumber(ctx)
				if blockErr != nil || blockHeight >= cs.Block {
					break
				}
				select {
				case <-time.After(startupBlockHeightBackoff):
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			switch {
			case blockErr != nil:
				logger.Warning("could not verify block height against stored chainstate", "error", blockErr)
			case cs.Block > blockHeight:
				return nil, fmt.Errorf(
					"blockchain-rpc-endpoint reports block %d after %d checks, but the local batch store has already synced past it to block %d. "+
						"This means the RPC endpoint is now serving a different chain than it was on a previous run. "+
						"Confirm that blockchain-rpc-endpoint points to the correct network (compare its eth_chainId and current block height against a second, trusted endpoint). "+
						"Once the RPC is correct, restart with --resync to rebuild the batch store from the right chain",
					blockHeight, startupBlockHeightChecks, cs.Block,
				)
			}
		}

		if o.NodeMode == FullMode {
			err = batchSvc.Start(ctx, postageSyncStart)
			syncStatus.Store(true)
			if err != nil {
				syncErr.Store(err)
				return nil, fmt.Errorf("unable to start batch service: %w", err)
			}
		} else {
			go func() {
				logger.Info("started postage contract data sync in the background...")
				err := batchSvc.Start(ctx, postageSyncStart)
				syncStatus.Store(true)
				if err != nil {
					syncErr.Store(err)
					logger.Error(err, "unable to sync batches")
					b.syncingStopped.Signal() // trigger shutdown in start.go
				}
			}()
		}

	}

	minThreshold := big.NewInt(2 * refreshRate)
	maxThreshold := big.NewInt(24 * refreshRate)

	if o.NodeMode != FullMode {
		minThreshold = big.NewInt(2 * lightRefreshRate)
	}

	lightPaymentThreshold := new(big.Int).Div(paymentThreshold, big.NewInt(lightFactor))

	pricer := pricer.NewFixedPricer(swarmAddress, basePrice)

	if paymentThreshold.Cmp(minThreshold) < 0 {
		return nil, fmt.Errorf("payment threshold below minimum generally accepted value, need at least %s", minThreshold)
	}

	if paymentThreshold.Cmp(maxThreshold) > 0 {
		return nil, fmt.Errorf("payment threshold above maximum generally accepted value, needs to be reduced to at most %s", maxThreshold)
	}

	pricing := pricing.New(p2ps, logger, paymentThreshold, lightPaymentThreshold, minThreshold)

	if err = p2ps.AddProtocol(pricing.Protocol()); err != nil {
		return nil, fmt.Errorf("pricing service: %w", err)
	}

	addrs, err := p2ps.Addresses()
	if err != nil {
		return nil, fmt.Errorf("get server addresses: %w", err)
	}

	for _, addr := range addrs {
		logger.Debug("p2p address", "address", addr)
	}

	var enforcedRefreshRate *big.Int

	if o.NodeMode == FullMode {
		enforcedRefreshRate = big.NewInt(refreshRate)
	} else {
		enforcedRefreshRate = big.NewInt(lightRefreshRate)
	}

	acc, err := accounting.NewAccounting(
		paymentThreshold,
		o.PaymentTolerance,
		o.PaymentEarly,
		logger,
		stateStore,
		pricing,
		new(big.Int).Set(enforcedRefreshRate),
		lightFactor,
		p2ps,
	)
	if err != nil {
		return nil, fmt.Errorf("accounting: %w", err)
	}
	b.accountingCloser = acc

	pseudosettleService := pseudosettle.New(p2ps, logger, stateStore, acc, new(big.Int).Set(enforcedRefreshRate), big.NewInt(lightRefreshRate), p2ps)
	if err = p2ps.AddProtocol(pseudosettleService.Protocol()); err != nil {
		return nil, fmt.Errorf("pseudosettle service: %w", err)
	}

	acc.SetRefreshFunc(pseudosettleService.Pay)

	if o.SwapEnable && chainEnabled {
		var priceOracle priceoracle.Service
		swapService, priceOracle, err = InitSwap(
			p2ps,
			logger,
			stateStore,
			networkID,
			overlayEthAddress,
			chequebookService,
			chequeStore,
			cashoutService,
			acc,
			o.PriceOracleAddress,
			chainID,
			transactionService,
		)
		if err != nil {
			return nil, fmt.Errorf("init swap service: %w", err)
		}
		b.priceOracleCloser = priceOracle

		if o.ChequebookEnable {
			acc.SetPayFunc(swapService.Pay)
		}
	}

	pricing.SetPaymentThresholdObserver(acc)

	pssService := pss.New(pssPrivateKey, logger)
	gsocService := gsoc.New(logger)
	b.pssCloser = pssService
	b.gsocCloser = gsocService

	bpsService := bps.New(p2ps, p2ps, o.BpsBroker, logger, bps.DefaultOptions)
	b.bpsCloser = bpsService
	if o.BpsBroker {
		if err = p2ps.AddProtocol(bpsService.Protocol()); err != nil {
			return nil, fmt.Errorf("bps protocol: %w", err)
		}
	}

	validStamp := postage.ValidStamp(batchStore)

	// metrics exposed on the status protocol
	statusMetricsRegistry := prometheus.NewRegistry()
	if localStore != nil {
		statusMetricsRegistry.MustRegister(localStore.StatusMetrics()...)
	}
	if p2ps != nil {
		statusMetricsRegistry.MustRegister(p2ps.StatusMetrics()...)
	}

	nodeStatus := status.NewService(logger, p2ps, kad, beeNodeMode.String(), batchStore, localStore, statusMetricsRegistry)
	if err = p2ps.AddProtocol(nodeStatus.Protocol()); err != nil {
		return nil, fmt.Errorf("status service: %w", err)
	}

	saludService := salud.New(nodeStatus, kad, localStore, logger, detector, api.FullMode.String(), salud.DefaultDurPercentile, salud.DefaultConnsPercentile)
	b.saludCloser = saludService

	rC, unsub := saludService.SubscribeNetworkStorageRadius()
	initialRadiusC := make(chan struct{})
	var networkR atomic.Uint32
	networkR.Store(uint32(swarm.MaxBins))

	go func() {
		for {
			select {
			case r := <-rC:
				prev := networkR.Load()
				networkR.Store(uint32(r))
				if prev == uint32(swarm.MaxBins) {
					close(initialRadiusC)
				}
				if o.NodeMode != FullMode { // light and ultra-light nodes do not have a reserve worker to set the radius.
					kad.SetStorageRadius(r)
				}
			case <-ctx.Done():
				unsub()
				return
			}
		}
	}()

	waitNetworkRFunc := func() (uint8, error) {
		if networkR.Load() == uint32(swarm.MaxBins) {
			select {
			case <-initialRadiusC:
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		}

		local, network := localStore.StorageRadius(), uint8(networkR.Load())
		if local <= uint8(o.MinimumStorageRadius) {
			return max(network, uint8(o.MinimumStorageRadius)), nil
		} else {
			return local, nil
		}
	}

	pushSyncProtocol := pushsync.New(swarmAddress, networkID, nonce, p2ps, localStore, waitNetworkRFunc, kad, o.NodeMode == FullMode && !o.BootnodeMode, pssService.TryUnwrap, gsocService.Handle, validStamp, logger, acc, pricer, signer, tracer, detector)
	b.pushSyncCloser = pushSyncProtocol

	// set the pushSyncer in the PSS
	pssService.SetPushSyncer(pushSyncProtocol)

	retrieval := retrieval.New(swarmAddress, waitNetworkRFunc, localStore, p2ps, kad, logger, acc, pricer, tracer, o.RetrievalCaching)
	b.retrievalCloser = retrieval
	localStore.SetRetrievalService(retrieval)

	statusMetricsRegistry.MustRegister(retrieval.StatusMetrics()...)

	pusherService := pusher.New(networkID, localStore, pushSyncProtocol, batchStore, logger, detector, pusher.DefaultRetryCount)
	b.pusherCloser = pusherService

	pusherService.AddFeed(localStore.PusherFeed())

	pullSyncProtocol := pullsync.New(p2ps, localStore, pssService.TryUnwrap, gsocService.Handle, validStamp, logger, pullsync.DefaultMaxPage)
	b.pullSyncCloser = pullSyncProtocol

	retrieveProtocolSpec := retrieval.Protocol()
	pushSyncProtocolSpec := pushSyncProtocol.Protocol()
	pullSyncProtocolSpec := pullSyncProtocol.Protocol()

	if o.NodeMode == FullMode && !o.BootnodeMode {
		logger.Info("starting in full mode")
	} else {
		if chainEnabled {
			logger.Info("starting in light mode")
		} else {
			logger.Info("starting in ultra-light mode")
		}
		p2p.WithBlocklistStreams(p2p.DefaultBlocklistTime, retrieveProtocolSpec)
		p2p.WithBlocklistStreams(p2p.DefaultBlocklistTime, pushSyncProtocolSpec)
		p2p.WithBlocklistStreams(p2p.DefaultBlocklistTime, pullSyncProtocolSpec)
	}

	if err = p2ps.AddProtocol(retrieveProtocolSpec); err != nil {
		return nil, fmt.Errorf("retrieval service: %w", err)
	}
	if err = p2ps.AddProtocol(pushSyncProtocolSpec); err != nil {
		return nil, fmt.Errorf("pushsync service: %w", err)
	}
	if err = p2ps.AddProtocol(pullSyncProtocolSpec); err != nil {
		return nil, fmt.Errorf("pullsync protocol: %w", err)
	}

	go func() {
		sub, unsubscribe := detector.Subscribe()
		defer unsubscribe()
		<-sub
		logger.Info("node warmup stabilization complete, updating API status")
		// apiService is nil when the API is disabled (empty --api-addr).
		if apiService != nil {
			apiService.SetIsWarmingUp(false)
		}
	}()

	stakingVersions, err := applyAddressOverride(chainCfg.StakingVersions, o.StakingContractAddress, "staking contract")
	if err != nil {
		return nil, err
	}
	if err := config.ValidateContractVersions(stakingVersions); err != nil {
		return nil, fmt.Errorf("staking contract versions: %w", err)
	}
	stakingImpls := make([]contractversion.Version[staking.Contract], 0, len(stakingVersions))
	for i, v := range stakingVersions {
		vABI, err := abi.JSON(strings.NewReader(v.ABI))
		if err != nil {
			return nil, fmt.Errorf("staking contract version %d abi: %w", i, err)
		}
		stakingImpls = append(stakingImpls, contractversion.Version[staking.Contract]{
			FromBlock: fromBlock(v.FromRound),
			Impl:      staking.New(overlayEthAddress, v.Address, vABI, bzzTokenAddress, transactionService, common.BytesToHash(nonce), contractGasLimit, uint8(o.ReserveCapacityDoubling)),
		})
	}
	var stakingContract staking.Contract
	if len(stakingImpls) == 1 {
		stakingContract = stakingImpls[0].Impl
	} else {
		stakingSwitch, err := contractversion.New(logger, "staking", chainBackend, stakingImpls)
		if err != nil {
			return nil, fmt.Errorf("staking contract versions: %w", err)
		}
		stakingContract = staking.NewVersioned(stakingSwitch)
	}

	if chainEnabled {

		stake, err := stakingContract.GetPotentialStake(ctx)
		if err != nil {
			return nil, fmt.Errorf("get potential stake: %w", err)
		}

		if stake.Cmp(big.NewInt(0)) > 0 {

			if changedOverlay {
				logger.Debug("changing overlay address in staking contract")
				tx, err := stakingContract.ChangeStakeOverlay(ctx, common.BytesToHash(nonce))
				if err != nil {
					return nil, fmt.Errorf("cannot change staking overlay address: %v", err.Error())
				}
				logger.Info("overlay address changed in staking contract", "transaction", tx)
			}

			// Check if the staked amount is sufficient to cover the additional neighborhoods.
			// The staked amount must be at least 2^h * MinimumStake.
			minStake := big.NewInt(0).Mul(big.NewInt(1<<o.ReserveCapacityDoubling), staking.MinimumStakeAmount)
			if o.ReserveCapacityDoubling > 0 && stake.Cmp(minStake) < 0 {
				logger.Warning("staked amount does not sufficiently cover the additional reserve capacity. On-chain height update will be skipped. Node will start, but storage incentives may not function for this capacity.", "missing_stake", new(big.Int).Sub(minStake, stake))
			} else {
				// make sure that the staking contract has the up to date height
				tx, updated, err := stakingContract.UpdateHeight(ctx)
				if err != nil {
					return nil, fmt.Errorf("update height in staking contract: %w", err)
				}
				if updated {
					logger.Info("updated new reserve capacity doubling height in the staking contract", "transaction", tx, "new_height", o.ReserveCapacityDoubling)
				}
			}
		}
	}

	var (
		pullerService *puller.Puller
		agent         *storageincentives.Agent
	)

	if o.NodeMode == FullMode && !o.BootnodeMode {
		pullerService = puller.New(swarmAddress, stateStore, kad, localStore, pullSyncProtocol, p2ps, logger, puller.Options{})
		b.pullerCloser = pullerService

		// we pass an empty channel since startup synchronization is not needed for production code, only tests.
		localStore.StartReserveWorker(ctx, pullerService, waitNetworkRFunc, nil)
		nodeStatus.SetSync(pullerService)

		// measure full sync duration
		detector.OnStabilized = func(t time.Time, totalCount int) {
			warmupMeasurement(t, totalCount)

			reserveThreshold := reserveCapacity >> 1
			isFullySynced := func() bool {
				return pullerService.IsReserveSynced(localStore.StorageRadius()) && saludService.IsHealthy() && localStore.ReserveSize() >= reserveThreshold
			}

			syncCheckTicker := time.NewTicker(2 * time.Second)
			go func() {
				defer syncCheckTicker.Stop()
				for {
					select {
					case <-ctx.Done():
						return
					case <-syncCheckTicker.C:
						synced := isFullySynced()
						logger.Debug("sync status check", "synced", synced, "reserveSize", localStore.ReserveSize(), "syncRate", pullerService.SyncRateWithinRadius())
						if synced {
							fullSyncTime := pullSyncStartTime.Sub(t)
							logger.Info("full sync done", "duration", fullSyncTime)
							nodeMetrics.FullSyncDuration.Observe(fullSyncTime.Minutes())
							syncCheckTicker.Stop()
							return
						}
					}
				}
			}()
		}

		if o.EnableStorageIncentives {

			redistributionVersions, err := applyAddressOverride(chainCfg.RedistributionVersions, o.RedistributionContractAddress, "redistribution contract")
			if err != nil {
				return nil, err
			}
			if err := config.ValidateContractVersions(redistributionVersions); err != nil {
				return nil, fmt.Errorf("redistribution contract versions: %w", err)
			}
			redistributionImpls := make([]contractversion.Version[redistribution.Contract], 0, len(redistributionVersions))
			for i, v := range redistributionVersions {
				vABI, err := abi.JSON(strings.NewReader(v.ABI))
				if err != nil {
					return nil, fmt.Errorf("redistribution contract version %d abi: %w", i, err)
				}
				redistributionImpls = append(redistributionImpls, contractversion.Version[redistribution.Contract]{
					FromBlock: fromBlock(v.FromRound),
					Impl:      redistribution.New(swarmAddress, overlayEthAddress, logger, transactionService, v.Address, vABI, contractGasLimit),
				})
			}
			var redistributionContracts redistribution.Contracts
			if len(redistributionImpls) == 1 {
				redistributionContracts = redistribution.Single(redistributionImpls[0].Impl)
			} else {
				redistributionSwitch, err := contractversion.New(logger, "redistribution", chainBackend, redistributionImpls)
				if err != nil {
					return nil, fmt.Errorf("redistribution contract versions: %w", err)
				}
				redistributionContracts = redistribution.NewVersioned(redistributionSwitch, storageincentives.DefaultBlocksPerRound)
			}

			isReserveSynced := func(depth uint8) bool {
				reserveThreshold := reserveCapacity * 5 / 10
				logger.Debug("Sync status check evaluated", "stabilized", detector.IsStabilized())
				return localStore.ReserveSize() >= reserveThreshold && pullerService.IsReserveSynced(depth) && detector.IsStabilized()
			}

			agent, err = storageincentives.New(
				swarmAddress,
				overlayEthAddress,
				chainBackend,
				redistributionContracts,
				postageStampContractService,
				stakingContract,
				localStore,
				isReserveSynced,
				o.BlockTime,
				storageincentives.DefaultBlocksPerRound,
				storageincentives.DefaultBlocksPerPhase,
				stateStore,
				batchStore,
				erc20Service,
				transactionService,
				saludService,
				logger,
				redistributionFeePriority,
			)
			if err != nil {
				return nil, fmt.Errorf("storage incentives agent: %w", err)
			}
			b.storageIncetivesCloser = agent
		}

	}
	multiResolver := multiresolver.NewMultiResolver(
		multiresolver.WithConnectionConfigs(o.ResolverConnectionCfgs),
		multiresolver.WithLogger(o.Logger),
		multiresolver.WithDefaultCIDResolver(),
	)
	b.resolverCloser = multiResolver

	feedFactory := factory.New(localStore.Download(true))
	steward := steward.New(localStore, retrieval, localStore.Cache())
	b.Stewardship = steward

	extraOpts := api.ExtraOptions{
		Pingpong:        pingPong,
		TopologyDriver:  kad,
		LightNodes:      lightNodes,
		Accounting:      acc,
		Pseudosettle:    pseudosettleService,
		Swap:            swapService,
		Chequebook:      chequebookService,
		BlockTime:       o.BlockTime,
		Storer:          localStore,
		Resolver:        multiResolver,
		Pss:             pssService,
		Gsoc:            gsocService,
		Bps:             bpsService,
		FeedFactory:     feedFactory,
		Post:            post,
		AccessControl:   accesscontrol,
		PostageContract: postageStampContractService,
		PostageWrites:   postageWrites,
		Staking:         stakingContract,
		Steward:         steward,
		SyncStatus:      syncStatusFn,
		NodeStatus:      nodeStatus,
		PinIntegrity:    localStore.PinIntegrity(),
	}

	if o.APIAddr != "" {
		// register metrics from components
		apiService.MustRegisterMetrics(p2ps.Metrics()...)
		apiService.MustRegisterMetrics(bpsService.Metrics()...)
		apiService.MustRegisterMetrics(pingPong.Metrics()...)
		apiService.MustRegisterMetrics(acc.Metrics()...)
		apiService.MustRegisterMetrics(localStore.Metrics()...)
		apiService.MustRegisterMetrics(kad.Metrics()...)
		apiService.MustRegisterMetrics(saludService.Metrics()...)
		apiService.MustRegisterMetrics(stateStoreMetrics.Metrics()...)
		apiService.MustRegisterMetrics(getMetrics(nodeMetrics)...)

		if pullerService != nil {
			apiService.MustRegisterMetrics(pullerService.Metrics()...)
		}

		if agent != nil {
			apiService.MustRegisterMetrics(agent.Metrics()...)
		}

		apiService.MustRegisterMetrics(pushSyncProtocol.Metrics()...)
		apiService.MustRegisterMetrics(pusherService.Metrics()...)
		apiService.MustRegisterMetrics(pullSyncProtocol.Metrics()...)
		apiService.MustRegisterMetrics(retrieval.Metrics()...)
		apiService.MustRegisterMetrics(lightNodes.Metrics()...)
		apiService.MustRegisterMetrics(hive.Metrics()...)
		apiService.MustRegisterMetrics(feedFactory.(metrics.Collector).Metrics()...)

		if bs, ok := batchStore.(metrics.Collector); ok {
			apiService.MustRegisterMetrics(bs.Metrics()...)
		}
		if ls, ok := eventListener.(metrics.Collector); ok {
			apiService.MustRegisterMetrics(ls.Metrics()...)
		}
		if pssServiceMetrics, ok := pssService.(metrics.Collector); ok {
			apiService.MustRegisterMetrics(pssServiceMetrics.Metrics()...)
		}
		if swapBackendMetrics, ok := chainBackend.(metrics.Collector); ok {
			apiService.MustRegisterMetrics(swapBackendMetrics.Metrics()...)
		}

		if l, ok := logger.(metrics.Collector); ok {
			apiService.MustRegisterMetrics(l.Metrics()...)
		}
		apiService.MustRegisterMetrics(pseudosettleService.Metrics()...)
		if swapService != nil {
			apiService.MustRegisterMetrics(swapService.Metrics()...)
		}
		if c, ok := chequebookService.(metrics.Collector); ok {
			apiService.MustRegisterMetrics(c.Metrics()...)
		}

		apiService.Configure(signer, tracer, api.Options{
			CORSAllowedOrigins: o.CORSAllowedOrigins,
			WsPingPeriod:       60 * time.Second,
		}, extraOpts, chainID, erc20Service)
		// Close needs what Configure sets up, so the service is only closed
		// on shutdown once it has been configured.
		b.apiServiceCloser = apiService

		apiService.EnableFullAPI()

		apiService.SetRedistributionAgent(agent)

		// api metrics are constructed on api.Service.Configure
		apiService.MustRegisterMetrics(apiService.Metrics()...)
		statusMetricsRegistry.MustRegister(apiService.StatusMetrics()...)
	}

	if err := kad.Start(ctx); err != nil {
		return nil, fmt.Errorf("start kademlia: %w", err)
	}

	if err := p2ps.Ready(); err != nil {
		return nil, fmt.Errorf("p2ps ready: %w", err)
	}

	// The chunk RPC starts last, once everything its calls use runs.
	stop, err := startChunkRPC(b.Chunks, o)
	if err != nil {
		return nil, err
	}
	if stop != nil {
		b.chunkRPCStop = stop
		logger.Info("chunk rpc listening", "socket", o.ChunkSocket)
	}

	return b, nil
}

// startChunkRPC starts the chunk RPC when o asks for one, and returns the
// function that stops it, or nil when none was asked for.
func startChunkRPC(chunks Chunks, o *Options) (func(), error) {
	if o.ChunkSocket == "" {
		return nil, nil
	}
	if o.ServeChunks == nil {
		return nil, errors.New("chunk socket set, but nothing serves the chunk RPC")
	}
	stop, err := o.ServeChunks(chunks, o.ChunkSocket)
	if err != nil {
		return nil, fmt.Errorf("serve the chunk RPC: %w", err)
	}
	return stop, nil
}

func (b *Bee) SyncingStopped() chan struct{} {
	return b.syncingStopped.C
}

// namedCloser is a helper struct to associate a closer with its name.
type namedCloser struct {
	closer io.Closer
	name   string
}

// shutdownClosers returns the closers that Shutdown fans out over concurrently.
// Every service with a background worker to join on shutdown must appear here,
// otherwise its worker leaks when the node stops.
func (b *Bee) shutdownClosers() []namedCloser {
	return []namedCloser{
		{b.pssCloser, "pss"},
		{b.gsocCloser, "gsoc"},
		{b.bpsCloser, "bps"},
		{b.pusherCloser, "pusher"},
		{b.pullerCloser, "puller"},
		{b.accountingCloser, "accounting"},
		{b.pullSyncCloser, "pull sync"},
		{b.pushSyncCloser, "push sync"},
		{b.retrievalCloser, "retrieval"},
		{b.hiveCloser, "hive"},
		{b.saludCloser, "salud"},
	}
}

func (b *Bee) Shutdown() error {
	var mErr error

	// if a shutdown is already in process, return here
	b.shutdownMutex.Lock()
	if b.shutdownInProgress {
		b.shutdownMutex.Unlock()
		return ErrShutdownInProgress
	}
	b.shutdownInProgress = true
	b.shutdownMutex.Unlock()

	// halt kademlia while shutting down other
	// components.
	if b.topologyHalter != nil {
		b.topologyHalter.Halt()
	}

	// halt p2p layer from accepting new connections
	// while shutting down other components
	if b.p2pHalter != nil {
		b.p2pHalter.Halt()
	}
	// tryClose is a convenient closure which decrease
	// repetitive io.Closer tryClose procedure.
	tryClose := func(c io.Closer, component string) {
		if c == nil {
			return
		}

		start := time.Now()
		b.logger.Debug("starting shutdown", "component", component)
		defer func() {
			b.logger.Debug("finished shutdown", "component", component, "elapsed", time.Since(start))
		}()
		if err := c.Close(); err != nil {
			mErr = multierror.Append(mErr, fmt.Errorf("%s: %w", component, err))
		}
	}

	tryClose(b.apiCloser, "api")
	// Closing the server leaves hijacked websocket connections open; closing
	// the service tells their handlers to send a close frame and return.
	tryClose(b.apiServiceCloser, "api service")

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var eg errgroup.Group
	if b.apiServer != nil {
		eg.Go(func() error {
			if err := b.apiServer.Shutdown(ctx); err != nil {
				return fmt.Errorf("api server: %w", err)
			}
			return nil
		})
	}
	if err := eg.Wait(); err != nil {
		mErr = multierror.Append(mErr, err)
	}

	// The chunk RPC's calls use the pusher and the store, closed below.
	if b.chunkRPCStop != nil {
		b.chunkRPCStop()
	}

	var wg sync.WaitGroup

	closers := b.shutdownClosers()

	wg.Add(len(closers))
	for _, nc := range closers {
		go func(c io.Closer, name string) {
			defer wg.Done()
			tryClose(c, name)
		}(nc.closer, nc.name)
	}

	b.ctxCancel()
	wg.Wait()

	tryClose(b.p2pService, "p2p server")
	tryClose(b.priceOracleCloser, "price oracle service")

	wg.Add(3)
	go func() {
		defer wg.Done()
		tryClose(b.transactionMonitorCloser, "transaction monitor")
		tryClose(b.transactionCloser, "transaction")
	}()
	go func() {
		defer wg.Done()
		tryClose(b.listenerCloser, "listener")
	}()
	go func() {
		defer wg.Done()
		tryClose(b.postageServiceCloser, "postage service")
	}()

	wg.Wait()

	if b.ethClientCloser != nil {
		b.ethClientCloser()
	}

	tryClose(b.accesscontrolCloser, "accesscontrol")
	tryClose(b.tracerCloser, "tracer")
	tryClose(b.topologyCloser, "topology driver")
	tryClose(b.storageIncetivesCloser, "storage incentives agent")
	tryClose(b.stabilizationDetector, "stabilization detector")
	// close localstore before StateStore to avoid ErrClosed / incomplete flush.
	tryClose(b.localstoreCloser, "localstore")
	tryClose(b.stateStoreCloser, "statestore")
	tryClose(b.stamperStoreCloser, "stamperstore")
	tryClose(b.resolverCloser, "resolver service")

	return mErr
}

var ErrShutdownInProgress = errors.New("shutdown in progress")

func isChainEnabled(o *Options, logger log.Logger) bool {
	if o.NodeMode != FullMode && o.NodeMode != LightMode {
		logger.Info("chain backend disabled - starting in ultra-light mode")
		return false
	}
	logger.Info("chain backend enabled - blockchain functionality available", "node_mode", o.NodeMode)
	return true
}

func validatePublicAddress(addr string) error {
	if addr == "" {
		return nil
	}

	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	if host == "" {
		return errors.New("host is empty")
	}
	if port == "" {
		return errors.New("port is empty")
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return fmt.Errorf("port is not a valid number: %w", err)
	}
	if host == "localhost" {
		return errors.New("localhost is not a valid address")
	}

	ip := net.ParseIP(host)
	if ip != nil {
		if ip.IsLoopback() {
			return errors.New("loopback address is not a valid address")
		}
		if ip.IsPrivate() {
			return errors.New("private address is not a valid address")
		}
		return nil
	}

	idnaValidator := idna.New(
		idna.ValidateLabels(true),
		idna.VerifyDNSLength(true),
		idna.StrictDomainName(true),
		idna.CheckHyphens(true),
	)
	if _, err := idnaValidator.ToASCII(host); err != nil {
		return fmt.Errorf("invalid hostname: %w", err)
	}

	return nil
}

func batchStoreExists(s storage.StateStorer) (bool, error) {
	hasOne := false
	err := s.Iterate("batchstore_", func(key, value []byte) (stop bool, err error) {
		hasOne = true
		return true, err
	})

	return hasOne, err
}

// snapshotSkipReason explains why a postage snapshot would not be replayed, or
// returns an empty string when it would be. rebuild reports that the batch
// store is reset on start anyway (resync or dirty shutdown), so an existing
// store is no reason to skip.
func snapshotSkipReason(batchStoreExists, rebuild bool, mode api.BeeNodeMode) string {
	switch {
	case mode == api.UltraLightMode:
		return "ultra-light node does not sync postage data"
	case batchStoreExists && !rebuild:
		return "batch store already exists; use --resync to rebuild it from the snapshot"
	default:
		return ""
	}
}

// useEmbeddedSnapshot reports whether to rebuild the batch store from the
// embedded snapshot: mainnet, full or light node, and the store will be built
// from scratch (no store yet, or a rebuild wipes it), unless explicitly skipped.
func useEmbeddedSnapshot(skip, batchStoreExists, rebuild bool, networkID uint64, mode api.BeeNodeMode) bool {
	return !skip && snapshotSkipReason(batchStoreExists, rebuild, mode) == "" && networkID == mainnetNetworkID
}

// chooseSnapshotSource picks the snapshot source, if any. A file named by the
// operator wins on any network; skipReason says why it will not be used.
func chooseSnapshotSource(file string, skip, batchStoreExists, rebuild bool, networkID uint64, mode api.BeeNodeMode) (src snapshot.Source, skipReason string) {
	if file != "" {
		if reason := snapshotSkipReason(batchStoreExists, rebuild, mode); reason != "" {
			return nil, reason
		}
		return snapshot.File(file), ""
	}
	if useEmbeddedSnapshot(skip, batchStoreExists, rebuild, networkID, mode) {
		return snapshot.Embedded(archive.Getter{}), ""
	}
	return nil, ""
}
