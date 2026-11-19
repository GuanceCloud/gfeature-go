package center

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRuntimeCORSPreflightAndResponse(t *testing.T) {
	store, err := NewStore(testCenterSnapshot(), "secret")
	if err != nil {
		t.Fatal(err)
	}
	handler := NewServer(store, WithAllowedOrigins("https://app.example.test")).Handler()

	preflight := httptest.NewRequest(http.MethodOptions, "/api/v1/runtime/projects/checkout/environments/test/snapshot", nil)
	preflight.Header.Set("Origin", "https://app.example.test")
	preflight.Header.Set("Access-Control-Request-Method", http.MethodGet)
	preflight.Header.Set("Access-Control-Request-Headers", "authorization,if-none-match,x-datadog-trace-id")
	preflightResult := httptest.NewRecorder()
	handler.ServeHTTP(preflightResult, preflight)
	if preflightResult.Code != http.StatusNoContent {
		t.Fatalf("preflight status = %d", preflightResult.Code)
	}
	if got := preflightResult.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example.test" {
		t.Fatalf("allow origin = %q", got)
	}
	if got := preflightResult.Header().Get("Access-Control-Allow-Headers"); got != "authorization,if-none-match,x-datadog-trace-id" {
		t.Fatalf("allow headers = %q", got)
	}

	request := httptest.NewRequest(http.MethodGet, "/api/v1/runtime/projects/checkout/environments/test/snapshot", nil)
	request.Header.Set("Origin", "https://app.example.test")
	request.Header.Set("Authorization", "Bearer secret")
	result := httptest.NewRecorder()
	handler.ServeHTTP(result, request)
	if result.Code != http.StatusOK || result.Header().Get("Access-Control-Expose-Headers") != "ETag" {
		t.Fatalf("runtime status=%d expose=%q", result.Code, result.Header().Get("Access-Control-Expose-Headers"))
	}
}

func TestCORSRejectsUnknownOriginAndAdminPreflight(t *testing.T) {
	store, err := NewStore(testCenterSnapshot(), "secret")
	if err != nil {
		t.Fatal(err)
	}
	handler := NewServer(store, WithAllowedOrigins("https://app.example.test")).Handler()

	for name, target := range map[string]string{
		"unknown origin": "/api/v1/runtime/projects/checkout/environments/test/snapshot",
		"admin endpoint": "/api/v1/admin/projects/checkout/environments/test/publish",
	} {
		t.Run(name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodOptions, target, nil)
			request.Header.Set("Origin", map[string]string{"unknown origin": "https://other.example.test", "admin endpoint": "https://app.example.test"}[name])
			request.Header.Set("Access-Control-Request-Method", http.MethodPost)
			result := httptest.NewRecorder()
			handler.ServeHTTP(result, request)
			if result.Code != http.StatusForbidden || result.Header().Get("Access-Control-Allow-Origin") != "" {
				t.Fatalf("status=%d allow-origin=%q", result.Code, result.Header().Get("Access-Control-Allow-Origin"))
			}
		})
	}
}
