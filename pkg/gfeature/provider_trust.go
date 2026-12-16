package gfeature

import (
	"crypto/ed25519"
	"encoding/json"
	"fmt"
)

func (p *Provider) validateSnapshot(snapshot Snapshot) error {
	if err := snapshot.Validate(); err != nil {
		return err
	}
	if snapshot.Integrity == nil {
		return fmt.Errorf("snapshot integrity is required")
	}
	if err := validateDeliveredIntegrityFields(snapshot); err != nil {
		return err
	}
	return snapshot.VerifyIntegrity(nil, false)
}

func validateDeliveredIntegrityFields(snapshot Snapshot) error {
	document, err := snapshot.Document()
	if err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(document, &fields); err != nil {
		return err
	}
	var integrity map[string]json.RawMessage
	if err := json.Unmarshal(fields["integrity"], &integrity); err != nil {
		return fmt.Errorf("invalid snapshot integrity: %w", err)
	}
	// encoding/json matches struct fields case-insensitively.
	if integrity["algorithm"] == nil || integrity["canonicalization"] == nil || integrity["checksum"] == nil {
		return fmt.Errorf("snapshot integrity requires algorithm, canonicalization, and checksum")
	}
	if snapshot.Integrity.Signature == "" {
		if len(integrity) != 3 {
			return fmt.Errorf("snapshot signature metadata requires a signature")
		}
	} else if len(integrity) != 6 || integrity["signature"] == nil ||
		integrity["keyId"] == nil || integrity["signatureAlgorithm"] == nil {
		return fmt.Errorf("invalid snapshot signature metadata")
	}
	return nil
}

// UpdateTrustedSigningKeys is reserved for compatibility.
//
// Deprecated: This method always returns an error. Signing keys are unsupported.
func (p *Provider) UpdateTrustedSigningKeys(keys map[string]ed25519.PublicKey) error {
	p.lifecycleMu.RLock()
	defer p.lifecycleMu.RUnlock()
	if p.closed {
		return fmt.Errorf("provider is shut down")
	}
	return fmt.Errorf("snapshot signing is disabled")
}
