package gfeature

import (
	"maps"
	"reflect"
	"slices"
	"sort"
	"time"

	"github.com/open-feature/go-sdk/openfeature"
)

func (p *Provider) markRefreshFailure(err error, transient, emitEvent bool) {
	p.mu.Lock()
	p.blocked = p.blocked || !transient
	canFallback := p.snapshot != nil && !p.blocked
	wasStale := p.stale
	p.stale = canFallback
	p.lastError = err.Error()
	p.lastErrorAt = time.Now()
	p.lastErrorOp = "refresh"
	p.mu.Unlock()
	p.logger.Warn("gfeature snapshot refresh failed", "error", err)
	if canFallback && !wasStale && emitEvent {
		p.emitStale(err.Error())
		return
	}
	if !canFallback && emitEvent {
		p.emit(openfeature.Event{
			ProviderName: p.Metadata().Name,
			EventType:    openfeature.ProviderError,
			ProviderEventDetails: openfeature.ProviderEventDetails{
				Message:   err.Error(),
				ErrorCode: openfeature.ProviderNotReadyCode,
			},
		})
	}
}

func (p *Provider) emitStale(message string) {
	p.emit(openfeature.Event{
		ProviderName: p.Metadata().Name,
		EventType:    openfeature.ProviderStale,
		ProviderEventDetails: openfeature.ProviderEventDetails{
			Message:   message,
			ErrorCode: openfeature.GeneralCode,
		},
	})
}

func (p *Provider) emitReady(revision int64) {
	p.emit(openfeature.Event{
		ProviderName: p.Metadata().Name,
		EventType:    openfeature.ProviderReady,
		ProviderEventDetails: openfeature.ProviderEventDetails{
			Message:       "gfeature snapshot refresh recovered",
			EventMetadata: map[string]any{"revision": revision},
		},
	})
}

func (p *Provider) emit(event openfeature.Event) {
	p.lifecycleMu.Lock()
	var dropped openfeature.EventType
	for owner := range p.owners {
		if owner == nil {
			continue
		}
		// OpenFeature's composite adds its provider name and type to the event.
		copy := event
		copy.EventMetadata = maps.Clone(event.EventMetadata)
		copy.FlagChanges = slices.Clone(event.FlagChanges)
		if kind := enqueueEvent(owner.events, copy); kind != "" {
			dropped = kind
		}
	}
	if _, direct := p.owners[nil]; direct || p.eventsRequested || len(p.owners) == 0 {
		if kind := enqueueEvent(p.events, event); kind != "" {
			dropped = kind
		}
	}
	p.lifecycleMu.Unlock()
	if dropped != "" {
		p.logger.Warn("gfeature provider event buffer replaced oldest event", "dropped_event_type", dropped, "event_type", event.EventType)
	}
}

// Producers hold lifecycleMu. A slow listener keeps the most recent events.
func enqueueEvent(events chan openfeature.Event, event openfeature.Event) openfeature.EventType {
	select {
	case events <- event:
		return ""
	default:
	}
	var dropped openfeature.Event
	select {
	case dropped = <-events:
	default:
	}
	events <- event
	return dropped.EventType
}

func changedFlagKeys(current, next *Snapshot) []string {
	keys := make(map[string]struct{})
	changedSegments := make(map[string]struct{})
	if current != nil && next != nil {
		for key, segment := range current.Segments {
			if nextSegment, ok := next.Segments[key]; !ok || !reflect.DeepEqual(segment, nextSegment) {
				changedSegments[key] = struct{}{}
			}
		}
		for key, segment := range next.Segments {
			if currentSegment, ok := current.Segments[key]; !ok || !reflect.DeepEqual(segment, currentSegment) {
				changedSegments[key] = struct{}{}
			}
		}
	}
	if current != nil {
		for key, flag := range current.Flags {
			if nextFlag, ok := next.Flags[key]; !ok || !reflect.DeepEqual(flag, nextFlag) {
				keys[key] = struct{}{}
			}
		}
	}
	if next != nil {
		for key, flag := range next.Flags {
			if current == nil {
				keys[key] = struct{}{}
				continue
			}
			if currentFlag, ok := current.Flags[key]; !ok || !reflect.DeepEqual(flag, currentFlag) {
				keys[key] = struct{}{}
				continue
			}
			for _, rule := range flag.Rules {
				if _, changed := changedSegments[rule.Segment]; changed {
					keys[key] = struct{}{}
					break
				}
			}
		}
	}
	addPrerequisiteDependents(keys, current, next)
	result := make([]string, 0, len(keys))
	for key := range keys {
		result = append(result, key)
	}
	sort.Strings(result)
	return result
}

func addPrerequisiteDependents(changed map[string]struct{}, snapshots ...*Snapshot) {
	reverse := make(map[string][]string)
	for _, snapshot := range snapshots {
		if snapshot == nil {
			continue
		}
		for dependent, flag := range snapshot.Flags {
			for _, prerequisite := range flag.Prerequisites {
				reverse[prerequisite.FlagKey] = append(reverse[prerequisite.FlagKey], dependent)
			}
		}
	}
	queue := make([]string, 0, len(changed))
	for key := range changed {
		queue = append(queue, key)
	}
	for len(queue) > 0 {
		key := queue[0]
		queue = queue[1:]
		for _, dependent := range reverse[key] {
			if _, exists := changed[dependent]; exists {
				continue
			}
			changed[dependent] = struct{}{}
			queue = append(queue, dependent)
		}
	}
}
