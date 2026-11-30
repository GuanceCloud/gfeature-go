package gfeature

import (
	"encoding/json"
	"fmt"
)

func cloneSnapshotJSON(input Snapshot) (Snapshot, error) {
	payload, err := input.Document()
	if err != nil {
		return Snapshot{}, err
	}
	var output Snapshot
	if err := json.Unmarshal(payload, &output); err != nil {
		return Snapshot{}, fmt.Errorf("decode cloned snapshot: %w", err)
	}
	return output, nil
}
