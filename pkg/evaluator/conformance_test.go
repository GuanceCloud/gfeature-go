package evaluator

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

type evaluatorVectors struct {
	FormatVersion    int      `json:"formatVersion"`
	EvaluatorVersion int      `json:"evaluatorVersion"`
	Snapshot         Snapshot `json:"snapshot"`
	Cases            []struct {
		Name         string         `json:"name"`
		FlagKey      string         `json:"flagKey"`
		DefaultValue any            `json:"defaultValue"`
		Context      map[string]any `json:"context"`
		Now          string         `json:"now"`
		Expected     struct {
			Value     any    `json:"value"`
			Variant   string `json:"variant"`
			Reason    string `json:"reason"`
			ErrorCode string `json:"errorCode"`
			RuleID    string `json:"ruleId"`
		} `json:"expected"`
	} `json:"cases"`
}

func TestTimeWindowOffset(t *testing.T) {
	for _, offset := range []string{"+08:60", "-24:00"} {
		if err := validateTimeWindow(&TimeWindow{Start: "2026-01-01T00:00:00" + offset}); err == nil {
			t.Errorf("accepted invalid offset %s", offset)
		}
	}
	if err := validateTimeWindow(&TimeWindow{Start: "2026-01-01T00:00:00+09:00"}); err != nil {
		t.Fatal(err)
	}
}

func TestIntegrityV1SharedVector(t *testing.T) {
	path := filepath.Join("..", "..", "testdata", "integrity-v1", "vector.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var vector struct {
		FormatVersion     int      `json:"formatVersion"`
		KeyID             string   `json:"keyId"`
		SeedBase64        string   `json:"seedBase64"`
		Snapshot          Snapshot `json:"snapshot"`
		ExpectedChecksum  string   `json:"expectedChecksum"`
		ExpectedSignature string   `json:"expectedSignature"`
	}
	if err := json.Unmarshal(data, &vector); err != nil {
		t.Fatal(err)
	}
	seed, err := base64.StdEncoding.DecodeString(vector.SeedBase64)
	if err != nil {
		t.Fatal(err)
	}
	if len(seed) != ed25519.SeedSize {
		t.Fatalf("seed length = %d", len(seed))
	}
	if err := vector.Snapshot.Seal(vector.KeyID, ed25519.NewKeyFromSeed(seed)); err != nil {
		t.Fatal(err)
	}
	if vector.Snapshot.Integrity.Checksum != vector.ExpectedChecksum || vector.Snapshot.Integrity.Signature != vector.ExpectedSignature {
		t.Fatalf("integrity mismatch: checksum=%q signature=%q", vector.Snapshot.Integrity.Checksum, vector.Snapshot.Integrity.Signature)
	}
	publicKey := ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)
	if err := verifySignedSnapshot(vector.Snapshot, vector.KeyID, publicKey); err != nil {
		t.Fatalf("verify shared vector: %v", err)
	}
}

// Signing vectors exercise Seal independently of the checksum-only delivery protocol.
func verifySignedSnapshot(s Snapshot, keyID string, publicKey ed25519.PublicKey) error {
	if s.Integrity == nil || s.Integrity.KeyID != keyID {
		return fmt.Errorf("missing or unexpected signing key")
	}
	if err := s.verifyChecksum(); err != nil {
		return err
	}
	payload, err := s.CanonicalPayload()
	if err != nil {
		return err
	}
	digest := sha256.Sum256(payload)
	signature, err := base64.StdEncoding.DecodeString(s.Integrity.Signature)
	if err != nil {
		return err
	}
	if !ed25519.Verify(publicKey, digest[:], signature) {
		return fmt.Errorf("snapshot signature verification failed")
	}
	return nil
}

func TestEvaluatorV1SharedVectors(t *testing.T) {
	path := filepath.Join("..", "..", "testdata", "evaluator-v1", "vectors.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var vectors evaluatorVectors
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	if vectors.FormatVersion != 1 || vectors.EvaluatorVersion != EvaluatorVersion {
		t.Fatalf("unsupported vectors: format=%d evaluator=%d", vectors.FormatVersion, vectors.EvaluatorVersion)
	}
	if err := vectors.Snapshot.Validate(); err != nil {
		t.Fatalf("vector snapshot: %v", err)
	}
	for _, vector := range vectors.Cases {
		vector := vector
		t.Run(vector.Name, func(t *testing.T) {
			now, err := time.Parse(time.RFC3339, vector.Now)
			if err != nil {
				t.Fatal(err)
			}
			resolution := vectors.Snapshot.EvaluateAt(vector.FlagKey, vector.DefaultValue, vector.Context, now)
			bulk := vectors.Snapshot.EvaluateManyAt(map[string]any{vector.FlagKey: vector.DefaultValue}, vector.Context, now)
			if got := bulk[vector.FlagKey]; !reflect.DeepEqual(got, resolution) {
				t.Fatalf("bulk resolution = %#v, single = %#v", got, resolution)
			}
			if !reflect.DeepEqual(resolution.Value, vector.Expected.Value) || resolution.Variant != vector.Expected.Variant || resolution.Reason != vector.Expected.Reason || resolution.ErrorCode != vector.Expected.ErrorCode {
				t.Fatalf("resolution = %#v, expected = %#v", resolution, vector.Expected)
			}
			ruleID, _ := resolution.Metadata["gfeature.rule_id"].(string)
			if ruleID != vector.Expected.RuleID {
				t.Fatalf("rule ID = %q, want %q", ruleID, vector.Expected.RuleID)
			}
		})
	}
}

func TestSnapshotJSONRejectsUnknownAndDuplicateFields(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "evaluator-v1", "vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Snapshot json.RawMessage `json:"snapshot"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	unknown := append([]byte(`{"unknown":true,`), document.Snapshot[1:]...)
	var snapshot Snapshot
	if err := json.Unmarshal(unknown, &snapshot); err == nil {
		t.Fatal("snapshot accepted an unknown field")
	}
	duplicate := bytes.Replace(document.Snapshot, []byte(`"project": "conformance"`), []byte(`"project":"other","project": "conformance"`), 1)
	if err := json.Unmarshal(duplicate, &snapshot); err == nil {
		t.Fatal("snapshot accepted a duplicate field")
	}
}

func TestAllocationJSONRejectsInvalidWeights(t *testing.T) {
	for _, payload := range []string{
		`{"variant":"A","weight":5000.5}`,
		`{"variant":"A","weight":"5000"}`,
		`{"variant":"A","weight":1e5}`,
		`{"variant":"A","weight":5e3,"extra":true}`,
	} {
		var allocation Allocation
		if err := json.Unmarshal([]byte(payload), &allocation); err == nil {
			t.Errorf("accepted invalid allocation %s", payload)
		}
	}
}
