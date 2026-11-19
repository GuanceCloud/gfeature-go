package gfeature

import (
	"crypto/ed25519"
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

func cloneSigningKeys(input map[string]ed25519.PublicKey) map[string]ed25519.PublicKey {
	if input == nil {
		return nil
	}
	output := make(map[string]ed25519.PublicKey, len(input))
	for keyID, publicKey := range input {
		output[keyID] = append(ed25519.PublicKey(nil), publicKey...)
	}
	return output
}
