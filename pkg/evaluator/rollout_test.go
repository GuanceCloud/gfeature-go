package evaluator

import (
	"crypto/ed25519"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestRolloutStagesKeepTheSameSubjectsAndVariantBuckets(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/evaluator-rollout/snapshot.json")
	if err != nil {
		t.Fatal(err)
	}
	var snapshot Snapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	const flagKey = "demo.order_details_v2"
	flag := snapshot.Flags[flagKey]
	for _, stage := range []int{0, 500, 1000, 2500, 5000, 10000} {
		flag.Rules[0].MatchTrafficBps = &stage
		snapshot.Flags[flagKey] = flag
		if err := snapshot.Validate(); err != nil {
			t.Fatal(err)
		}
		for _, subject := range []struct {
			key     string
			bucket  int
			variant string
		}{
			{"user-1009", 259, "treatment"},
			{"test-user", 666, "control"},
			{"user-1044", 5438, "treatment"},
		} {
			want := "continue"
			if subject.bucket < stage {
				want = subject.variant
			}
			result := snapshot.Evaluate(flagKey, "fallback", map[string]any{
				"targetingKey": subject.key, "accountTier": "pilot",
			})
			if result.Variant != want {
				t.Errorf("stage %d, subject %s: got %s, want %s", stage, subject.key, result.Variant, want)
			}
		}
	}
}

func TestEvaluatorRolloutValidatesWireFields(t *testing.T) {
	const base = `{"schemaVersion":SCHEMA,"evaluatorVersion":EVALUATOR,"project":"p","environment":"e","revision":1,
	  "flags":{"f":{"key":"f","type":"boolean","enabled":true,"offVariant":"off","variants":{"on":true,"off":false},
	  FORCED "rules":[{"id":"r",TARGETING "serve":{"variant":"on"}}]}}}`
	type invalidCase struct {
		name, force, targeting string
		schema, evaluator      string
	}
	cases := []invalidCase{
		{name: "unknown schema", schema: "2"},
		{name: "unknown evaluator", evaluator: "2"},
		{name: "both versions unknown", schema: "2", evaluator: "2"},
		{name: "missing force", force: `"forcedVariantKey":"unknown",`},
		{name: "empty force", force: `"forcedVariantKey":"",`},
		{name: "null force", force: `"forcedVariantKey":null,`},
	}
	raw, err := os.ReadFile("../../testdata/evaluator-rollout/invalid-rules.json")
	if err != nil {
		t.Fatal(err)
	}
	var invalidRules struct {
		Cases []struct {
			Name   string
			Fields json.RawMessage
		}
	}
	if err := json.Unmarshal(raw, &invalidRules); err != nil {
		t.Fatal(err)
	}
	for _, rule := range invalidRules.Cases {
		fields := strings.TrimSuffix(strings.TrimPrefix(string(rule.Fields), "{"), "}")
		cases = append(cases, invalidCase{name: rule.Name, targeting: fields + ","})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			schema, evaluator := tc.schema, tc.evaluator
			if schema == "" {
				schema = "1"
			}
			if evaluator == "" {
				evaluator = "1"
			}
			wire := strings.NewReplacer("SCHEMA", schema, "EVALUATOR", evaluator, "FORCED", tc.force, "TARGETING", tc.targeting).Replace(base)
			var snapshot Snapshot
			if err := json.Unmarshal([]byte(wire), &snapshot); err == nil && snapshot.Validate() == nil {
				t.Fatalf("accepted invalid snapshot %s", wire)
			}
		})
	}
	var snapshot Snapshot
	wire := strings.NewReplacer("SCHEMA", "1", "EVALUATOR", "1", "FORCED", "", "TARGETING", `"matchTrafficBps":5e2,`).Replace(base)
	if err := json.Unmarshal([]byte(wire), &snapshot); err != nil {
		t.Fatal(err)
	}
	if err := snapshot.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := *snapshot.Flags["f"].Rules[0].MatchTrafficBps; got != 500 {
		t.Fatalf("decoded matchTrafficBps = %d", got)
	}
}

func TestEvaluatorRolloutSignedFields(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/evaluator-rollout/snapshot.json")
	if err != nil {
		t.Fatal(err)
	}
	var snapshot Snapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	trusted := map[string]ed25519.PublicKey{"rollout-test": key.Public().(ed25519.PublicKey)}
	if err := snapshot.Seal("rollout-test", key); err != nil {
		t.Fatal(err)
	}
	payload, err := snapshot.Document()
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []struct {
		from, to string
	}{
		{`"matchTrafficBps":500`, `"matchTrafficBps":0`},
		{`"forcedVariantKey":"forced"`, `"forcedVariantKey":"control"`},
		{`"value":"CN"`, `"value":"SG"`},
	} {
		var decoded Snapshot
		if err := json.Unmarshal(payload, &decoded); err != nil {
			t.Fatal(err)
		}
		if err := decoded.verifyIntegrity(trusted, true); err != nil {
			t.Fatal(err)
		}
		tampered := strings.Replace(string(payload), field.from, field.to, 1)
		if tampered == string(payload) {
			t.Fatalf("fixture is missing %s", field.from)
		}
		if err := json.Unmarshal([]byte(tampered), &decoded); err != nil {
			t.Fatal(err)
		}
		if err := decoded.verifyIntegrity(trusted, true); err == nil {
			t.Fatalf("accepted tampered %s", field.from)
		}
	}
}
