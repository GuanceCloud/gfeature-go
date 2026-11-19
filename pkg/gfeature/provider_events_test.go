package gfeature

import (
	"io"
	"log/slog"
	"testing"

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
