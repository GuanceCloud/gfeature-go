package center

import (
	"net/http"

	"github.com/GuanceCloud/gfeature-go/pkg/evaluator"
)

func (s *Server) updateFlag(writer http.ResponseWriter, request *http.Request, parts []string) {
	if !s.scopeExists(parts) {
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "scope not found"})
		return
	}
	var flag evaluator.Flag
	if err := decodeRequestJSON(writer, request, &flag); err != nil {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	key := lastPathValue(parts)
	if flag.Key == "" {
		flag.Key = key
	}
	if flag.Key != key {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "flag key does not match URL"})
		return
	}
	snapshot, err := s.store.UpdateFlag(flag)
	if err != nil {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(writer, http.StatusOK, snapshot)
}

func (s *Server) updateSegment(writer http.ResponseWriter, request *http.Request, parts []string) {
	if !s.scopeExists(parts) {
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "scope not found"})
		return
	}
	var segment evaluator.Segment
	if err := decodeRequestJSON(writer, request, &segment); err != nil {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	key := lastPathValue(parts)
	if segment.Key == "" {
		segment.Key = key
	}
	if segment.Key != key {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "segment key does not match URL"})
		return
	}
	snapshot, err := s.store.UpdateSegment(segment)
	if err != nil {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(writer, http.StatusOK, snapshot)
}

func (s *Server) publish(writer http.ResponseWriter, parts []string) {
	if !s.scopeExists(parts) {
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "scope not found"})
		return
	}
	published, err := s.store.Publish()
	if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(writer, http.StatusOK, published)
}

func (s *Server) scopeExists(parts []string) bool {
	snapshot := s.store.Snapshot()
	return snapshot.Project == parts[4] && snapshot.Environment == parts[6]
}
