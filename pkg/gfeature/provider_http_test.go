package gfeature

import (
	"net/url"
	"testing"
)

func TestRuntimeURLsEscapeScopeAsPathSegments(t *testing.T) {
	config := Config{
		Endpoint: "https://flags.example.test/base",
		Project:  "team/a", Environment: "prod blue",
	}
	for _, build := range []struct {
		name     string
		resource string
		url      func(Config) (string, error)
	}{
		{name: "snapshot", resource: "snapshot", url: runtimeSnapshotURL},
		{name: "events", resource: "events", url: runtimeEventsURL},
	} {
		t.Run(build.name, func(t *testing.T) {
			value, err := build.url(config)
			if err != nil {
				t.Fatal(err)
			}
			parsed, err := url.Parse(value)
			if err != nil {
				t.Fatal(err)
			}
			want := "/base/api/v1/runtime/projects/team%2Fa/environments/prod%20blue/" + build.resource
			if parsed.EscapedPath() != want {
				t.Fatalf("escaped path = %q, want %q", parsed.EscapedPath(), want)
			}
		})
	}
}
