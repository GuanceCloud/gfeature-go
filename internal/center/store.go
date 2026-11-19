package center

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/GuanceCloud/gfeature-go/pkg/evaluator"
)

const (
	maxDraftFlags    = 1000
	maxDraftSegments = 1000
	maxDraftBytes    = 8 << 20
)

type StoreOption func(*Store) error

type Store struct {
	mu            sync.RWMutex
	published     evaluator.Snapshot
	draft         evaluator.Snapshot
	runtimeAPIKey string
	adminAPIKey   string

	signingKey   ed25519.PrivateKey
	signingKeyID string
	subscribers  map[uint64]chan SnapshotEvent
	nextID       uint64
}

func NewStore(snapshot evaluator.Snapshot, apiKey string, options ...StoreOption) (*Store, error) {
	store := &Store{
		runtimeAPIKey: apiKey,
		adminAPIKey:   apiKey,
		subscribers:   make(map[uint64]chan SnapshotEvent),
	}
	for _, option := range options {
		if err := option(store); err != nil {
			return nil, err
		}
	}
	if snapshot.ETag == "" {
		snapshot.ETag = fmt.Sprintf("snapshot-%d", snapshot.Revision)
	}
	if snapshot.GeneratedAt == "" {
		snapshot.GeneratedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if err := store.seal(&snapshot); err != nil {
		return nil, err
	}
	snapshot = cloneSnapshot(snapshot)
	if err := validateDraftSize(snapshot); err != nil {
		return nil, err
	}
	store.published = cloneSnapshot(snapshot)
	store.draft = cloneSnapshot(snapshot)
	return store, nil
}

// WithAdminAPIKey separates mock-center mutation credentials from runtime
// evaluation and snapshot credentials.
func WithAdminAPIKey(apiKey string) StoreOption {
	return func(store *Store) error {
		store.adminAPIKey = apiKey
		return nil
	}
}

func WithSigningKey(keyID string, privateKey ed25519.PrivateKey) StoreOption {
	key := append(ed25519.PrivateKey(nil), privateKey...)
	return func(store *Store) error {
		if keyID == "" {
			return fmt.Errorf("signing key id is required")
		}
		if len(key) != ed25519.PrivateKeySize {
			return fmt.Errorf("invalid Ed25519 private key length")
		}
		store.signingKeyID = keyID
		store.signingKey = key
		return nil
	}
}

func (s *Store) Authorized(token string) bool {
	return s.AuthorizedRuntime(token)
}

func (s *Store) AuthorizedRuntime(token string) bool {
	return tokenMatches(s.runtimeAPIKey, token)
}

func (s *Store) AuthorizedAdmin(token string) bool {
	return tokenMatches(s.adminAPIKey, token)
}

func tokenMatches(expected, actual string) bool {
	if expected == "" {
		return true
	}
	expectedDigest := sha256.Sum256([]byte(expected))
	actualDigest := sha256.Sum256([]byte(actual))
	return subtle.ConstantTimeCompare(expectedDigest[:], actualDigest[:]) == 1
}

func (s *Store) Snapshot() evaluator.Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneSnapshot(s.published)
}

func (s *Store) UpdateFlag(flag evaluator.Flag) (evaluator.Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	candidate := cloneSnapshot(s.draft)
	if candidate.Flags == nil {
		candidate.Flags = make(map[string]evaluator.Flag)
	}
	if _, exists := candidate.Flags[flag.Key]; !exists && len(candidate.Flags) >= maxDraftFlags {
		return evaluator.Snapshot{}, fmt.Errorf("draft flag limit %d exceeded", maxDraftFlags)
	}
	candidate.Flags[flag.Key] = flag
	if err := s.sealAndValidate(&candidate); err != nil {
		return evaluator.Snapshot{}, err
	}
	s.draft = cloneSnapshot(candidate)
	return cloneSnapshot(candidate), nil
}

func (s *Store) UpdateSegment(segment evaluator.Segment) (evaluator.Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	candidate := cloneSnapshot(s.draft)
	if candidate.Segments == nil {
		candidate.Segments = make(map[string]evaluator.Segment)
	}
	if _, exists := candidate.Segments[segment.Key]; !exists && len(candidate.Segments) >= maxDraftSegments {
		return evaluator.Snapshot{}, fmt.Errorf("draft segment limit %d exceeded", maxDraftSegments)
	}
	candidate.Segments[segment.Key] = segment
	if err := s.sealAndValidate(&candidate); err != nil {
		return evaluator.Snapshot{}, err
	}
	s.draft = cloneSnapshot(candidate)
	return cloneSnapshot(candidate), nil
}

func (s *Store) Publish() (evaluator.Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	candidate := cloneSnapshot(s.draft)
	candidate.Revision = s.published.Revision + 1
	candidate.ETag = fmt.Sprintf("snapshot-%d", candidate.Revision)
	candidate.GeneratedAt = time.Now().UTC().Format(time.RFC3339)
	if err := s.sealAndValidate(&candidate); err != nil {
		return evaluator.Snapshot{}, err
	}
	s.published = cloneSnapshot(candidate)
	s.draft = cloneSnapshot(candidate)
	s.notifyLocked(snapshotEvent(candidate))
	return cloneSnapshot(candidate), nil
}

func (s *Store) seal(snapshot *evaluator.Snapshot) error {
	return snapshot.Seal(s.signingKeyID, s.signingKey)
}

func (s *Store) sealAndValidate(snapshot *evaluator.Snapshot) error {
	if err := s.seal(snapshot); err != nil {
		return err
	}
	return validateDraftSize(*snapshot)
}

func validateDraftSize(snapshot evaluator.Snapshot) error {
	if len(snapshot.Flags) > maxDraftFlags || len(snapshot.Segments) > maxDraftSegments {
		return fmt.Errorf("draft object limit exceeded")
	}
	payload, err := json.Marshal(snapshot)
	if err != nil {
		return fmt.Errorf("encode draft: %w", err)
	}
	if len(payload) > maxDraftBytes {
		return fmt.Errorf("draft exceeds %d bytes", maxDraftBytes)
	}
	return nil
}

func (s *Store) Scope() (string, string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.published.Project, s.published.Environment
}
