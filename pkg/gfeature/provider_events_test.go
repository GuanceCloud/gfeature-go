package gfeature

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/open-feature/go-sdk/openfeature"
)

func TestProviderEventBufferRetainsLatestLifecycleEvent(t *testing.T) {
	provider := &Provider{
		events: make(chan openfeature.Event, 16),
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	for range cap(provider.events) {
		provider.emit(openfeature.Event{EventType: openfeature.ProviderConfigChange})
	}
	provider.emit(openfeature.Event{EventType: openfeature.ProviderStale})

	found := false
	for range cap(provider.events) {
		if (<-provider.events).EventType == openfeature.ProviderStale {
			found = true
		}
	}
	if !found {
		t.Fatal("latest lifecycle event was dropped")
	}
}

func TestDirectAndCompositeReceiveEverySharedChildEvent(t *testing.T) {
	snapshot := testSnapshot()
	child, err := newTestProvider(Config{Project: snapshot.Project, Environment: snapshot.Environment, InitialSnapshot: &snapshot})
	if err != nil {
		t.Fatal(err)
	}
	user := openfeature.EvaluationContext{}
	if err := child.Init(user); err != nil {
		t.Fatal(err)
	}
	defer child.Shutdown()
	root, err := NewMultiProvider(child)
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Init(user); err != nil {
		t.Fatal(err)
	}
	defer root.Shutdown()
	direct := child.EventChannel()
	composite := root.EventChannel()
	for revision := 2; revision <= 7; revision++ {
		if revision == 5 {
			// A caller can also subscribe to the child directly while only the composite is bound.
			child.Shutdown()
			direct = child.EventChannel()
		}
		child.emit(openfeature.Event{EventType: openfeature.ProviderConfigChange, ProviderEventDetails: openfeature.ProviderEventDetails{
			EventMetadata: map[string]any{"revision": revision},
		}})
		for _, stream := range []<-chan openfeature.Event{composite, direct} {
			select {
			case event := <-stream:
				if got := event.EventMetadata["revision"]; got != revision {
					t.Fatalf("revision = %v, want %d", got, revision)
				}
				if stream == direct && len(event.EventMetadata) != 1 {
					t.Fatal("composite mutated direct event metadata")
				}
			case <-time.After(time.Second):
				t.Fatalf("missing revision %d", revision)
			}
		}
	}
}
