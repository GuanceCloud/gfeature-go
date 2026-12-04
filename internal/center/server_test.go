package center

import (
	"bytes"
	"context"
	"encoding/json"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/open-feature/go-sdk/openfeature"

	"github.com/GuanceCloud/gfeature-go/pkg/gfeature"
)

func TestRuntimeSnapshotETagAndOFREP(t *testing.T) {
	store, err := NewStore(testCenterSnapshot(), "secret")
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	server := httptest.NewServer(NewServer(store).Handler())
	defer server.Close()

	request, err := http.NewRequest(http.MethodGet, server.URL+"/api/v1/runtime/projects/checkout/environments/test/snapshot", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer secret")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || response.Header.Get("ETag") != "snapshot-1" {
		t.Fatalf("snapshot status=%d etag=%q", response.StatusCode, response.Header.Get("ETag"))
	}
	etag := response.Header.Get("ETag")
	var runtimeSnapshot gfeature.Snapshot
	if err := json.NewDecoder(response.Body).Decode(&runtimeSnapshot); err != nil {
		t.Fatal(err)
	}
	if runtimeSnapshot.Integrity == nil {
		t.Fatal("runtime snapshot has no checksum")
	}
	if err := runtimeSnapshot.VerifyIntegrity(nil, false); err != nil {
		t.Fatalf("runtime snapshot integrity error = %v", err)
	}
	_ = response.Body.Close()

	request, _ = http.NewRequest(http.MethodGet, server.URL+"/api/v1/runtime/projects/checkout/environments/test/snapshot", nil)
	request.Header.Set("Authorization", "Bearer secret")
	request.Header.Set("If-None-Match", etag)
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusNotModified {
		t.Fatalf("conditional status = %d", response.StatusCode)
	}
	_ = response.Body.Close()

	body := `{"context":{"targetingKey":"user-1","plan":"pro"}}`
	request, _ = http.NewRequest(http.MethodPost, server.URL+"/ofrep/v1/evaluate/flags/checkout.v2", strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer secret")
	request.Header.Set("Content-Type", "application/json")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("OFREP status = %d", response.StatusCode)
	}
	var result map[string]any
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if result["value"] != true || result["variant"] != "on" {
		t.Fatalf("OFREP result = %#v", result)
	}
}

func TestAdminUpdateRequiresPublish(t *testing.T) {
	store, err := NewStore(testCenterSnapshot(), "secret")
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	server := httptest.NewServer(NewServer(store).Handler())
	defer server.Close()

	body := `{"key":"checkout.v2","type":"boolean","enabled":false,"offVariant":"off","variants":{"on":true,"off":false}}`
	request, _ := http.NewRequest(http.MethodPut, server.URL+"/api/v1/admin/projects/checkout/environments/test/flags/checkout.v2", strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer secret")
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("update status = %d", response.StatusCode)
	}

	segmentBody := `{"key":"beta","included":["user-1"]}`
	request, _ = http.NewRequest(http.MethodPut, server.URL+"/api/v1/admin/projects/checkout/environments/test/segments/beta", strings.NewReader(segmentBody))
	request.Header.Set("Authorization", "Bearer secret")
	request.Header.Set("Content-Type", "application/json")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("segment update status = %d", response.StatusCode)
	}

	request, _ = http.NewRequest(http.MethodGet, server.URL+"/api/v1/runtime/projects/checkout/environments/test/snapshot", nil)
	request.Header.Set("Authorization", "Bearer secret")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	var beforePublish gfeature.Snapshot
	if err := json.NewDecoder(response.Body).Decode(&beforePublish); err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if !beforePublish.Flags["checkout.v2"].Enabled || beforePublish.Revision != 1 {
		t.Fatalf("published snapshot changed before publish: %#v", beforePublish)
	}

	request, _ = http.NewRequest(http.MethodPost, server.URL+"/api/v1/admin/projects/checkout/environments/test/publish", nil)
	request.Header.Set("Authorization", "Bearer secret")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	var afterPublish gfeature.Snapshot
	if err := json.NewDecoder(response.Body).Decode(&afterPublish); err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if afterPublish.Flags["checkout.v2"].Enabled || afterPublish.Revision != 2 || afterPublish.Segments["beta"].Key != "beta" {
		t.Fatalf("published snapshot after publish: %#v", afterPublish)
	}
}

func testCenterSnapshot() gfeature.Snapshot {
	return gfeature.Snapshot{
		SchemaVersion:    1,
		EvaluatorVersion: 1,
		Project:          "checkout",
		Environment:      "test",
		Revision:         1,
		ETag:             "snapshot-1",
		Flags: map[string]gfeature.Flag{
			"checkout.v2": {
				Key:        "checkout.v2",
				Type:       gfeature.TypeBoolean,
				Enabled:    true,
				OffVariant: "off",
				Variants:   map[string]any{"on": true, "off": false},
				Rules: []gfeature.Rule{{
					ID:         "premium",
					Conditions: []gfeature.Condition{{Attribute: "plan", Operator: "equals", Value: "pro"}},
					Serve:      &gfeature.Serve{Variant: "on"},
				}},
			},
		},
	}
}

func TestDataWayLocalAndRemoteEvaluationParity(t *testing.T) {
	snapshot := testCenterSnapshot()
	flag := snapshot.Flags["checkout.v2"]
	flag.Key = "rollout"
	flag.Prerequisites = []gfeature.Prerequisite{{FlagKey: "checkout.v2", Variant: "on"}}
	flag.Rules = []gfeature.Rule{{ID: "rollout-100", Percentage: []gfeature.Allocation{{Variant: "on", Weight: 10000}}}}
	snapshot.Flags[flag.Key] = flag
	flag.Key, flag.Enabled = "disabled", false
	snapshot.Flags[flag.Key] = flag
	store, err := NewStore(snapshot, "")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(NewServer(store, WithDataWay("client-example")).Handler())
	t.Cleanup(server.Close)

	provider := func(mode gfeature.Mode) *gfeature.Provider {
		t.Helper()
		reader := sdkmetric.NewManualReader()
		meters := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
		telemetry := gfeature.TelemetryConfig{MeterProvider: meters, ExportedPipelines: func() []string {
			var batch metricdata.ResourceMetrics
			if err := reader.Collect(context.Background(), &batch); err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, scope := range batch.ScopeMetrics {
				for _, m := range scope.Metrics {
					if m.Name == "gfeature.evaluations" {
						for _, p := range m.Data.(metricdata.Sum[int64]).DataPoints {
							if v, ok := p.Attributes.Value("gfeature.pipeline.id"); ok {
								ids = append(ids, v.AsString())
							}
						}
					}
				}
			}
			return ids
		}}
		p, err := gfeature.NewProvider(gfeature.Config{Telemetry: telemetry, Endpoint: server.URL, Project: "checkout", Environment: "test", ClientToken: "client-example", Mode: mode, DisableSSE: true})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Shutdown)
		if err := p.Init(openfeature.NewEvaluationContext("subject", nil)); err != nil {
			t.Fatal(err)
		}
		return p
	}
	local, remote := provider(gfeature.ModeLocalSnapshot), provider(gfeature.ModeRemoteOFREP)
	for _, tc := range []struct {
		key, plan, variant, localReason, wireReason, rule string
	}{
		{"checkout.v2", "pro", "on", "TARGETING_MATCH", "TARGETING_MATCH", "premium"},
		{"checkout.v2", "free", "off", "DEFAULT", "STATIC", ""},
		{"rollout", "pro", "on", "SPLIT", "SPLIT", "rollout-100"},
		{"rollout", "free", "off", "PREREQUISITE_FAILED", "TARGETING_MATCH", ""},
		{"disabled", "pro", "off", "DISABLED", "DISABLED", ""},
	} {
		t.Run(tc.key+"/"+tc.plan, func(t *testing.T) {
			attrs := openfeature.FlattenedContext{"targetingKey": "subject", "plan": tc.plan}
			l := local.BooleanEvaluation(context.Background(), tc.key, false, attrs)
			r := remote.BooleanEvaluation(context.Background(), tc.key, false, attrs)
			if l.Error() != nil || r.Error() != nil || l.Value != (tc.variant == "on") || r.Value != l.Value || l.Variant != tc.variant || r.Variant != l.Variant ||
				string(l.Reason) != tc.localReason || string(r.Reason) != tc.wireReason {
				t.Fatalf("local = %#v, remote = %#v", l, r)
			}

			item := bulkFlag(t, server, snapshot, attrs, tc.key)
			if item.ErrorCode != "" || item.Value != l.Value || item.Variant != l.Variant || item.Reason != tc.wireReason {
				t.Fatalf("bulk = %#v, local = %#v", item, l)
			}
			for _, metadata := range []map[string]any{l.FlagMetadata, r.FlagMetadata, item.Metadata} {
				rule, _ := metadata["gfeature.rule_id"].(string)
				revision := metadata["gfeature.snapshot_revision"]
				if rule != tc.rule || (revision != snapshot.Revision && revision != float64(snapshot.Revision)) {
					t.Fatalf("rule ID or revision differs in %#v", metadata)
				}
			}
		})
	}
	for _, p := range []*gfeature.Provider{local, remote} {
		detail := p.BooleanEvaluation(context.Background(), "missing", true, openfeature.FlattenedContext{"targetingKey": "subject"})
		if !detail.Value || detail.ResolutionDetail().ErrorCode != openfeature.FlagNotFoundCode {
			t.Fatalf("missing flag = %#v", detail)
		}
	}
}

func bulkFlag(t *testing.T, server *httptest.Server, snapshot gfeature.Snapshot, attrs openfeature.FlattenedContext, key string) evaluationResponse {
	t.Helper()
	body, err := json.Marshal(evaluationRequest{Context: attrs})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, server.URL+"/v1/gfeature/ofrep/v1/evaluate/flags?project=checkout&environment=test&to_headless=true", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Token", "client-example")
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var bulk struct {
		Flags    []evaluationResponse
		Metadata struct {
			Revision int64
			ETag     string
		}
	}
	if err := json.NewDecoder(resp.Body).Decode(&bulk); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || bulk.Metadata.Revision != snapshot.Revision || bulk.Metadata.ETag != snapshot.ETag || len(bulk.Flags) != len(snapshot.Flags) {
		t.Fatalf("unexpected bulk response: status %d, %#v", resp.StatusCode, bulk)
	}
	for _, item := range bulk.Flags {
		if item.Key == key {
			return item
		}
	}
	t.Fatalf("bulk response omitted %q", key)
	return evaluationResponse{}
}

func TestDataWayWorkspaceScope(t *testing.T) {
	store, err := NewStore(testCenterSnapshot(), "")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(NewServer(store, WithDataWay("client-example")).Handler())
	defer server.Close()
	for _, tc := range []struct {
		project, token string
		want           int
	}{
		{"&project=checkout", "client-example", http.StatusNotModified},
		{"", "client-example", http.StatusNotModified},
		{"&project=", "client-example", http.StatusBadRequest},
		{"&project=checkout&project=checkout", "client-example", http.StatusBadRequest},
		{"", "invalid", http.StatusUnauthorized},
		{"&project=growth-experiment", "client-example", http.StatusNotModified},
		{"&project=a%09b", "client-example", http.StatusBadRequest},
		{"&project=" + strings.Repeat("x", 257), "client-example", http.StatusBadRequest},
	} {
		req, err := http.NewRequest(http.MethodGet, server.URL+"/v1/gfeature/snapshot?to_headless=true&environment=test"+tc.project, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Token", tc.token)
		req.Header.Set("X-Application-Id", "public-rum-app")
		req.Header.Set("If-None-Match", "snapshot-1")
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Fatalf("status=%d, want %d", resp.StatusCode, tc.want)
		}
	}
}

func TestDataWayRuntimeRequestContract(t *testing.T) {
	store, err := NewStore(testCenterSnapshot(), "")
	if err != nil {
		t.Fatal(err)
	}
	handler := NewServer(store, WithDataWay("client-example")).Handler()
	const valid = "environment=test&to_headless=true"
	for _, tc := range []struct {
		name, query string
		tokens      []string
		want        int
	}{
		{"valid", valid, []string{"client-example"}, 200},
		{"missing header", valid + "&token=client-example", nil, 401},
		{"duplicate header", valid, []string{"client-example", "client-example"}, 401},
		{"query credential", valid + "&token=", []string{"client-example"}, 400},
		{"no environment", "to_headless=true", []string{"client-example"}, 400},
		{"repeated environment", valid + "&environment=test", []string{"client-example"}, 400},
		{"invalid environment", "environment=%09&to_headless=true", []string{"client-example"}, 400},
		{"unknown environment", "environment=other&to_headless=true", []string{"client-example"}, 404},
		{"no headless flag", "environment=test", []string{"client-example"}, 400},
		{"wrong headless flag", "environment=test&to_headless=false", []string{"client-example"}, 400},
		{"duplicate headless flag", valid + "&to_headless=true", []string{"client-example"}, 400},
		{"malformed query", valid + "&project=%ZZ", []string{"client-example"}, 400},
		{"oversize query", valid + "&extra=" + strings.Repeat("x", 8192), []string{"client-example"}, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/v1/gfeature/healthz?"+tc.query, nil)
			for _, token := range tc.tokens {
				req.Header.Add("X-Token", token)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status=%d, want %d", rec.Code, tc.want)
			}
		})
	}
}
