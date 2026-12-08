package gfeature

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/open-feature/go-sdk/openfeature"
)

func withSnapshotChecksum(t *testing.T, snapshot Snapshot) Snapshot {
	t.Helper()
	if err := snapshot.Seal("", nil); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func TestWeakSnapshotETagComparison(t *testing.T) {
	for _, tc := range []struct {
		left, right string
		match       bool
	}{
		{`"revision,view"`, `W/"revision,view"`, true},
		{`W/""`, `""`, true},
		{"legacy", "legacy", true},
		{`W/"rev-A"`, `"rev-a"`, false},
		{`W/"rev", "other"`, `"rev", "other"`, false},
		{`w/"rev"`, `"rev"`, false},
		{`W/legacy`, "legacy", false},
		{`W/W/"rev"`, `W/"rev"`, false},
		{`W/"has space"`, `"has space"`, false},
	} {
		if got := tagForWeakComparison(tc.left) == tagForWeakComparison(tc.right); got != tc.match {
			t.Errorf("weak comparison of %q and %q = %t, want %t", tc.left, tc.right, got, tc.match)
		}
	}
}

func TestBackendChecksumSnapshotDelivery(t *testing.T) {
	payload, err := os.ReadFile(filepath.Join("..", "..", "testdata", "snapshot-integrity", "backend-checksum.json"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	status, response := http.StatusOK, payload
	const documentTag = `"snapshot-5-server_snapshot"`
	headers := http.Header{}
	headers.Set("ETag", "W/"+documentTag)
	config := Config{
		Endpoint: "https://flags.example.test", Project: "ws1", Environment: "prod",
		DisableSSE: true, RefreshInterval: time.Hour, RetryInitial: time.Hour,
		RetryMax: time.Hour, MaxStale: 10 * 365 * 24 * time.Hour, CacheDir: t.TempDir(),
		HTTPClient: &http.Client{Transport: sseRoundTripper(func(req *http.Request) (*http.Response, error) {
			if status == http.StatusNotModified && req.Header.Get("If-None-Match") != documentTag {
				t.Errorf("conditional request used ETag %q", req.Header.Get("If-None-Match"))
			}
			return &http.Response{StatusCode: status, Header: headers, Body: io.NopCloser(bytes.NewReader(response))}, nil
		})},
	}
	initProvider := func(t *testing.T, config Config) (*Provider, error) {
		t.Helper()
		p, err := newTestProvider(config)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Shutdown)
		return p, p.Init(openfeature.EvaluationContext{})
	}

	live, err := initProvider(t, config)
	if err != nil {
		t.Fatal(err)
	}
	if got := live.StringEvaluation(ctx, "layout", "fallback", nil).Value; got != "紧凑" {
		t.Fatalf("network evaluation = %q", got)
	}

	status, response = http.StatusNotModified, nil
	if err := live.Refresh(ctx); err != nil {
		t.Fatalf("304 with a matching weak ETag: %v", err)
	}
	status, response = http.StatusOK, payload

	var doc map[string]json.RawMessage
	if err := json.Unmarshal(payload, &doc); err != nil {
		t.Fatal(err)
	}
	fields := doc["integrity"]
	delete(doc, "integrity")
	missing, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		body []byte
	}{
		{"missing", missing},
		{"null", bytes.Replace(payload, fields, []byte("null"), 1)},
		{"algorithm", bytes.Replace(payload, []byte(`"sha256"`), []byte(`"sha512"`), 1)},
		{"canonicalization", bytes.Replace(payload, []byte(`"JCS"`), []byte(`"jcs"`), 1)},
		{"checksum format", bytes.Replace(payload, []byte("2f91452f"), []byte("2F91452F"), 1)},
		{"tampered payload", bytes.Replace(payload, []byte(`"off":0.1`), []byte(`"off":0.2`), 1)},
		{"empty signature", bytes.Replace(payload, []byte(`"algorithm":"sha256"`), []byte(`"signature":"","algorithm":"sha256"`), 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response = tc.body
			if err := live.Refresh(ctx); err == nil || live.Diagnostics().Revision != 5 {
				t.Fatalf("invalid refresh: revision %d, error %v", live.Diagnostics().Revision, err)
			}

			rejected := config
			rejected.CacheDir = t.TempDir()
			if _, err := initProvider(t, rejected); err == nil {
				t.Fatal("invalid network snapshot was installed")
			}

			rejected.Endpoint = ""
			path := filepath.Join(rejected.CacheDir, cacheName(config.Project, config.Environment))
			if err := os.WriteFile(path, tc.body, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := initProvider(t, rejected); err == nil {
				t.Fatal("invalid cache snapshot was installed")
			}
		})
	}

	live.Shutdown()
	status = http.StatusServiceUnavailable
	cached, err := initProvider(t, config)
	if err != nil {
		t.Fatal(err)
	}
	if d := cached.Diagnostics(); d.SnapshotSource != SnapshotSourceCache || d.Revision != 5 {
		t.Fatalf("snapshot not restored from cache: %#v", d)
	}
	if got := cached.StringEvaluation(ctx, "layout", "fallback", nil).Value; got != "紧凑" {
		t.Fatalf("cache evaluation = %q", got)
	}

	config.RequireSignedSnapshots = true
	status, response = http.StatusOK, payload
	if _, err := newTestProvider(config); err == nil || !strings.Contains(err.Error(), "signing is disabled") {
		t.Fatalf("strict signature policy accepted checksum-only snapshot: %v", err)
	}
}
