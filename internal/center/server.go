package center

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
)

type Server struct {
	clientToken    string
	store          *Store
	allowedOrigins map[string]struct{}
	allowAnyOrigin bool
}

type ServerOption func(*Server)

func NewServer(store *Store, options ...ServerOption) *Server {
	server := &Server{store: store, allowedOrigins: make(map[string]struct{})}
	for _, option := range options {
		option(server)
	}
	return server
}

// WithDataWay configures the mock workspace credential for its seeded project and environment.
func WithDataWay(clientToken string) ServerOption {
	return func(s *Server) { s.clientToken = clientToken }
}

func WithAllowedOrigins(origins ...string) ServerOption {
	return func(server *Server) {
		for _, origin := range origins {
			origin = strings.TrimSpace(strings.TrimSuffix(origin, "/"))
			if origin == "*" {
				server.allowAnyOrigin = true
			} else if origin != "" {
				server.allowedOrigins[origin] = struct{}{}
			}
		}
	}
}

func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(s.serveHTTP)
}

func (s *Server) serveHTTP(writer http.ResponseWriter, request *http.Request) {
	parts := pathParts(request.URL.EscapedPath())
	if s.handleCORS(writer, request, parts) {
		return
	}
	if len(parts) >= 2 && parts[0] == "v1" && parts[1] == "gfeature" {
		s.dataWayRuntime(writer, request, parts[2:])
		return
	}
	if request.URL.Path == "/healthz" {
		writeJSON(writer, http.StatusOK, map[string]string{"status": "ok"})
		return
	}
	if !s.authorized(request, isAdminRequest(parts)) {
		writeJSON(writer, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}

	switch {
	case request.Method == http.MethodGet && isRuntimeSnapshot(parts):
		s.runtimeSnapshot(writer, request, parts)
	case request.Method == http.MethodGet && isRuntimeEvents(parts):
		s.runtimeEvents(writer, request, parts)
	case request.Method == http.MethodPut && isAdminFlag(parts):
		s.updateFlag(writer, request, parts)
	case request.Method == http.MethodPut && isAdminSegment(parts):
		s.updateSegment(writer, request, parts)
	case request.Method == http.MethodPost && isAdminPublish(parts):
		s.publish(writer, parts)
	case request.Method == http.MethodPost && isOFREPSingle(parts):
		s.evaluateSingle(writer, request, lastPathValue(parts))
	case request.Method == http.MethodPost && isOFREPBulk(parts):
		s.evaluateBulk(writer, request)
	default:
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "not found"})
	}
}

func (s *Server) authorized(request *http.Request, admin bool) bool {
	token := request.Header.Get("X-API-Key")
	if fields := strings.Fields(request.Header.Get("Authorization")); len(fields) == 2 && strings.EqualFold(fields[0], "Bearer") {
		token = fields[1]
	}
	if !admin && request.Header.Get("X-Token") != "" {
		token = request.Header.Get("X-Token")
	}
	if admin {
		return (s.clientToken == "" || s.store.adminAPIKey != "") && s.store.AuthorizedAdmin(token)
	}
	return (s.clientToken == "" || s.store.runtimeAPIKey != "") && s.store.AuthorizedRuntime(token)
}

func isAdminRequest(parts []string) bool {
	return len(parts) > 2 && parts[0] == "api" && parts[1] == "v1" && parts[2] == "admin"
}

func pathParts(path string) []string {
	trimmed := strings.Trim(path, "/")
	if trimmed == "" {
		return nil
	}
	rawParts := strings.Split(trimmed, "/")
	parts := make([]string, 0, len(rawParts))
	for _, raw := range rawParts {
		part, err := url.PathUnescape(raw)
		if err != nil {
			parts = append(parts, raw)
			continue
		}
		parts = append(parts, part)
	}
	return parts
}

func lastPathValue(parts []string) string {
	if len(parts) == 0 {
		return ""
	}
	return parts[len(parts)-1]
}

func isRuntimeSnapshot(parts []string) bool {
	return len(parts) == 8 && parts[0] == "api" && parts[1] == "v1" && parts[2] == "runtime" && parts[3] == "projects" && parts[5] == "environments" && parts[7] == "snapshot"
}

func isAdminFlag(parts []string) bool {
	return len(parts) == 9 && parts[0] == "api" && parts[1] == "v1" && parts[2] == "admin" && parts[3] == "projects" && parts[5] == "environments" && parts[7] == "flags"
}

func isAdminSegment(parts []string) bool {
	return len(parts) == 9 && parts[0] == "api" && parts[1] == "v1" && parts[2] == "admin" && parts[3] == "projects" && parts[5] == "environments" && parts[7] == "segments"
}

func isAdminPublish(parts []string) bool {
	return len(parts) == 8 && parts[0] == "api" && parts[1] == "v1" && parts[2] == "admin" && parts[3] == "projects" && parts[5] == "environments" && parts[7] == "publish"
}

func isOFREPBulk(parts []string) bool {
	return len(parts) == 4 && parts[0] == "ofrep" && parts[1] == "v1" && parts[2] == "evaluate" && parts[3] == "flags"
}

func isOFREPSingle(parts []string) bool {
	return len(parts) == 5 && parts[0] == "ofrep" && parts[1] == "v1" && parts[2] == "evaluate" && parts[3] == "flags"
}

func writeJSON(writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	if err := json.NewEncoder(writer).Encode(value); err != nil {
		return
	}
}

// dataWayRuntime models a single workspace. Production obtains the workspace from Kodo.
func (s *Server) dataWayRuntime(w http.ResponseWriter, r *http.Request, parts []string) {
	if s.clientToken == "" {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	token := q.Get("token")
	if token == "" {
		token = r.Header.Get("X-Token")
	}
	if !tokenMatches(s.clientToken, token) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid client token"})
		return
	}
	project, environment := s.store.Scope()
	if q.Get("project") != project || q.Get("environment") != environment {
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodGet && len(parts) == 1 {
		switch parts[0] {
		case "healthz":
			writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
			return
		case "snapshot":
			s.runtimeSnapshot(w, r, nil)
			return
		case "events":
			s.runtimeEvents(w, r, nil)
			return
		}
	}
	if r.Method == http.MethodPost && isOFREPBulk(parts) {
		s.evaluateBulk(w, r)
		return
	}
	if r.Method == http.MethodPost && isOFREPSingle(parts) {
		s.evaluateSingle(w, r, lastPathValue(parts))
		return
	}
	http.NotFound(w, r)
}
