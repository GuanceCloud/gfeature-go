package gfeature

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/open-feature/go-sdk/openfeature"
)

func TestOptionalDataWayProject(t *testing.T) {
	payload, err := os.ReadFile(filepath.Join("..", "..", "testdata", "snapshot-integrity", "backend-checksum.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []Mode{ModeLocalSnapshot, ModeRemoteOFREP} {
		for _, project := range []string{"", "ws1", "checkout"} {
			t.Run(string(mode)+"/project="+project, func(t *testing.T) {
				cfg := Config{
					Endpoint: "https://flags.example.test", Environment: "prod", ClientToken: "token",
					Project: project, Mode: mode, DisableRemoteHealthCheck: true, DisableSSE: true,
					RefreshInterval: time.Hour, MaxStale: 20 * 365 * 24 * time.Hour, CacheDir: t.TempDir(),
				}
				guard := &memoryRevisionGuard{}
				if mode == ModeLocalSnapshot {
					cfg.SnapshotRevisionGuard = guard
				}
				status, calls := 200, 0
				cfg.HTTPClient = &http.Client{Transport: sseRoundTripper(func(r *http.Request) (*http.Response, error) {
					calls++
					q := r.URL.Query()
					if q.Has("project") != (project != "") || q.Get("project") != project ||
						q.Get("environment") != "prod" || r.Header.Get("X-Token") != cfg.ClientToken {
						t.Errorf("unexpected DataWay request: %s", r.URL.RawQuery)
					}
					body := payload
					if mode == ModeRemoteOFREP {
						body = []byte(`{"key":"layout","value":"紧凑","variant":"off","reason":"STATIC","metadata":{"gfeature.snapshot_revision":5}}`)
					}
					return &http.Response{StatusCode: status, Body: io.NopCloser(bytes.NewReader(body))}, nil
				})}
				start := func() *Provider {
					t.Helper()
					p, err := newTestProvider(cfg)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(p.Shutdown)
					if err := p.Init(openfeature.EvaluationContext{}); err != nil {
						t.Fatal(err)
					}
					return p
				}
				p := start()
				res := p.StringEvaluation(context.Background(), "layout", "fallback", nil)
				if res.Error() != nil || res.Value != "紧凑" || res.Variant != "off" || calls != 1 {
					t.Fatalf("evaluation = %+v; requests = %d", res, calls)
				}
				if mode == ModeLocalSnapshot {
					p.Shutdown()
					if guard.checkpoint.Project != "ws1" || guard.checkpoint.Revision != 5 {
						t.Fatalf("checkpoint must identify the published snapshot: %+v", guard.checkpoint)
					}
					status = 503
					if d := start().Diagnostics(); d.Revision != 5 || d.SnapshotSource != SnapshotSourceCache {
						t.Fatalf("cached restart = %+v", d)
					}
				}
			})
		}
	}
}
