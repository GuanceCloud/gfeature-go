package gfeature

import (
	"encoding/json"
	"testing"
	"time"
)

func FuzzSnapshotValidate(f *testing.F) {
	seed, err := json.Marshal(testSnapshot())
	if err != nil {
		f.Fatal(err)
	}
	f.Add(seed)
	f.Add([]byte(`{"schemaVersion":1}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		var snapshot Snapshot
		if json.Unmarshal(data, &snapshot) != nil {
			return
		}
		_ = snapshot.Validate()
	})
}

func BenchmarkEvaluatorV1(b *testing.B) {
	snapshot := testSnapshot()
	context := map[string]any{"targetingKey": "user-42", "plan": "pro"}
	now := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	b.ReportAllocs()
	for b.Loop() {
		_ = snapshot.EvaluateAt("checkout.v2", false, context, now)
	}
}
