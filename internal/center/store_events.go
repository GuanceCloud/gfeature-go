package center

import (
	"sync"

	"github.com/GuanceCloud/gfeature-go/pkg/evaluator"
)

type SnapshotEvent struct {
	Revision int64  `json:"revision"`
	ETag     string `json:"etag"`
}

func (s *Store) Subscribe() (<-chan SnapshotEvent, func()) {
	s.mu.Lock()
	id := s.nextID
	s.nextID++
	stream := make(chan SnapshotEvent, 8)
	s.subscribers[id] = stream
	stream <- snapshotEvent(s.published)
	s.mu.Unlock()

	var once sync.Once
	cancel := func() {
		once.Do(func() {
			s.mu.Lock()
			if subscriber, exists := s.subscribers[id]; exists {
				delete(s.subscribers, id)
				close(subscriber)
			}
			s.mu.Unlock()
		})
	}
	return stream, cancel
}

func (s *Store) notifyLocked(event SnapshotEvent) {
	for _, stream := range s.subscribers {
		select {
		case stream <- event:
			continue
		default:
		}
		select {
		case <-stream:
		default:
		}
		select {
		case stream <- event:
		default:
		}
	}
}

func snapshotEvent(snapshot evaluator.Snapshot) SnapshotEvent {
	return SnapshotEvent{Revision: snapshot.Revision, ETag: snapshot.ETag}
}
