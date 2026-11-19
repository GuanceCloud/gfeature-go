package center

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type deadlineResponseWriter struct {
	mu        sync.Mutex
	header    http.Header
	body      bytes.Buffer
	deadlines int
	flushes   chan struct{}
}

func (w *deadlineResponseWriter) Header() http.Header { return w.header }
func (w *deadlineResponseWriter) WriteHeader(int)     {}
func (w *deadlineResponseWriter) Write(payload []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.body.Write(payload)
}
func (w *deadlineResponseWriter) Flush() {
	select {
	case w.flushes <- struct{}{}:
	default:
	}
}
func (w *deadlineResponseWriter) SetWriteDeadline(time.Time) error {
	w.mu.Lock()
	w.deadlines++
	w.mu.Unlock()
	return nil
}

func TestRuntimeEventStreamSetsPerWriteDeadlines(t *testing.T) {
	store, err := NewStore(testCenterSnapshot(), "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	request := httptest.NewRequest(http.MethodGet, "/api/v1/runtime/projects/checkout/environments/test/events", nil).WithContext(ctx)
	writer := &deadlineResponseWriter{header: make(http.Header), flushes: make(chan struct{}, 4)}
	done := make(chan struct{})
	go func() {
		NewServer(store).Handler().ServeHTTP(writer, request)
		close(done)
	}()
	for count := 0; count < 2; count++ {
		select {
		case <-writer.flushes:
		case <-time.After(time.Second):
			t.Fatal("SSE response did not flush")
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("SSE handler did not stop after cancellation")
	}
	writer.mu.Lock()
	deadlines := writer.deadlines
	writer.mu.Unlock()
	if deadlines < 2 {
		t.Fatalf("SSE write deadlines = %d, want at least 2", deadlines)
	}
}

func TestRuntimeEventStreamPublishesSnapshotChanges(t *testing.T) {
	store, err := NewStore(testCenterSnapshot(), "secret")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(NewServer(store).Handler())
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/v1/runtime/projects/checkout/environments/test/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer secret")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || !strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("SSE status=%d content-type=%q", response.StatusCode, response.Header.Get("Content-Type"))
	}
	reader := bufio.NewReader(response.Body)
	initial, err := readSnapshotEvent(reader)
	if err != nil {
		t.Fatal(err)
	}
	if initial.Revision != 1 {
		t.Fatalf("initial event = %#v", initial)
	}
	published, err := store.Publish()
	if err != nil {
		t.Fatal(err)
	}
	event, err := readSnapshotEvent(reader)
	if err != nil {
		t.Fatal(err)
	}
	if event.Revision != published.Revision || event.ETag != published.ETag {
		t.Fatalf("published event = %#v, snapshot = %#v", event, published)
	}
}

func readSnapshotEvent(reader *bufio.Reader) (SnapshotEvent, error) {
	var event SnapshotEvent
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return SnapshotEvent{}, err
		}
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(line, "data:"))), &event); err != nil {
			return SnapshotEvent{}, fmt.Errorf("decode SSE event: %w", err)
		}
		return event, nil
	}
}
