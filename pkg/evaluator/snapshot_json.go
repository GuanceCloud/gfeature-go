package evaluator

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"

	"github.com/GuanceCloud/gfeature-go/internal/strictjson"
)

type snapshotWire Snapshot

// Decode integral JSON numbers such as 5000.0 and 5e3 without changing the
// public basis-point type or permitting fractional weights.
func (a *Allocation) UnmarshalJSON(data []byte) error {
	var wire struct {
		Variant string  `json:"variant"`
		Weight  float64 `json:"weight"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil {
		return err
	}
	if math.Trunc(wire.Weight) != wire.Weight || wire.Weight < 0 || wire.Weight > 10000 {
		return errors.New("percentage weight must be an integer between 0 and 10000")
	}
	*a = Allocation{Variant: wire.Variant, Weight: int(wire.Weight)}
	return nil
}

func (s *Snapshot) UnmarshalJSON(data []byte) error {
	if err := strictjson.RejectDuplicateKeys(data); err != nil {
		return err
	}
	decoded, err := decodeSnapshot(data)
	if err != nil {
		return err
	}
	*s = decoded
	s.rawDocument = append([]byte(nil), data...)
	return nil
}

func decodeSnapshot(data []byte) (Snapshot, error) {
	var wire struct {
		snapshotWire
		SchemaVersion    float64 `json:"schemaVersion"`
		EvaluatorVersion float64 `json:"evaluatorVersion"`
		Revision         float64 `json:"revision"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil {
		return Snapshot{}, err
	}
	if err := requireJSONEOF(decoder); err != nil {
		return Snapshot{}, err
	}
	for _, n := range []float64{wire.SchemaVersion, wire.EvaluatorVersion, wire.Revision} {
		if math.Trunc(n) != n || math.Abs(n) > float64(strictjson.MaxSafeInteger) {
			return Snapshot{}, errors.New("snapshot version and revision must be interoperable integers")
		}
	}
	if wire.SchemaVersion > math.MaxInt || wire.SchemaVersion < math.MinInt ||
		wire.EvaluatorVersion > math.MaxInt || wire.EvaluatorVersion < math.MinInt {
		return Snapshot{}, errors.New("snapshot version exceeds int range")
	}
	result := Snapshot(wire.snapshotWire)
	result.SchemaVersion = int(wire.SchemaVersion)
	result.EvaluatorVersion = int(wire.EvaluatorVersion)
	result.Revision = int64(wire.Revision)
	return result, nil
}

func (s Snapshot) matchesRawDocument() bool {
	if len(s.rawDocument) == 0 {
		return true
	}
	decoded, err := decodeSnapshot(s.rawDocument)
	if err != nil {
		return false
	}
	current := s
	current.rawDocument = nil
	return reflect.DeepEqual(current, decoded)
}

func requireJSONEOF(decoder *json.Decoder) error {
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("JSON payload contains multiple values")
		}
		return err
	}
	return nil
}

// Document returns a copy of the original JSON for a decoded snapshot. It
// rejects changes to decoded fields and encodes fresh, in-memory snapshots.
func (snapshot Snapshot) Document() ([]byte, error) {
	if len(snapshot.rawDocument) > 0 {
		if !snapshot.matchesRawDocument() {
			return nil, fmt.Errorf("snapshot changed after JSON decoding")
		}
		return append([]byte(nil), snapshot.rawDocument...), nil
	}
	return json.Marshal(snapshot)
}

// UnsignedCopy returns a shallow copy without integrity or retained wire bytes.
// It is suitable for comparing the modeled contents of two snapshots.
func (s Snapshot) UnsignedCopy() Snapshot {
	s.Integrity = nil
	s.rawDocument = nil
	return s
}
