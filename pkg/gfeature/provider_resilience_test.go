package gfeature

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/open-feature/go-sdk/openfeature"
)

type sseRoundTripper func(*http.Request) (*http.Response, error)

func (roundTrip sseRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	return roundTrip(request)
}

func TestSSEHandshakeHonorsRequestTimeout(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		close(started)
		<-request.Context().Done()
	}))
	defer server.Close()
	snapshot := testSnapshot()
	provider, err := newTestProvider(Config{
		Endpoint: server.URL, Project: snapshot.Project, Environment: snapshot.Environment,
		InitialSnapshot: &snapshot, Timeout: 20 * time.Millisecond, DisableSSE: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	startedAt := time.Now()
	_, err = provider.consumeSSE(context.Background())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("consumeSSE() error = %v", err)
	}
	if elapsed := time.Since(startedAt); elapsed > 500*time.Millisecond {
		t.Fatalf("SSE handshake ignored timeout and took %s", elapsed)
	}
	select {
	case <-started:
	default:
		t.Fatal("SSE handshake never reached the server")
	}
}

func TestSSEEventLimitCountsEmptyDataLines(t *testing.T) {
	snapshot := testSnapshot()
	client := &http.Client{Transport: sseRoundTripper(func(request *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     "200 OK",
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(strings.Repeat("data:\n", 1025))),
			Request:    request,
		}, nil
	})}
	provider, err := newTestProvider(Config{
		Endpoint:         "https://flags.example.test",
		Project:          snapshot.Project,
		Environment:      snapshot.Environment,
		InitialSnapshot:  &snapshot,
		HTTPClient:       client,
		DisableSSE:       true,
		MaxSSEEventBytes: 1024,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.consumeSSE(context.Background()); err == nil || !strings.Contains(err.Error(), "SSE event exceeds configured limit") {
		t.Fatalf("consume SSE error = %v", err)
	}
}

func TestProviderRejectsNotModifiedWithoutSnapshot(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusNotModified)
	}))
	defer server.Close()
	provider, err := newTestProvider(Config{
		Endpoint:    server.URL,
		Project:     "checkout",
		Environment: "test",
		DisableSSE:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.Init(openfeature.EvaluationContext{}); err == nil {
		t.Fatal("Init() accepted 304 without a current snapshot")
	} else {
		var initError *openfeature.ProviderInitError
		if !errors.As(err, &initError) || initError.ErrorCode != openfeature.ProviderNotReadyCode {
			t.Fatalf("Init() error = %T %v", err, err)
		}
	}
}

func TestCacheOnlyProviderEnforcesGeneratedAgeBeforeFileAge(t *testing.T) {
	directory := t.TempDir()
	snapshot := testSnapshot()
	snapshot.GeneratedAt = time.Now().Add(-2 * time.Hour).Format(time.RFC3339)
	snapshot = withSnapshotChecksum(t, snapshot)
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, cacheName(snapshot.Project, snapshot.Environment))
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	provider, err := newTestProvider(Config{
		Project:     snapshot.Project,
		Environment: snapshot.Environment,
		CacheDir:    directory,
		MaxStale:    time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.Init(openfeature.EvaluationContext{}); err != nil {
		t.Fatal(err)
	}
	defer provider.Shutdown()
	diagnostics := provider.Diagnostics()
	if diagnostics.State != ProviderStateStale || diagnostics.SnapshotSource != SnapshotSourceCache {
		t.Fatalf("cache diagnostics = %#v", diagnostics)
	}
	resolution := provider.BooleanEvaluation(context.Background(), "checkout.v2", false, openfeature.FlattenedContext{"plan": "pro"})
	if resolution.Value || resolution.ProviderResolutionDetail.ResolutionDetail().ErrorCode != openfeature.GeneralCode {
		t.Fatalf("expired cache resolution = %#v", resolution)
	}
}

func TestVerifiedSnapshotRepairsRejectedCache(t *testing.T) {
	directory := t.TempDir()
	snapshot := testSnapshot()
	provider, err := newTestProvider(Config{Project: snapshot.Project, Environment: snapshot.Environment, CacheDir: directory})
	if err != nil {
		t.Fatal(err)
	}
	corrupt := filepath.Join(directory, cacheName(snapshot.Project, snapshot.Environment)+".revision-99-"+strings.Repeat("0", 64)+".json")
	if err := os.WriteFile(corrupt, []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}

	wrongScope := snapshot
	wrongScope.Project = "other"
	provider.saveCache(withSnapshotChecksum(t, wrongScope))
	if _, err := os.Stat(corrupt); err != nil {
		t.Fatalf("rejected candidate modified cache: %v", err)
	}

	snapshot.Revision = 4
	snapshot.ETag = "snapshot-4"
	snapshot = withSnapshotChecksum(t, snapshot)
	provider.saveCache(snapshot)
	if _, err := os.Stat(corrupt); !os.IsNotExist(err) {
		t.Fatalf("rejected cache was retained: %v", err)
	}
	if cached := provider.snapshotFromCache(context.Background()); cached == nil || cached.Revision != 4 {
		t.Fatalf("repaired cache = %#v", cached)
	}
}

func TestCacheRepairFailsClosedOnOperationalReadError(t *testing.T) {
	directory := t.TempDir()
	snapshot := testSnapshot()
	provider, err := newTestProvider(Config{Project: snapshot.Project, Environment: snapshot.Environment, CacheDir: directory})
	if err != nil {
		t.Fatal(err)
	}
	legacyPath := filepath.Join(directory, cacheName(snapshot.Project, snapshot.Environment))
	if err := os.Mkdir(legacyPath, 0o700); err != nil {
		t.Fatal(err)
	}

	provider.saveCache(withSnapshotChecksum(t, snapshot))
	if info, err := os.Stat(legacyPath); err != nil || !info.IsDir() {
		t.Fatalf("operational cache error was overwritten: info=%v err=%v", info, err)
	}
	if versions, err := cacheVersions(provider.config); err != nil || len(versions) != 0 {
		t.Fatalf("cache versions after operational error = %#v, err=%v", versions, err)
	}
}

func TestChecksumSnapshotReplacesLegacySignedCache(t *testing.T) {
	directory := t.TempDir()
	snapshot := testSnapshot()
	legacyPath := filepath.Join(directory, cacheName(snapshot.Project, snapshot.Environment))
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := snapshot.Seal("legacy", key); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	provider, err := newTestProvider(Config{
		Project: snapshot.Project, Environment: snapshot.Environment, CacheDir: directory,
	})
	if err != nil {
		t.Fatal(err)
	}
	snapshot.Revision = 4
	snapshot.ETag = "snapshot-4"
	if err := snapshot.Seal("", nil); err != nil {
		t.Fatal(err)
	}

	provider.saveCache(snapshot)
	if _, err := os.Stat(legacyPath); !os.IsNotExist(err) {
		t.Fatalf("untrusted legacy cache was retained: %v", err)
	}
	if cached := provider.snapshotFromCache(context.Background()); cached == nil || cached.Revision != 4 {
		t.Fatalf("repaired checksum cache = %#v", cached)
	}
}

func TestSharedCacheNeverLetsOlderRevisionReplaceNewer(t *testing.T) {
	directory := t.TempDir()
	newer := testSnapshot()
	newer.Revision = 3
	newer.ETag = "snapshot-3"
	newer = withSnapshotChecksum(t, newer)
	legacy, err := json.Marshal(newer)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, cacheName(newer.Project, newer.Environment)), legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	provider, err := newTestProvider(Config{Project: newer.Project, Environment: newer.Environment, CacheDir: directory})
	if err != nil {
		t.Fatal(err)
	}
	legacyInfo, err := os.Stat(filepath.Join(directory, cacheName(newer.Project, newer.Environment)))
	if err != nil {
		t.Fatal(err)
	}
	older := newer
	older.Revision = 2
	older.ETag = "snapshot-2"
	older = withSnapshotChecksum(t, older)
	provider.saveCache(newer)
	if _, _, revision, err := newestVersionedCachePath(provider.config); err != nil || revision != 3 {
		t.Fatalf("same-revision save did not anchor legacy cache: revision=%d err=%v", revision, err)
	}
	olderPayload, err := json.Marshal(older)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, cacheName(newer.Project, newer.Environment)), olderPayload, 0o600); err != nil {
		t.Fatal(err)
	}
	if cached := provider.snapshotFromCache(context.Background()); cached == nil || cached.Revision != 3 {
		t.Fatalf("cache revision after old write = %#v", cached)
	}
	provider.mu.RLock()
	loadedAt := provider.loadedAt
	provider.mu.RUnlock()
	wantLoadedAt := time.UnixMilli(legacyInfo.ModTime().UnixMilli())
	if !loadedAt.Equal(wantLoadedAt) {
		t.Fatalf("legacy anchor refreshed cache age: got %s want %s", loadedAt, wantLoadedAt)
	}

	revision4 := newer
	revision4.Revision = 4
	revision4.ETag = "snapshot-4"
	revision4 = withSnapshotChecksum(t, revision4)
	revision5 := newer
	revision5.Revision = 5
	revision5.ETag = "snapshot-5"
	revision5 = withSnapshotChecksum(t, revision5)
	var writers sync.WaitGroup
	writers.Add(2)
	go func() { defer writers.Done(); provider.saveCache(revision4) }()
	go func() { defer writers.Done(); provider.saveCache(revision5) }()
	writers.Wait()
	if cached := provider.snapshotFromCache(context.Background()); cached == nil || cached.Revision != 5 {
		t.Fatalf("cache revision after concurrent writes = %#v", cached)
	}

	legacy6 := newer
	legacy6.Revision = 6
	legacy6.ETag = "snapshot-6"
	legacy6 = withSnapshotChecksum(t, legacy6)
	legacyPayload, err := json.Marshal(legacy6)
	if err != nil {
		t.Fatal(err)
	}
	legacyPath := filepath.Join(directory, cacheName(newer.Project, newer.Environment))
	if err := os.WriteFile(legacyPath, legacyPayload, 0o600); err != nil {
		t.Fatal(err)
	}
	provider.saveCache(revision5)
	if cached := provider.snapshotFromCache(context.Background()); cached == nil || cached.Revision != 6 {
		t.Fatalf("cache ignored higher legacy revision = %#v", cached)
	}
	if _, err := os.Stat(legacyPath); err != nil {
		t.Fatalf("versioned writer removed rolling-upgrade legacy cache: %v", err)
	}

	revision7 := newer
	revision7.Revision = 7
	revision7.ETag = "snapshot-7"
	revision7 = withSnapshotChecksum(t, revision7)
	provider.saveCache(revision7)
	selectedPath, selectedFingerprint, _, err := newestVersionedCachePath(provider.config)
	if err != nil {
		t.Fatal(err)
	}
	revision8 := newer
	revision8.Revision = 8
	revision8.ETag = "snapshot-8"
	revision8 = withSnapshotChecksum(t, revision8)
	provider.saveCache(revision8)
	if _, _, err := provider.readCacheSnapshot(selectedPath, selectedFingerprint); !os.IsNotExist(err) {
		t.Fatalf("old selected cache path error = %v, want not exist", err)
	}
	if cached := provider.snapshotFromCache(context.Background()); cached == nil || cached.Revision != 8 {
		t.Fatalf("cache did not recover after selected version cleanup = %#v", cached)
	}
}

func TestCollidingLegacyScopesRetainIndependentCaches(t *testing.T) {
	directory := t.TempDir()
	var providers []*Provider
	for index, scope := range [][2]string{{"sales-eu", "prod"}, {"sales", "eu-prod"}} {
		candidate := testSnapshot()
		candidate.Project, candidate.Environment, candidate.Revision = scope[0], scope[1], int64(index+1)
		p, err := newTestProvider(Config{Project: scope[0], Environment: scope[1], CacheDir: directory})
		if err != nil {
			t.Fatal(err)
		}
		p.saveCache(withSnapshotChecksum(t, candidate))
		providers = append(providers, p)
	}
	for i, p := range providers {
		if s := p.snapshotFromCache(context.Background()); s == nil || s.Revision != int64(i+1) {
			t.Fatalf("scope %d restored %v", i, s)
		}
	}
}

func TestConcurrentFirstAnchorKeepsOldestObservedCacheAge(t *testing.T) {
	directory := t.TempDir()
	snapshot := withSnapshotChecksum(t, testSnapshot())
	legacyPath := filepath.Join(directory, cacheName(snapshot.Project, snapshot.Environment))
	payload, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-2 * time.Hour).Truncate(time.Millisecond)
	newTime := time.Now().Add(-10 * time.Minute).Truncate(time.Millisecond)
	if err := os.Chtimes(legacyPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	provider, err := newTestProvider(Config{Project: snapshot.Project, Environment: snapshot.Environment, CacheDir: directory})
	if err != nil {
		t.Fatal(err)
	}
	oldSnapshot, observedOldTime, err := provider.newestCacheSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(legacyPath, newTime, newTime); err != nil {
		t.Fatal(err)
	}
	newSnapshot, observedNewTime, err := provider.newestCacheSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.publishCacheVersion(newSnapshot, observedNewTime); err != nil {
		t.Fatal(err)
	}
	if err := provider.publishCacheVersion(oldSnapshot, observedOldTime); err != nil {
		t.Fatal(err)
	}
	_, loadedAt, err := provider.newestCacheSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if !loadedAt.Equal(oldTime) {
		t.Fatalf("concurrent anchor refreshed cache age: got %s want %s", loadedAt, oldTime)
	}
}

func TestCacheSelectionIsRecheckedAfterCleanup(t *testing.T) {
	directory := t.TempDir()
	revision7 := withSnapshotChecksum(t, testSnapshot())
	provider, err := newTestProvider(Config{Project: revision7.Project, Environment: revision7.Environment, CacheDir: directory})
	if err != nil {
		t.Fatal(err)
	}
	provider.saveCache(revision7)
	selectedPath, fingerprint, revision, err := newestVersionedCachePath(provider.config)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := os.Open(selectedPath)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()

	revision8 := revision7
	revision8.Revision = 8
	revision8.ETag = "snapshot-8"
	revision8 = withSnapshotChecksum(t, revision8)
	provider.saveCache(revision8)
	payload, err := io.ReadAll(opened)
	if err != nil {
		t.Fatal(err)
	}
	var stale Snapshot
	if err := json.Unmarshal(payload, &stale); err != nil {
		t.Fatal(err)
	}
	if stale.Revision != 7 {
		t.Fatalf("opened stale cache revision = %d", stale.Revision)
	}
	current, err := cacheSelectionCurrent(provider.config, selectedPath, fingerprint, revision)
	if err != nil {
		t.Fatal(err)
	}
	if current {
		t.Fatal("cleaned cache selection still reported current")
	}
	if cached := provider.snapshotFromCache(context.Background()); cached == nil || cached.Revision != 8 {
		t.Fatalf("cache did not reselect revision 8: %#v", cached)
	}
}

func TestVersionedCacheRejectsRevisionFilenameMismatch(t *testing.T) {
	directory := t.TempDir()
	snapshot := testSnapshot()
	snapshot.Revision = 3
	snapshot.ETag = "snapshot-3"
	snapshot = withSnapshotChecksum(t, snapshot)
	provider, err := newTestProvider(Config{Project: snapshot.Project, Environment: snapshot.Environment, CacheDir: directory})
	if err != nil {
		t.Fatal(err)
	}
	fingerprint, err := snapshotCacheFingerprint(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	name := cacheName(snapshot.Project, snapshot.Environment) + ".revision-99-" + fingerprint + ".json"
	if err := os.WriteFile(filepath.Join(directory, name), payload, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := provider.newestCacheSnapshot(); err == nil || !strings.Contains(err.Error(), "revision filename mismatch") {
		t.Fatalf("newestCacheSnapshot() error = %v", err)
	}
}

func TestChangedFlagKeysIncludesSegmentConsumers(t *testing.T) {
	current := testSnapshot()
	current.Segments = map[string]Segment{"beta": {Key: "beta", Included: []string{"user-1"}}}
	flag := current.Flags["checkout.v2"]
	flag.Rules = []Rule{{ID: "beta", Segment: "beta", Serve: &Serve{Variant: "on"}}}
	current.Flags[flag.Key] = flag
	next, err := cloneSnapshotJSON(current)
	if err != nil {
		t.Fatal(err)
	}
	segment := next.Segments["beta"]
	segment.Included = []string{"user-2"}
	next.Segments[segment.Key] = segment
	if got := changedFlagKeys(&current, &next); !reflect.DeepEqual(got, []string{"checkout.v2"}) {
		t.Fatalf("changed flag keys = %#v", got)
	}
}

func TestChangedFlagKeysIncludesTransitivePrerequisiteDependents(t *testing.T) {
	current := testSnapshot()
	current.Flags["dependent"] = Flag{
		Key: "dependent", Type: TypeBoolean, Enabled: true, OffVariant: "off",
		Variants:      map[string]any{"on": true, "off": false},
		Prerequisites: []Prerequisite{{FlagKey: "checkout.v2", Variant: "on"}},
		Rules:         []Rule{{ID: "serve", Serve: &Serve{Variant: "on"}}},
	}
	current.Flags["transitive"] = Flag{
		Key: "transitive", Type: TypeBoolean, Enabled: true, OffVariant: "off",
		Variants:      map[string]any{"on": true, "off": false},
		Prerequisites: []Prerequisite{{FlagKey: "dependent", Variant: "on"}},
		Rules:         []Rule{{ID: "serve", Serve: &Serve{Variant: "on"}}},
	}
	next, err := cloneSnapshotJSON(current)
	if err != nil {
		t.Fatal(err)
	}
	base := next.Flags["checkout.v2"]
	base.Metadata = map[string]any{"changed": true}
	next.Flags[base.Key] = base
	if got := changedFlagKeys(&current, &next); !reflect.DeepEqual(got, []string{"checkout.v2", "dependent", "transitive"}) {
		t.Fatalf("changed flag keys = %v", got)
	}
}
