package center

import (
	"net/http"
	"strings"
)

func (s *Server) handleCORS(writer http.ResponseWriter, request *http.Request, parts []string) bool {
	origin := request.Header.Get("Origin")
	if origin == "" {
		return false
	}
	if isAdminRequest(parts) {
		if request.Method == http.MethodOptions {
			writeJSON(writer, http.StatusForbidden, map[string]string{"error": "admin CORS is disabled"})
			return true
		}
		return false
	}
	allowedOrigin, ok := s.corsOrigin(origin)
	if !ok {
		if request.Method == http.MethodOptions {
			writeJSON(writer, http.StatusForbidden, map[string]string{"error": "origin is not allowed"})
			return true
		}
		return false
	}
	writer.Header().Set("Access-Control-Allow-Origin", allowedOrigin)
	writer.Header().Add("Vary", "Origin")
	writer.Header().Set("Access-Control-Expose-Headers", "ETag")
	if request.Method != http.MethodOptions {
		return false
	}
	method := request.Header.Get("Access-Control-Request-Method")
	if method != http.MethodGet && method != http.MethodPost {
		writeJSON(writer, http.StatusMethodNotAllowed, map[string]string{"error": "CORS method is not allowed"})
		return true
	}
	requestedHeaders := strings.TrimSpace(request.Header.Get("Access-Control-Request-Headers"))
	if requestedHeaders == "" {
		requestedHeaders = "X-Token, X-Application-Id, Authorization, Content-Type, If-None-Match, Last-Event-ID, Traceparent, Tracestate, Baggage"
	}
	writer.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	writer.Header().Set("Access-Control-Allow-Headers", requestedHeaders)
	writer.Header().Set("Access-Control-Max-Age", "600")
	writer.Header().Add("Vary", "Access-Control-Request-Method")
	writer.Header().Add("Vary", "Access-Control-Request-Headers")
	writer.WriteHeader(http.StatusNoContent)
	return true
}

func (s *Server) corsOrigin(origin string) (string, bool) {
	if s.allowAnyOrigin {
		return "*", true
	}
	_, ok := s.allowedOrigins[strings.TrimSuffix(origin, "/")]
	return origin, ok
}
