package strictjson

import (
	"strings"
	"testing"
)

func TestRejectDuplicateKeysRejectsExcessiveNesting(t *testing.T) {
	payload := strings.Repeat("[", maxNestingDepth+1) + "0" + strings.Repeat("]", maxNestingDepth+1)
	if err := RejectDuplicateKeys([]byte(payload)); err == nil || !strings.Contains(err.Error(), "nesting exceeds") {
		t.Fatalf("RejectDuplicateKeys() error = %v, want nesting error", err)
	}
}

func TestRejectDuplicateKeysAllowsMaximumNesting(t *testing.T) {
	payload := strings.Repeat("[", maxNestingDepth) + "0" + strings.Repeat("]", maxNestingDepth)
	if err := RejectDuplicateKeys([]byte(payload)); err != nil {
		t.Fatalf("RejectDuplicateKeys() error = %v", err)
	}
}

func TestRejectDuplicateKeysRejectsInvalidUnicode(t *testing.T) {
	for _, payload := range [][]byte{
		{'{', '"', 'v', '"', ':', '"', 0xff, '"', '}'},
		[]byte(`{"v":"\ud800"}`),
		[]byte(`{"v":"\udc00"}`),
	} {
		if err := RejectDuplicateKeys(payload); err == nil {
			t.Fatalf("RejectDuplicateKeys() accepted %q", payload)
		}
	}
	if err := RejectDuplicateKeys([]byte(`{"v":"\ud83d\ude00"}`)); err != nil {
		t.Fatalf("RejectDuplicateKeys() rejected a surrogate pair: %v", err)
	}
}
