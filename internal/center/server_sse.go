package center

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

const sseWriteTimeout = 5 * time.Second

func (s *Server) runtimeEvents(writer http.ResponseWriter, request *http.Request, parts []string) {
	snapshot := s.store.Snapshot()
	if parts != nil && (snapshot.Project != parts[4] || snapshot.Environment != parts[6]) {
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "scope not found"})
		return
	}
	_, ok := writer.(http.Flusher)
	if !ok {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "streaming is unsupported"})
		return
	}
	events, cancel, subscribed := s.store.TrySubscribe()
	if !subscribed {
		writeJSON(writer, http.StatusServiceUnavailable, map[string]string{"error": "too many SSE subscribers"})
		return
	}
	defer cancel()
	writer.Header().Set("Content-Type", "text/event-stream")
	writer.Header().Set("Cache-Control", "no-cache")
	writer.Header().Set("Connection", "keep-alive")
	writer.Header().Set("X-Accel-Buffering", "no")
	controller := http.NewResponseController(writer)
	if err := setSSEWriteDeadline(controller); err != nil {
		return
	}
	writer.WriteHeader(http.StatusOK)
	if err := controller.Flush(); err != nil {
		return
	}

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case event, open := <-events:
			if !open || setSSEWriteDeadline(controller) != nil || writeSnapshotEvent(writer, event) != nil {
				return
			}
			if err := controller.Flush(); err != nil {
				return
			}
		case <-heartbeat.C:
			if setSSEWriteDeadline(controller) != nil {
				return
			}
			if _, err := fmt.Fprint(writer, ": keepalive\n\n"); err != nil {
				return
			}
			if err := controller.Flush(); err != nil {
				return
			}
		case <-request.Context().Done():
			return
		}
	}
}

func setSSEWriteDeadline(controller *http.ResponseController) error {
	err := controller.SetWriteDeadline(time.Now().Add(sseWriteTimeout))
	if errors.Is(err, http.ErrNotSupported) {
		return nil
	}
	return err
}

func writeSnapshotEvent(writer http.ResponseWriter, event SnapshotEvent) error {
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(writer, "id: %d\nevent: snapshot\ndata: %s\n\n", event.Revision, payload)
	return err
}

func isRuntimeEvents(parts []string) bool {
	return len(parts) == 8 && parts[0] == "api" && parts[1] == "v1" && parts[2] == "runtime" && parts[3] == "projects" && parts[5] == "environments" && parts[7] == "events"
}
