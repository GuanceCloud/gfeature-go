package gfeature

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/open-feature/go-sdk/openfeature"
)

type invalidationRevisionGuard func(context.Context, SnapshotCheckpoint) error

func (guard invalidationRevisionGuard) CheckAndAdvance(ctx context.Context, checkpoint SnapshotCheckpoint) error {
	return guard(ctx, checkpoint)
}

func TestEvaluationRejectsSharedRevocationBeforeNextRefresh(t *testing.T) {
	snapshot := testSnapshot()
	config := Config{
		Endpoint: "https://flags.example.test", Project: snapshot.Project, Environment: snapshot.Environment,
		CacheDir: t.TempDir(), APIKey: "same-binding", InitialSnapshot: &snapshot, DisableSSE: true,
		HTTPClient: &http.Client{Transport: sseRoundTripper(func(*http.Request) (*http.Response, error) {
			payload := io.NopCloser(strings.NewReader(`{"errorCode":"FORBIDDEN"}`))
			return &http.Response{StatusCode: http.StatusForbidden, Body: payload}, nil
		})},
	}
	reader, err := newTestProvider(config)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := newTestProvider(config)
	if err != nil {
		t.Fatal(err)
	}
	reader.initialized = true
	if result, _ := reader.resolveRaw(context.Background(), "checkout", false, nil); result.ErrorCode == ErrorProviderNotReady {
		t.Fatalf("initial snapshot unavailable: %+v", result)
	}
	if err := writer.refresh(context.Background()); err == nil || !strings.Contains(err.Error(), "FORBIDDEN") {
		t.Fatalf("revoke shared cache: %v", err)
	}
	if result, _ := reader.resolveRaw(context.Background(), "checkout", false, nil); result.ErrorCode != ErrorProviderNotReady {
		t.Fatalf("evaluation with revoked snapshot = %+v", result)
	}
}

func TestLateSSEAuthorizationFailureCannotDiscardConfirmedSnapshot(t *testing.T) {
	snapshot := testSnapshot()
	config := Config{
		Endpoint: "https://flags.example.test", Project: snapshot.Project, Environment: snapshot.Environment,
		CacheDir: t.TempDir(), APIKey: "same-binding", InitialSnapshot: &snapshot, DisableSSE: true,
		HTTPClient: &http.Client{Transport: sseRoundTripper(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusNotModified, Body: http.NoBody}, nil
		})},
	}
	provider, err := newTestProvider(config)
	if err != nil {
		t.Fatal(err)
	}
	handshake, err := provider.snapshotRequestState()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := provider.refresh(ctx); err != nil {
		t.Fatalf("confirm snapshot: %v", err)
	}
	if err := provider.applySnapshotRevocation(ctx, handshake, errors.New("late SSE rejection"), true); !errors.Is(err, errSupersededSnapshotRequest) {
		t.Fatalf("late SSE rejection = %v", err)
	}
	if current := provider.currentSnapshot(); current == nil || current.Revision != snapshot.Revision {
		t.Fatalf("confirmed snapshot was discarded: %#v", current)
	}
}

func TestSharedRevocationWhileRevisionGuardIsRunning(t *testing.T) {
	for _, source := range []string{"network", "cache"} {
		t.Run(source, func(t *testing.T) {
			snapshot := withSnapshotChecksum(t, testSnapshot())
			body, err := json.Marshal(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			client := func(status int, payload string) *http.Client {
				return &http.Client{Transport: sseRoundTripper(func(*http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(payload))}, nil
				})}
			}
			entered := make(chan struct{})
			released := make(chan struct{})
			release := sync.OnceFunc(func() { close(released) })
			defer release()
			config := Config{
				Endpoint: "https://flags.example.test", Project: snapshot.Project, Environment: snapshot.Environment,
				CacheDir: t.TempDir(), APIKey: "same-binding", DisableSSE: true, Timeout: 5 * time.Second,
				HTTPClient: client(http.StatusOK, string(body)),
				SnapshotRevisionGuard: invalidationRevisionGuard(func(ctx context.Context, _ SnapshotCheckpoint) error {
					close(entered)
					select {
					case <-released:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				}),
			}
			reader, err := newTestProvider(config)
			if err != nil {
				t.Fatal(err)
			}
			config.SnapshotRevisionGuard = nil
			config.HTTPClient = client(http.StatusForbidden, `{"errorCode":"FORBIDDEN"}`)
			writer, err := newTestProvider(config)
			if err != nil {
				t.Fatal(err)
			}
			writer.saveCache(snapshot)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			finished := make(chan error, 1)
			go func() {
				if source == "network" {
					finished <- reader.refresh(ctx)
				} else if cached := reader.snapshotFromCache(ctx); cached != nil {
					finished <- fmt.Errorf("cache reused snapshot revision %d", cached.Revision)
				} else {
					finished <- nil
				}
			}()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("revision guard did not start")
			}
			if err := writer.refresh(ctx); err == nil || !strings.Contains(err.Error(), "FORBIDDEN") {
				t.Fatalf("revoke shared cache: %v", err)
			}
			release()
			select {
			case err := <-finished:
				if source == "network" && !errors.Is(err, errSupersededSnapshotRequest) || source == "cache" && err != nil {
					t.Fatalf("%s snapshot result = %v", source, err)
				}
			case <-ctx.Done():
				t.Fatal("revision guard did not finish")
			}
			if current := reader.currentSnapshot(); current != nil || !reader.blocked {
				t.Fatalf("old %s snapshot = %#v (blocked=%t)", source, current, reader.blocked)
			}
		})
	}
}

func TestSnapshotRevocationInvalidatesMemoryDiskAndRestart(t *testing.T) {
	for _, denial := range []struct {
		status int
		code   string
	}{{http.StatusUnauthorized, "UNAUTHENTICATED"}, {http.StatusForbidden, "FORBIDDEN"}} {
		for _, dataWay := range []bool{false, true} {
			name := "direct"
			if dataWay {
				name = "dataway"
			}
			t.Run(fmt.Sprintf("%s/%s", name, denial.code), func(t *testing.T) {
				snapshot := testSnapshot()
				if err := snapshot.Seal("", nil); err != nil {
					t.Fatal(err)
				}
				var recoverAccess atomic.Bool
				server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
					if dataWay {
						if request.URL.Path != "/v1/gfeature/snapshot" || request.URL.Query().Get("project") != snapshot.Project ||
							request.URL.Query().Get("environment") != snapshot.Environment || request.URL.Query().Get("to_headless") != "true" {
							t.Errorf("DataWay request = %s?%s", request.URL.Path, request.URL.RawQuery)
						}
					} else if request.URL.Path != "/api/v1/runtime/projects/checkout/environments/test/snapshot" {
						t.Errorf("direct snapshot path = %s", request.URL.Path)
					}
					if request.Header.Get("X-Token") == "" {
						t.Error("snapshot request omitted X-Token")
					}
					writer.Header().Set("Content-Type", "application/json")
					if recoverAccess.Load() {
						if etag := request.Header.Get("If-None-Match"); etag != "" {
							t.Errorf("re-authorized request reused revoked ETag %q", etag)
						}
						_ = json.NewEncoder(writer).Encode(snapshot)
						return
					}
					writer.WriteHeader(denial.status)
					_, _ = fmt.Fprintf(writer, `{"errorCode":%q}`, denial.code)
				}))
				defer server.Close()

				cacheDir := t.TempDir()
				config := Config{
					Endpoint: server.URL, Project: snapshot.Project, Environment: snapshot.Environment,
					CacheDir: cacheDir, InitialSnapshot: &snapshot, DisableSSE: true,
				}
				if dataWay {
					config.ClientToken = "workspace-client-token"
				} else {
					config.APIKey = "workspace-server-token"
				}
				provider, err := newTestProvider(config)
				if err != nil {
					t.Fatal(err)
				}
				provider.saveCache(snapshot)
				if len(mustCacheVersions(t, provider.config)) != 1 {
					t.Fatal("signed cache was not written before revocation")
				}
				if err := provider.refresh(context.Background()); err == nil || !strings.Contains(err.Error(), denial.code) {
					t.Fatalf("refresh error = %v", err)
				}
				if provider.currentSnapshot() != nil || !provider.revoked || !provider.blocked {
					t.Fatalf("revoked provider state: snapshot=%#v revoked=%v blocked=%v", provider.currentSnapshot(), provider.revoked, provider.blocked)
				}
				if versions := mustCacheVersions(t, provider.config); len(versions) != 0 {
					t.Fatalf("revoked disk cache still has versions: %#v", versions)
				}

				config.InitialSnapshot = nil
				restarted, err := newTestProvider(config)
				if err != nil {
					t.Fatal(err)
				}
				if cached := restarted.snapshotFromCache(context.Background()); cached != nil {
					t.Fatalf("restart restored revoked snapshot revision %d", cached.Revision)
				}
				if restarted.cacheState.epoch == "" {
					t.Fatal("restart did not load the persisted authorization invalidation")
				}
				recoverAccess.Store(true)
				if err := provider.refresh(context.Background()); err != nil {
					t.Fatalf("refresh after authorization recovery = %v", err)
				}
				if current := provider.currentSnapshot(); current == nil || current.Revision != snapshot.Revision {
					t.Fatalf("re-authorized full snapshot = %#v", current)
				}
			})
		}
	}
}

func TestSSEAuthorizationRevocationInvalidatesSnapshot(t *testing.T) {
	snapshot := withSnapshotChecksum(t, testSnapshot())
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/api/v1/runtime/projects/checkout/environments/test/events" {
			t.Errorf("SSE path = %s", request.URL.Path)
		}
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusForbidden)
		_, _ = writer.Write([]byte(`{"errorCode":"FORBIDDEN"}`))
	}))
	defer server.Close()
	config := Config{
		Endpoint: server.URL, Project: snapshot.Project, Environment: snapshot.Environment,
		APIKey: "workspace-server-token", CacheDir: t.TempDir(), DisableSSE: true,
	}
	provider, err := newTestProvider(config)
	if err != nil {
		t.Fatal(err)
	}
	provider.mu.Lock()
	provider.snapshot = &snapshot
	provider.mu.Unlock()
	provider.saveCache(snapshot)
	if _, err := provider.consumeSSE(context.Background()); err == nil || !strings.Contains(err.Error(), "FORBIDDEN") {
		t.Fatalf("consumeSSE() error = %v", err)
	}
	if provider.currentSnapshot() != nil || !provider.revoked || !provider.blocked {
		t.Fatalf("SSE revocation state: snapshot=%#v revoked=%v blocked=%v", provider.currentSnapshot(), provider.revoked, provider.blocked)
	}
	if versions := mustCacheVersions(t, provider.config); len(versions) != 0 {
		t.Fatalf("SSE revocation left cache versions: %#v", versions)
	}
}

func TestEmptyViewRevisionInvalidatesOldCacheAcrossRestart(t *testing.T) {
	old := withSnapshotChecksum(t, testSnapshot())
	newer := old
	newer.Revision, newer.ETag = 9, "snapshot-9"
	newer = withSnapshotChecksum(t, newer)
	var response atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch response.Load() {
		case 0:
			writer.WriteHeader(http.StatusNotFound)
			_, _ = writer.Write([]byte(`{"errorCode":"VIEW_EMPTY","metadata":{"revision":8}}`))
		case 1:
			_ = json.NewEncoder(writer).Encode(old)
		default:
			_ = json.NewEncoder(writer).Encode(newer)
		}
	}))
	defer server.Close()

	cacheDir := t.TempDir()
	config := Config{Endpoint: server.URL, Project: old.Project, Environment: old.Environment, CacheDir: cacheDir, DisableSSE: true}
	provider, err := newTestProvider(config)
	if err != nil {
		t.Fatal(err)
	}
	provider.saveCache(old)
	if err := provider.refresh(context.Background()); err != nil {
		t.Fatalf("empty-view refresh error = %v", err)
	}
	if cached := provider.currentSnapshot(); cached != nil || !provider.empty || provider.Diagnostics().Revision != 8 {
		t.Fatalf("empty-view state: snapshot=%#v empty=%v diagnostics=%#v", cached, provider.empty, provider.Diagnostics())
	}

	// Recreate an old cache file as if an older process finished writing after
	// the empty-view marker was committed. The marker must still win on restart.
	legacyPath := filepath.Join(provider.config.CacheDir, cacheName(old.Project, old.Environment))
	payload, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	restarted, err := newTestProvider(config)
	if err != nil {
		t.Fatal(err)
	}
	if cached := restarted.snapshotFromCache(context.Background()); cached != nil {
		t.Fatalf("restart restored revision %d below persisted empty-view revision", cached.Revision)
	}
	if restarted.cacheState.emptyRevision != 8 {
		t.Fatalf("persisted empty revision = %d, want 8", restarted.cacheState.emptyRevision)
	}

	response.Store(1)
	if err := restarted.refresh(context.Background()); err == nil || !strings.Contains(err.Error(), "empty-view revision 8") {
		t.Fatalf("older online snapshot error = %v", err)
	}
	if cached := restarted.currentSnapshot(); cached != nil {
		t.Fatalf("older online snapshot was installed: %#v", cached)
	}
	response.Store(2)
	if err := restarted.refresh(context.Background()); err != nil {
		t.Fatalf("newer online snapshot error = %v", err)
	}
	if cached := restarted.currentSnapshot(); cached == nil || cached.Revision != 9 {
		t.Fatalf("newer online snapshot = %#v", cached)
	}
}

func TestInFlightSnapshotResponseCannotUndoSharedRevocation(t *testing.T) {
	for _, responseKind := range []string{"304", "200"} {
		t.Run(responseKind, func(t *testing.T) {
			old := testSnapshot()
			if err := old.Seal("", nil); err != nil {
				t.Fatal(err)
			}
			requestStarted := make(chan struct{})
			releaseResponse := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				switch request.Header.Get("X-Token") {
				case "reader":
					if request.Header.Get("If-None-Match") != old.ETag {
						t.Errorf("in-flight request ETag = %q, want %q", request.Header.Get("If-None-Match"), old.ETag)
					}
					close(requestStarted)
					<-releaseResponse
					if responseKind == "304" {
						writer.Header().Set("ETag", old.ETag)
						writer.WriteHeader(http.StatusNotModified)
						return
					}
					_ = json.NewEncoder(writer).Encode(old)
				case "revoked":
					writer.Header().Set("Content-Type", "application/json")
					writer.WriteHeader(http.StatusUnauthorized)
					_, _ = writer.Write([]byte(`{"errorCode":"UNAUTHENTICATED"}`))
				default:
					t.Errorf("unexpected test token %q", request.Header.Get("X-Token"))
					writer.WriteHeader(http.StatusInternalServerError)
				}
			}))
			defer server.Close()

			cacheDir := t.TempDir()
			newProvider := func(token string, initial *Snapshot) *Provider {
				config := Config{
					Endpoint: server.URL, Project: old.Project, Environment: old.Environment,
					CacheDir: cacheDir, DisableSSE: true,

					TokenSource: func(context.Context) (string, error) { return token, nil },
				}
				if initial != nil {
					config.InitialSnapshot = initial
				}
				provider, err := newTestProvider(config)
				if err != nil {
					t.Fatal(err)
				}
				return provider
			}
			reader := newProvider("reader", &old)
			reader.saveCache(old)
			revoker := newProvider("revoked", nil)
			if cached := revoker.snapshotFromCache(context.Background()); cached == nil || cached.Revision != old.Revision {
				t.Fatalf("shared cache load = %#v", cached)
			}

			inFlight := make(chan error, 1)
			go func() { inFlight <- reader.refresh(context.Background()) }()
			select {
			case <-requestStarted:
			case <-time.After(time.Second):
				t.Fatal("old conditional request did not start")
			}
			if err := revoker.refresh(context.Background()); err == nil || !strings.Contains(err.Error(), "UNAUTHENTICATED") {
				t.Fatalf("revocation refresh error = %v", err)
			}
			close(releaseResponse)
			select {
			case err := <-inFlight:
				if !errors.Is(err, errSupersededSnapshotRequest) {
					t.Fatalf("in-flight response error = %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("old conditional request did not finish")
			}
			if snapshot := reader.currentSnapshot(); snapshot != nil || !reader.blocked {
				t.Fatalf("old %s response restored snapshot %#v (blocked=%v)", responseKind, snapshot, reader.blocked)
			}
		})
	}
}

func TestOnlyTransientTransportFailuresAllowStaleFallback(t *testing.T) {
	var status atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		switch status.Load() {
		case 0:
			http.Error(writer, "unavailable", http.StatusServiceUnavailable)
		case 1:
			writer.Header().Set("Content-Type", "application/json")
			writer.WriteHeader(http.StatusNotFound)
			_, _ = writer.Write([]byte(`{"errorCode":"NOT_FOUND"}`))
		default:
			writer.WriteHeader(http.StatusNotModified)
		}
	}))
	defer server.Close()
	initial := testSnapshot()
	config := Config{
		Endpoint: server.URL, Project: initial.Project, Environment: initial.Environment,
		InitialSnapshot: &initial, DisableSSE: true, MaxStale: time.Hour, CacheDir: t.TempDir(),
	}
	provider, err := newTestProvider(config)
	if err != nil {
		t.Fatal(err)
	}
	status.Store(2)
	if err := provider.Init(openfeature.EvaluationContext{}); err != nil {
		t.Fatalf("initialization error = %v", err)
	}
	defer provider.Shutdown()
	status.Store(0)
	if err := provider.refresh(context.Background()); err == nil {
		t.Fatal("503 refresh unexpectedly succeeded")
	}
	stale := provider.BooleanEvaluation(context.Background(), "checkout.v2", false, openfeature.FlattenedContext{"plan": "pro"})
	if !stale.Value || stale.Reason != ReasonStale {
		t.Fatalf("transient failure did not use the valid stale snapshot: %#v", stale)
	}
	provider.mu.Lock()
	provider.lastRefresh = time.Now().Add(-2 * time.Hour)
	provider.mu.Unlock()
	expired := provider.BooleanEvaluation(context.Background(), "checkout.v2", false, openfeature.FlattenedContext{"plan": "pro"})
	if expired.Value || expired.ProviderResolutionDetail.ResolutionDetail().ErrorCode != ErrorGeneral {
		t.Fatalf("stale snapshot beyond MaxStale remained usable: %#v", expired)
	}
	status.Store(1)
	if err := provider.refresh(context.Background()); err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("ordinary 404 refresh error = %v", err)
	}
	blocked := provider.BooleanEvaluation(context.Background(), "checkout.v2", false, openfeature.FlattenedContext{"plan": "pro"})
	if blocked.Value || blocked.ProviderResolutionDetail.ResolutionDetail().ErrorCode != ErrorProviderNotReady {
		t.Fatalf("ordinary 404 continued to expose the old snapshot: %#v", blocked)
	}
	if provider.currentSnapshot() != nil || provider.empty || provider.revoked {
		t.Fatalf("ordinary 404 state: snapshot=%#v empty=%v revoked=%v", provider.currentSnapshot(), provider.empty, provider.revoked)
	}
	config.InitialSnapshot = nil
	restarted, err := newTestProvider(config)
	if err != nil {
		t.Fatal(err)
	}
	if cached := restarted.snapshotFromCache(context.Background()); cached != nil {
		t.Fatalf("restart restored a cache after confirmed ordinary 404: %#v", cached)
	}
}

func TestTransientSnapshotTransportErrorClassification(t *testing.T) {
	transient := &url.Error{Op: http.MethodGet, URL: "https://flags.example.test/snapshot", Err: &net.OpError{
		Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED,
	}}
	if !transientSnapshotTransportError(transient) {
		t.Fatal("connection interruption was not classified as transient")
	}
	certificateFailure := &url.Error{Op: http.MethodGet, URL: "https://flags.example.test/snapshot", Err: x509.UnknownAuthorityError{}}
	if transientSnapshotTransportError(certificateFailure) {
		t.Fatal("certificate verification failure was classified as transient")
	}
	invalidRequest := &url.Error{Op: http.MethodGet, URL: "not a URL", Err: errors.New("unsupported protocol")}
	if transientSnapshotTransportError(invalidRequest) {
		t.Fatal("invalid request was classified as transient")
	}
}

func TestSnapshotResponseETagMustMatchDocumentOrCondition(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusNotModified} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			initial := testSnapshot()
			updated := initial
			updated.Revision++
			updated.ETag = "snapshot-8"
			updated = withSnapshotChecksum(t, updated)
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.Header().Set("ETag", "wrong-etag")
				if status == http.StatusOK {
					writer.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(writer).Encode(updated)
					return
				}
				if request.Header.Get("If-None-Match") != initial.ETag {
					t.Errorf("conditional request ETag = %q, want %q", request.Header.Get("If-None-Match"), initial.ETag)
				}
				writer.WriteHeader(http.StatusNotModified)
			}))
			defer server.Close()
			provider, err := newTestProvider(Config{
				Endpoint: server.URL, Project: initial.Project, Environment: initial.Environment,
				InitialSnapshot: &initial, DisableSSE: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := provider.refresh(context.Background()); err == nil || !strings.Contains(err.Error(), "ETag") {
				t.Fatalf("refresh error = %v", err)
			}
			if current := provider.currentSnapshot(); current == nil || current.Revision != initial.Revision {
				t.Fatalf("mismatched ETag response replaced snapshot: %#v", current)
			}
		})
	}
}

func mustCacheVersions(t *testing.T, config Config) []cacheVersion {
	t.Helper()
	versions, err := cacheVersions(config)
	if err != nil {
		t.Fatal(err)
	}
	return versions
}
