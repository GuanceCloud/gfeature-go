package gfeature

import (
	"strings"
	"testing"
)

func TestDecodeJSONLimitRejectsAmbiguousJSON(t *testing.T) {
	for _, payload := range []string{
		`{"key":"first","key":"last"}`,
		`{"key":"value"} {"key":"other"}`,
		`{"value":` + strings.Repeat("[", 129) + `0` + strings.Repeat("]", 129) + `}`,
	} {
		var result map[string]any
		if err := decodeJSONLimit(strings.NewReader(payload), 1<<20, &result); err == nil {
			t.Fatalf("decodeJSONLimit() accepted %q", payload)
		}
	}
}
