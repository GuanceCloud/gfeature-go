package gfeature

import (
	"context"
	"crypto/ed25519"
	"fmt"
)

func (p *Provider) validateSnapshot(snapshot Snapshot) error {
	if err := snapshot.Validate(); err != nil {
		return err
	}
	p.trustMu.RLock()
	defer p.trustMu.RUnlock()
	return snapshot.VerifyIntegrity(p.trustedKeys, p.config.RequireSignedSnapshots)
}

// UpdateTrustedSigningKeys atomically replaces the application-owned trust
// bundle. The current snapshot must verify under the new bundle, which makes
// accidental removal of an active signing key fail safely.
func (p *Provider) UpdateTrustedSigningKeys(keys map[string]ed25519.PublicKey) error {
	ctx, finish, err := p.beginOperation(context.Background())
	if err != nil {
		return err
	}
	defer finish()
	cloned := cloneSigningKeys(keys)
	for keyID, key := range cloned {
		if keyID == "" || len(key) != ed25519.PublicKeySize {
			return fmt.Errorf("invalid Ed25519 public key %q", keyID)
		}
	}
	if err := p.acquireRefresh(ctx); err != nil {
		return fmt.Errorf("provider is shut down: %w", err)
	}
	defer p.releaseRefresh()
	if current := p.currentSnapshot(); current != nil {
		if err := current.VerifyIntegrity(cloned, p.config.RequireSignedSnapshots); err != nil {
			return fmt.Errorf("current snapshot does not trust the new key bundle: %w", err)
		}
	}
	p.lifecycleMu.RLock()
	defer p.lifecycleMu.RUnlock()
	if p.closed {
		return fmt.Errorf("provider is shut down")
	}
	p.trustMu.Lock()
	p.trustedKeys = cloned
	p.trustMu.Unlock()
	p.logger.Info("gfeature trusted signing keys updated", "key_count", len(cloned))
	return nil
}
