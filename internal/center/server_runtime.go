package center

import "net/http"

func (s *Server) runtimeSnapshot(writer http.ResponseWriter, request *http.Request, parts []string) {
	snapshot := s.store.Snapshot()
	if parts != nil && (snapshot.Project != parts[4] || snapshot.Environment != parts[6]) {
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "scope not found"})
		return
	}
	writer.Header().Set("ETag", snapshot.ETag)
	if request.Header.Get("If-None-Match") == snapshot.ETag {
		writer.WriteHeader(http.StatusNotModified)
		return
	}
	writeJSON(writer, http.StatusOK, snapshot)
}
