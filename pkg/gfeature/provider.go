package gfeature

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/open-feature/go-sdk/openfeature"
)

type Mode string

const (
	ModeLocalSnapshot Mode = "local_snapshot"
	ModeRemoteOFREP   Mode = "remote_ofrep"
)

type Config struct {
	Endpoint                 string
	Project                  string // Optional business name with DataWay, snapshot project with a direct Center.
	Environment              string
	ClientToken              string
	APIKey                   string
	TokenSource              TokenSource
	Mode                     Mode
	HTTPClient               *http.Client
	Logger                   *slog.Logger
	RefreshInterval          time.Duration
	Timeout                  time.Duration
	MaxStale                 time.Duration
	MaxPayloadBytes          int64
	MaxSSEEventBytes         int
	RetryInitial             time.Duration
	RetryMax                 time.Duration
	JitterRatio              float64
	DisableJitter            bool
	CacheDir                 string
	InitialSnapshot          *Snapshot
	DisableSSE               bool
	DisableRemoteHealthCheck bool
	// Deprecated: Leave empty. SDK 1.x rejects signing keys.
	TrustedSigningKeys map[string]ed25519.PublicKey
	// Deprecated: Leave false. SDK 1.x accepts checksum-only delivery.
	RequireSignedSnapshots bool
	SnapshotRevisionGuard  SnapshotRevisionGuard
	TrackingHandler        TrackingHandler
	Telemetry              TelemetryConfig
}

func (c Config) matchesScope(s Snapshot) bool {
	return c.Environment == s.Environment && (c.ClientToken != "" || c.Project == s.Project)
}

type Provider struct {
	config       Config
	client       *http.Client
	streamClient *http.Client
	logger       *slog.Logger

	lifecycleMu sync.RWMutex
	// A nil owner represents direct initialization. A composite releases only its own binding.
	owners          map[*childBinding]struct{}
	initialized     bool
	initializing    bool
	initDone        chan struct{}
	closed          bool
	stoppedDirectly bool
	stopDone        chan struct{}
	run             *providerRun
	operations      sync.WaitGroup
	nextOpID        uint64
	activeOps       map[uint64]context.CancelFunc

	mu          sync.RWMutex
	refreshGate chan struct{}
	// Serializes application of snapshot GETs and SSE authorization failures.
	snapshotCommit sync.Mutex
	cacheState     snapshotCacheState
	cacheFault     bool
	generation     uint64
	empty          bool
	blocked        bool
	revoked        bool
	randomMu       sync.Mutex
	snapshot       *Snapshot
	loadedAt       time.Time
	lastRefresh    time.Time
	stale          bool
	source         SnapshotSource
	lastError      string
	lastErrorAt    time.Time
	lastErrorOp    string
	sseUp          bool
	lastSSEAt      time.Time

	events          chan openfeature.Event
	eventsRequested bool
	random          *rand.Rand
	telemetry       *telemetryRuntime
	hook            openfeature.Hook
}

func NewProvider(config Config) (*Provider, error) {
	if config.RequireSignedSnapshots || len(config.TrustedSigningKeys) != 0 {
		return nil, fmt.Errorf("snapshot signing is disabled")
	}
	var initialSnapshot *Snapshot
	if config.Mode == "" {
		config.Mode = ModeLocalSnapshot
	}
	if config.Mode != ModeLocalSnapshot && config.Mode != ModeRemoteOFREP {
		return nil, fmt.Errorf("unsupported provider mode %q", config.Mode)
	}
	var err error
	config.Endpoint, err = normalizeEndpoint(config.Endpoint)
	if err != nil {
		return nil, err
	}
	if config.Timeout <= 0 {
		config.Timeout = 2 * time.Second
	}
	if config.ClientToken != "" {
		if config.Endpoint == "" {
			return nil, fmt.Errorf("DataWay requires endpoint")
		}
		if config.APIKey != "" || config.TokenSource != nil || strings.ContainsAny(config.ClientToken, "\r\n") {
			return nil, fmt.Errorf("invalid or conflicting DataWay credentials")
		}
		if config.CacheDir != "" {
			digest := sha256.Sum256([]byte(config.Endpoint + "\x00" + config.ClientToken))
			config.CacheDir = filepath.Join(config.CacheDir, fmt.Sprintf("dataway-%x", digest))
		}
		config.Endpoint += "/v1/gfeature"
	} else if config.Endpoint != "" && config.CacheDir != "" {
		digest := sha256.Sum256([]byte(config.Endpoint + "\x00" + config.APIKey))
		config.CacheDir = filepath.Join(config.CacheDir, fmt.Sprintf("direct-%x", digest))
	}
	if config.Environment == "" {
		return nil, fmt.Errorf("environment is required")
	}
	if config.Project == "" && config.ClientToken == "" {
		return nil, fmt.Errorf("project is required for direct Center access")
	}
	if (config.Project != "" && !validPathSegment(config.Project)) || !validPathSegment(config.Environment) {
		return nil, fmt.Errorf("project and environment must not be dot segments or contain control characters")
	}
	if config.RefreshInterval <= 0 {
		config.RefreshInterval = 30 * time.Second
	}
	if config.MaxStale <= 0 {
		config.MaxStale = 6 * time.Hour
	}
	if config.MaxPayloadBytes == 0 {
		config.MaxPayloadBytes = 8 << 20
	}
	if config.MaxPayloadBytes < 1024 {
		return nil, fmt.Errorf("max payload bytes must be at least 1024")
	}
	if config.MaxPayloadBytes > 1<<30 {
		return nil, fmt.Errorf("max payload bytes must not exceed 1 GiB")
	}
	if config.MaxSSEEventBytes == 0 {
		config.MaxSSEEventBytes = 1 << 20
	}
	if config.MaxSSEEventBytes < 1024 {
		return nil, fmt.Errorf("max SSE event bytes must be at least 1024")
	}
	if config.MaxSSEEventBytes > 16<<20 {
		return nil, fmt.Errorf("max SSE event bytes must not exceed 16 MiB")
	}
	if config.RetryInitial <= 0 {
		config.RetryInitial = 500 * time.Millisecond
	}
	if config.RetryMax <= 0 {
		config.RetryMax = 30 * time.Second
	}
	if config.RetryMax < config.RetryInitial {
		return nil, fmt.Errorf("retry max must be at least retry initial")
	}
	if config.DisableJitter {
		config.JitterRatio = 0
	} else if config.JitterRatio == 0 {
		config.JitterRatio = 0.2
	}
	if math.IsNaN(config.JitterRatio) || math.IsInf(config.JitterRatio, 0) || config.JitterRatio < 0 || config.JitterRatio > 1 {
		return nil, fmt.Errorf("jitter ratio must be between 0 and 1")
	}
	if config.Mode == ModeLocalSnapshot && config.Endpoint == "" && config.InitialSnapshot == nil && config.CacheDir == "" {
		return nil, fmt.Errorf("local snapshot mode requires endpoint, initial snapshot, or cache directory")
	}
	if config.Mode == ModeRemoteOFREP && config.Endpoint == "" {
		return nil, fmt.Errorf("remote OFREP mode requires endpoint")
	}
	if config.Mode == ModeRemoteOFREP && config.SnapshotRevisionGuard != nil {
		return nil, fmt.Errorf("snapshot revision guard is only supported in local snapshot mode")
	}
	if config.InitialSnapshot != nil {
		if err := validateProviderSnapshot(*config.InitialSnapshot, config); err != nil {
			return nil, fmt.Errorf("initial snapshot: %w", err)
		}
		if !config.matchesScope(*config.InitialSnapshot) {
			return nil, fmt.Errorf("initial snapshot scope mismatch (project %q, environment %q)", config.InitialSnapshot.Project, config.InitialSnapshot.Environment)
		}
		cloned, err := cloneSnapshotJSON(*config.InitialSnapshot)
		if err != nil {
			return nil, fmt.Errorf("clone initial snapshot: %w", err)
		}
		if err := validateProviderSnapshot(cloned, config); err != nil {
			return nil, fmt.Errorf("cloned initial snapshot: %w", err)
		}
		initialSnapshot = &cloned
		config.InitialSnapshot = nil
	}
	client := secureHTTPClient(config.HTTPClient, config.Timeout)
	streamClient := *client
	streamClient.Timeout = 0
	logger := config.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	telemetry, err := newTelemetry(config.Telemetry, config.Project, config.Environment, config.Mode, logger)
	if err != nil {
		return nil, err
	}
	provider := &Provider{
		config:       config,
		client:       client,
		streamClient: &streamClient,
		logger:       logger,
		refreshGate:  make(chan struct{}, 1),
		events:       make(chan openfeature.Event, 16),
		random:       rand.New(rand.NewSource(time.Now().UnixNano())),
		telemetry:    telemetry,
	}
	if telemetry != nil {
		provider.hook = &providerHook{telemetry: telemetry}
	}
	if initialSnapshot != nil {
		provider.snapshot = initialSnapshot
		provider.loadedAt = time.Now()
		provider.source = SnapshotSourceInitial
	}
	return provider, nil
}

func (p *Provider) Metadata() openfeature.Metadata {
	return openfeature.Metadata{Name: "gfeature"}
}

func (p *Provider) Hooks() []openfeature.Hook {
	if p.hook == nil {
		return nil
	}
	return []openfeature.Hook{p.hook}
}

func (p *Provider) Init(evaluationContext openfeature.EvaluationContext) error {
	return p.InitWithContext(context.Background(), evaluationContext)
}

func (p *Provider) Shutdown() {
	_ = p.ShutdownWithContext(context.Background())
}

func (p *Provider) EventChannel() <-chan openfeature.Event {
	p.lifecycleMu.Lock()
	p.eventsRequested = true
	p.lifecycleMu.Unlock()
	return p.events
}

func validateProviderSnapshot(snapshot Snapshot, config Config) error {
	if err := snapshot.Validate(); err != nil {
		return err
	}
	return snapshot.VerifyIntegrity(config.TrustedSigningKeys, config.RequireSignedSnapshots)
}
