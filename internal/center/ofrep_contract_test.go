package center

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/GuanceCloud/gfeature-go/pkg/gfeature"
)

func TestOFREPCoreContract(t *testing.T) {
	store, err := NewStore(testCenterSnapshot(), "runtime-secret", WithAdminAPIKey("admin-secret"))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(NewServer(store).Handler())
	defer server.Close()

	request := newOFREPRequest(t, server.URL+"/ofrep/v1/evaluate/flags/checkout.v2", `{"context":{"plan":"pro"}}`)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	failure := decodeFailure(t, response)
	if response.StatusCode != http.StatusBadRequest || failure.ErrorCode != "TARGETING_KEY_MISSING" || failure.Key != "checkout.v2" {
		t.Fatalf("missing targeting key response: status=%d body=%#v", response.StatusCode, failure)
	}

	request = newOFREPRequest(t, server.URL+"/ofrep/v1/evaluate/flags/missing", `{"context":{"targetingKey":"user-1"}}`)
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	failure = decodeFailure(t, response)
	if response.StatusCode != http.StatusNotFound || failure.ErrorCode != gfeature.ErrorFlagNotFound || failure.Key != "missing" {
		t.Fatalf("missing flag response: status=%d body=%#v", response.StatusCode, failure)
	}

	request = newOFREPRequest(t, server.URL+"/ofrep/v1/evaluate/flags", `{"context":{"targetingKey":"user-1","plan":"free"}}`)
	request.Header.Del("Authorization")
	request.Header.Set("X-API-Key", "runtime-secret")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || response.Header.Get("ETag") != "snapshot-1" {
		t.Fatalf("bulk response: status=%d etag=%q", response.StatusCode, response.Header.Get("ETag"))
	}
	var bulk struct {
		Flags []evaluationResponse `json:"flags"`
	}
	if err := json.NewDecoder(response.Body).Decode(&bulk); err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if len(bulk.Flags) != 1 || bulk.Flags[0].Key != "checkout.v2" || bulk.Flags[0].Reason != "STATIC" {
		t.Fatalf("bulk flags = %#v", bulk.Flags)
	}

	request = newOFREPRequest(t, server.URL+"/ofrep/v1/evaluate/flags", `{"context":{"targetingKey":"user-1","plan":"pro"}}`)
	request.Header.Set("If-None-Match", "snapshot-1")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("conditional bulk status = %d", response.StatusCode)
	}
	bulk.Flags = nil
	if err := json.NewDecoder(response.Body).Decode(&bulk); err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if len(bulk.Flags) != 1 || bulk.Flags[0].Value != true {
		t.Fatalf("context-sensitive bulk flags = %#v", bulk.Flags)
	}

	for _, body := range []string{
		`{"context":{"targetingKey":"user-1"},"unknown":true}`,
		`{"context":{"targetingKey":"user-1"},"context":{"targetingKey":"user-2"}}`,
		`{"context":{"targetingKey":"user-1"}} {}`,
	} {
		request = newOFREPRequest(t, server.URL+"/ofrep/v1/evaluate/flags", body)
		response, err = http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		failure = decodeFailure(t, response)
		if response.StatusCode != http.StatusBadRequest || failure.ErrorCode != gfeature.ErrorParse {
			t.Fatalf("strict request response: status=%d body=%#v", response.StatusCode, failure)
		}
	}

	for _, body := range []string{
		`{"context":{"targetingKey":"user-1","unsafe":9007199254740992}}`,
		`{"context":{"targetingKey":"user-1","items":[` + strings.Repeat("0,", 100_000) + `0]}}`,
	} {
		request = newOFREPRequest(t, server.URL+"/ofrep/v1/evaluate/flags", body)
		response, err = http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		failure = decodeFailure(t, response)
		if response.StatusCode != http.StatusBadRequest || failure.ErrorCode != gfeature.ErrorInvalidContext {
			t.Fatalf("invalid context response: status=%d body=%#v", response.StatusCode, failure)
		}
	}
}

func TestMockCenterSeparatesRuntimeAndAdminCredentials(t *testing.T) {
	store, err := NewStore(testCenterSnapshot(), "runtime-secret", WithAdminAPIKey("admin-secret"))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(NewServer(store).Handler())
	defer server.Close()
	url := server.URL + "/api/v1/admin/projects/checkout/environments/test/publish"

	request, _ := http.NewRequest(http.MethodPost, url, nil)
	request.Header.Set("Authorization", "Bearer runtime-secret")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("runtime credential admin status = %d", response.StatusCode)
	}

	request, _ = http.NewRequest(http.MethodPost, url, nil)
	request.Header.Set("Authorization", "Bearer admin-secret")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("admin credential status = %d", response.StatusCode)
	}
}

func newOFREPRequest(t *testing.T, url, body string) *http.Request {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer runtime-secret")
	request.Header.Set("Content-Type", "application/json")
	return request
}

func decodeFailure(t *testing.T, response *http.Response) evaluationFailure {
	t.Helper()
	defer response.Body.Close()
	var failure evaluationFailure
	if err := json.NewDecoder(response.Body).Decode(&failure); err != nil {
		t.Fatal(err)
	}
	return failure
}
