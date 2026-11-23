package center

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/GuanceCloud/gfeature-go/pkg/evaluator"
)

func TestEvaluatorRolloutLocalAndOFREP(t *testing.T) {
	seed := readRolloutFixture(t, "snapshot.json")
	var snapshot evaluator.Snapshot
	if err := json.Unmarshal(seed, &snapshot); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(snapshot, "")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(NewServer(store).Handler())
	defer server.Close()

	var vectors struct {
		Cases []struct {
			Name     string
			FlagKey  string
			Context  map[string]any
			Expected struct {
				Value            string
				Variant          string
				Reason           string
				OFREPReason      string
				RuleID           string
				Override         bool
				PrerequisiteFlag string
			}
		}
	}
	if err := json.Unmarshal(readRolloutFixture(t, "vectors.json"), &vectors); err != nil {
		t.Fatal(err)
	}
	for _, vector := range vectors.Cases {
		t.Run(vector.Name, func(t *testing.T) {
			local := snapshot.Evaluate(vector.FlagKey, "fallback", vector.Context)
			expected := vector.Expected
			ruleID, _ := local.Metadata["gfeature.rule_id"].(string)
			overridden, _ := local.Metadata["gfeature.override"].(bool)
			prerequisiteFlag, _ := local.Metadata["gfeature.prerequisite_flag"].(string)
			if local.Value != expected.Value || local.Variant != expected.Variant || local.Reason != expected.Reason ||
				local.ErrorCode != "" || ruleID != expected.RuleID || overridden != expected.Override ||
				prerequisiteFlag != expected.PrerequisiteFlag || local.Metadata["gfeature.snapshot_revision"] != snapshot.Revision {
				t.Fatalf("unexpected local result: %#v", local)
			}
			payload, err := json.Marshal(evaluationRequest{Context: vector.Context})
			if err != nil {
				t.Fatal(err)
			}
			status, single := postRolloutFixture(t, server.URL+"/ofrep/v1/evaluate/flags/"+vector.FlagKey, payload)
			if _, ok := vector.Context["targetingKey"]; !ok {
				var failure evaluationFailure
				if err := json.Unmarshal(single, &failure); err != nil {
					t.Fatal(err)
				}
				if status != http.StatusBadRequest || failure.ErrorCode != "TARGETING_KEY_MISSING" {
					t.Fatalf("missing targeting key: %d, %s", status, single)
				}
				return
			}
			groupStatus, bulk := postRolloutFixture(t, server.URL+"/ofrep/v1/evaluate/flags", payload)
			if status != http.StatusOK || groupStatus != http.StatusOK {
				t.Fatalf("single %d %s, bulk %d %s", status, single, groupStatus, bulk)
			}
			// Compare the same resolution with the OFREP reason translation.
			reason := expected.OFREPReason
			if reason == "" {
				reason = local.Reason
			}
			want, err := json.Marshal(evaluationResponse{
				Key: vector.FlagKey, Value: local.Value, Variant: local.Variant,
				Reason: reason, Metadata: local.Metadata,
			})
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(bytes.TrimSpace(single), want) {
				t.Fatalf("single = %s, want %s", single, want)
			}
			var batch struct {
				Flags    []json.RawMessage
				Metadata struct{ Revision int64 }
			}
			if err := json.Unmarshal(bulk, &batch); err != nil {
				t.Fatal(err)
			}
			if batch.Metadata.Revision != snapshot.Revision {
				t.Fatalf("bulk revision = %d", batch.Metadata.Revision)
			}
			for _, entry := range batch.Flags {
				if bytes.Equal(entry, want) {
					return
				}
			}
			t.Fatalf("batch %s did not contain %s", bulk, want)
		})
	}
}

func TestRolloutPublishKeepsSnapshotsAndOFREPInSync(t *testing.T) {
	var seed evaluator.Snapshot
	if err := json.Unmarshal(readRolloutFixture(t, "snapshot.json"), &seed); err != nil {
		t.Fatal(err)
	}
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	trusted := map[string]ed25519.PublicKey{"rollout-test": key.Public().(ed25519.PublicKey)}
	store, err := NewStore(seed, "", WithSigningKey("rollout-test", key), WithAdminAPIKey("admin"))
	if err != nil {
		t.Fatal(err)
	}
	handler := NewServer(store, WithDataWay("client-token")).Handler()
	events, stop := store.Subscribe()
	defer stop()
	<-events // The subscription sends the starting revision immediately.

	const flagKey = "demo.order_details_v2"
	const admin = "/api/v1/admin/projects/rollout/environments/test"
	const runtime = "/v1/gfeature"
	const scope = "?project=rollout&environment=test&to_headless=true"
	send := func(method, path, token string, body []byte, status int) []byte {
		t.Helper()
		request := httptest.NewRequest(method, path, bytes.NewReader(body))
		if strings.HasPrefix(path, admin) {
			request.Header.Set("Authorization", "Bearer "+token)
		} else {
			request.Header.Set("X-Token", token)
		}
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != status {
			t.Fatalf("%s %s returned %d: %s", method, path, response.Code, response.Body)
		}
		return response.Body.Bytes()
	}
	assertPublished := func(revision int64, variant, reason string, overridden bool) {
		t.Helper()
		var snapshot evaluator.Snapshot
		payload := send(http.MethodGet, runtime+"/snapshot"+scope, "client-token", nil, http.StatusOK)
		if err := json.Unmarshal(payload, &snapshot); err != nil {
			t.Fatal(err)
		}
		if err := snapshot.VerifyIntegrity(trusted, true); err != nil {
			t.Fatal(err)
		}
		if snapshot.SchemaVersion != 1 || snapshot.EvaluatorVersion != 1 || snapshot.Revision != revision {
			t.Fatalf("snapshot versions = %d/%d at revision %d", snapshot.SchemaVersion, snapshot.EvaluatorVersion, snapshot.Revision)
		}
		context := map[string]any{"targetingKey": "test-user", "accountTier": "pilot"}
		local := snapshot.Evaluate(flagKey, "fallback", context)
		if local.Variant != variant || local.Reason != reason || (local.Metadata["gfeature.override"] == true) != overridden {
			t.Fatalf("unexpected local evaluation at revision %d: %#v", revision, local)
		}
		body, err := json.Marshal(evaluationRequest{Context: context})
		if err != nil {
			t.Fatal(err)
		}
		payload = send(http.MethodPost, runtime+"/ofrep/v1/evaluate/flags/"+flagKey+scope, "client-token", body, http.StatusOK)
		var wire evaluationResponse
		if err := json.Unmarshal(payload, &wire); err != nil {
			t.Fatal(err)
		}
		if wire.Value != local.Value || wire.Variant != variant || wire.Reason != reason ||
			wire.Metadata["gfeature.snapshot_revision"] != float64(revision) ||
			(wire.Metadata["gfeature.override"] == true) != overridden {
			t.Fatalf("unexpected OFREP evaluation at revision %d: %#v", revision, wire)
		}
	}

	stage := 2500
	flag := seed.Flags[flagKey]
	flag.Rules[0].MatchTrafficBps = &stage
	for i, step := range []struct {
		force, variant, reason string
	}{
		{"", "control", evaluator.ReasonSplit},
		{"forced", "forced", evaluator.ReasonStatic},
		{"", "control", evaluator.ReasonSplit},
	} {
		previousRevision := seed.Revision + int64(i)
		flag.ForcedVariantKey = step.force
		body, err := json.Marshal(flag)
		if err != nil {
			t.Fatal(err)
		}
		send(http.MethodPut, admin+"/flags/"+flagKey, "admin", body, http.StatusOK)
		select {
		case event := <-events:
			t.Fatalf("draft delivered a revision: %#v", event)
		default:
		}
		if i == 0 {
			assertPublished(previousRevision, "continue", evaluator.ReasonTargetingMatch, false)
			invalid := strings.Replace(string(body), `"matchTrafficBps":2500`, `"matchTrafficBps":10001`, 1)
			send(http.MethodPut, admin+"/flags/"+flagKey, "admin", []byte(invalid), http.StatusBadRequest)
		}
		send(http.MethodPost, admin+"/publish", "admin", nil, http.StatusOK)
		select {
		case event := <-events:
			if event.Revision != previousRevision+1 {
				t.Fatalf("published revision = %d, want %d", event.Revision, previousRevision+1)
			}
		default:
			t.Fatal("publish did not notify subscribers")
		}
		assertPublished(previousRevision+1, step.variant, step.reason, step.force != "")
	}
}

func readRolloutFixture(t *testing.T, file string) []byte {
	t.Helper()
	raw, err := os.ReadFile("../../testdata/evaluator-rollout/" + file)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func postRolloutFixture(t *testing.T, endpoint string, payload []byte) (int, []byte) {
	t.Helper()
	resp, err := http.Post(endpoint, "application/json", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, body
}
