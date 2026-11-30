package evaluator

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/cyberphone/json-canonicalization/go/src/webpki.org/jsoncanonicalizer"
)

// Seal calculates the checksum and optionally signs it with Ed25519.
func (s *Snapshot) Seal(keyID string, privateKey ed25519.PrivateKey) error {
	if len(privateKey) != 0 && len(privateKey) != ed25519.PrivateKeySize {
		return fmt.Errorf("invalid Ed25519 private key length")
	}
	if len(privateKey) != 0 && keyID == "" {
		return fmt.Errorf("private key requires key id")
	}
	if len(privateKey) == 0 && keyID != "" {
		return fmt.Errorf("key id requires a private key")
	}
	*s = s.UnsignedCopy()
	if len(privateKey) != 0 && s.GeneratedAt == "" {
		s.GeneratedAt = time.Now().UTC().Truncate(time.Second).Format(time.RFC3339)
	}
	if err := s.Validate(); err != nil {
		return err
	}
	payload, err := s.CanonicalPayload()
	if err != nil {
		return err
	}
	digest := sha256.Sum256(payload)
	integrity := &SnapshotIntegrity{
		Algorithm:        "sha256",
		Canonicalization: "JCS",
		Checksum:         hex.EncodeToString(digest[:]),
	}
	if len(privateKey) != 0 {
		integrity.KeyID = keyID
		integrity.SignatureAlgorithm = "ed25519"
		integrity.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(privateKey, digest[:]))
	}
	s.Integrity = integrity
	return nil
}

// VerifyIntegrity checks checksum-only snapshots. Signing is reserved.
func (s Snapshot) VerifyIntegrity(trustedKeys map[string]ed25519.PublicKey, requireSignature bool) error {
	if requireSignature || len(trustedKeys) != 0 {
		return fmt.Errorf("snapshot signing is disabled")
	}
	if s.Integrity == nil && len(s.rawDocument) != 0 && !s.matchesRawDocument() {
		return fmt.Errorf("snapshot changed after JSON decoding")
	}
	if i := s.Integrity; i != nil {
		if i.KeyID != "" || i.SignatureAlgorithm != "" || i.Signature != "" {
			return fmt.Errorf("snapshot signing is disabled")
		}
		if len(s.rawDocument) != 0 {
			var doc struct{ Integrity map[string]json.RawMessage }
			if err := json.Unmarshal(s.rawDocument, &doc); err != nil {
				return err
			}
			for _, key := range []string{"signature", "keyId", "signatureAlgorithm"} {
				if _, exists := doc.Integrity[key]; exists {
					return fmt.Errorf("snapshot signing is disabled")
				}
			}
		}
	}
	return s.verifyIntegrity(nil, false)
}

func (s Snapshot) verifyIntegrity(trustedKeys map[string]ed25519.PublicKey, requireSignature bool) error {
	if s.Integrity == nil {
		if requireSignature {
			return fmt.Errorf("snapshot signature is required")
		}
		return nil
	}
	if err := validateIntegrityShape(s.Integrity); err != nil {
		return err
	}
	payload, err := s.CanonicalPayload()
	if err != nil {
		return err
	}
	digest := sha256.Sum256(payload)
	expected := hex.EncodeToString(digest[:])
	if subtle.ConstantTimeCompare([]byte(expected), []byte(s.Integrity.Checksum)) != 1 {
		return fmt.Errorf("snapshot checksum mismatch")
	}
	if s.Integrity.Signature == "" {
		if requireSignature {
			return fmt.Errorf("snapshot signature is required")
		}
		return nil
	}
	publicKey, ok := trustedKeys[s.Integrity.KeyID]
	if !ok {
		return fmt.Errorf("snapshot signing key %q is not trusted", s.Integrity.KeyID)
	}
	if len(publicKey) != ed25519.PublicKeySize {
		return fmt.Errorf("snapshot signing key %q has invalid length", s.Integrity.KeyID)
	}
	signature, err := base64.StdEncoding.DecodeString(s.Integrity.Signature)
	if err != nil {
		return fmt.Errorf("decode snapshot signature: %w", err)
	}
	if !ed25519.Verify(publicKey, digest[:], signature) {
		return fmt.Errorf("snapshot signature verification failed")
	}
	return nil
}

// CanonicalPayload returns the JCS bytes covered by the snapshot checksum and signature.
func (s Snapshot) CanonicalPayload() ([]byte, error) {
	if len(s.rawDocument) > 0 {
		if !s.matchesRawDocument() {
			return nil, fmt.Errorf("snapshot changed after JSON decoding")
		}
		var document map[string]json.RawMessage
		if err := json.Unmarshal(s.rawDocument, &document); err != nil {
			return nil, fmt.Errorf("decode original snapshot document: %w", err)
		}
		delete(document, "integrity")
		payload, err := json.Marshal(document)
		if err != nil {
			return nil, fmt.Errorf("marshal original snapshot document: %w", err)
		}
		canonical, err := jsoncanonicalizer.Transform(payload)
		if err != nil {
			return nil, fmt.Errorf("canonicalize original snapshot document: %w", err)
		}
		return canonical, nil
	}
	s.Integrity = nil
	payload, err := json.Marshal(s)
	if err != nil {
		return nil, fmt.Errorf("marshal snapshot integrity payload: %w", err)
	}
	canonical, err := jsoncanonicalizer.Transform(payload)
	if err != nil {
		return nil, fmt.Errorf("canonicalize snapshot integrity payload: %w", err)
	}
	return canonical, nil
}
