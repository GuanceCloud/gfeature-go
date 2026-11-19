package evaluator

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"

	"github.com/GuanceCloud/gfeature-go/internal/strictjson"
)

type snapshotWire Snapshot

func (s *Snapshot) UnmarshalJSON(data []byte) error {
	if err := strictjson.RejectDuplicateKeys(data); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var decoded snapshotWire
	if err := decoder.Decode(&decoded); err != nil {
		return err
	}
	if err := requireJSONEOF(decoder); err != nil {
		return err
	}
	*s = Snapshot(decoded)
	s.rawDocument = append([]byte(nil), data...)
	return nil
}

func (s Snapshot) matchesRawDocument() bool {
	if len(s.rawDocument) == 0 {
		return true
	}
	var decoded snapshotWire
	if err := json.Unmarshal(s.rawDocument, &decoded); err != nil {
		return false
	}
	current := s
	current.rawDocument = nil
	parsed := Snapshot(decoded)
	parsed.rawDocument = nil
	return reflect.DeepEqual(current, parsed)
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
