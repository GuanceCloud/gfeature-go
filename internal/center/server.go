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
	tokens := r.Header.Values("X-Token")
	if len(tokens) != 1 || tokens[0] == "" || len(tokens[0]) > 8192 || strings.ContainsAny(tokens[0], " ,\t\r\n") {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"errorCode": "UNAUTHENTICATED"})
		return
	}
	requestedEnvironment, ok := dataWayEnvironment(r.URL.RawQuery)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"errorCode": "INVALID_SCOPE"})
		return
	}
	if !tokenMatches(s.clientToken, tokens[0]) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"errorCode": "UNAUTHENTICATED"})
		return
	}
	_, environment := s.store.Scope()
	if requestedEnvironment != environment {
		http.NotFound(w, r)
		return
	}
	w.Header().Add("Vary", "X-Token, X-Application-Id")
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

// dataWayEnvironment validates the runtime query and returns the environment used by the reader.
func dataWayEnvironment(raw string) (string, bool) {
	if len(raw) > 8192 {
		return "", false
	}
	q, err := url.ParseQuery(raw)
	if err != nil || q.Has("token") {
		return "", false
	}
	for _, key := range []string{"environment", "project"} {
		values, present := q[key]
		if key == "project" && !present {
			continue
		}
		if len(values) != 1 || values[0] == "" || len(values[0]) > 256 || strings.ContainsAny(values[0], "\r\n\t") {
			return "", false
		}
	}
	return q.Get("environment"), len(q["to_headless"]) == 1 && q.Get("to_headless") == "true"
}
