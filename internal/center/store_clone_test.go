package center

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/GuanceCloud/gfeature-go/pkg/gfeature"
)

func TestStoreRejectsSharedJSONGraphBeforeCloning(t *testing.T) {
	value := any([]any{true})
	for depth := 0; depth < 40; depth++ {
		value = []any{value, value}
	}
	snapshot := testCenterSnapshot()
	snapshot.Flags["graph"] = gfeature.Flag{
		Key: "graph", Type: gfeature.TypeObject, Enabled: true, OffVariant: "value",
		Variants: map[string]any{"value": value},
	}
	newStoreDone := make(chan error, 1)
	go func() {
		_, err := NewStore(snapshot, "")
		newStoreDone <- err
	}()
	assertGraphRejected(t, newStoreDone, "NewStore")

	store, err := NewStore(testCenterSnapshot(), "")
	if err != nil {
		t.Fatal(err)
	}
	updateDone := make(chan error, 1)
	go func() {
		_, err := store.UpdateFlag(gfeature.Flag{
			Key: "graph", Type: gfeature.TypeObject, Enabled: true, OffVariant: "value",
			Variants: map[string]any{"value": value},
		})
		updateDone <- err
	}()
	assertGraphRejected(t, updateDone, "UpdateFlag")
}

func assertGraphRejected(t *testing.T, done <-chan error, operation string) {
	t.Helper()
	select {
	case err := <-done:
		if err == nil {
			t.Fatalf("%s accepted an exponentially expanding JSON graph", operation)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("%s cloned an unbounded JSON graph before validation", operation)
	}
}

func TestStoreOwnsInitialSnapshotValues(t *testing.T) {
	snapshot := testCenterSnapshot()
	object := map[string][]int{"ids": {1, 2}}
	snapshot.Flags["object"] = objectFlag(object)
	store, err := NewStore(snapshot, "")
	if err != nil {
		t.Fatal(err)
	}
	object["ids"][0] = 9
	flag := snapshot.Flags["checkout.v2"]
	flag.Variants["on"] = false

	stored := store.Snapshot()
	if stored.Flags["checkout.v2"].Variants["on"] != true {
		t.Fatal("store retained the caller's variants map")
	}
	if got := stored.Flags["object"].Variants["value"].(map[string][]int)["ids"][0]; got != 1 {
		t.Fatalf("nested object value = %d", got)
	}
	if err := stored.VerifyIntegrity(nil, false); err != nil {
		t.Fatalf("stored integrity = %v", err)
	}
}

func TestStoreRejectsUnboundedDraftGrowth(t *testing.T) {
	snapshot := testCenterSnapshot()
	for index := len(snapshot.Flags); index < maxDraftFlags; index++ {
		key := fmt.Sprintf("flag-%d", index)
		snapshot.Flags[key] = gfeature.Flag{
			Key: key, Type: gfeature.TypeBoolean, Enabled: true, OffVariant: "off",
			Variants: map[string]any{"off": false},
		}
	}
	store, err := NewStore(snapshot, "")
	if err != nil {
		t.Fatal(err)
	}
	publishedCount := len(store.Snapshot().Flags)
	_, err = store.UpdateFlag(gfeature.Flag{
		Key: "one-too-many", Type: gfeature.TypeBoolean, Enabled: true,
		OffVariant: "off", Variants: map[string]any{"off": false},
	})
	if err == nil || !strings.Contains(err.Error(), "flag limit") {
		t.Fatalf("unbounded flag update error = %v", err)
	}
	if len(store.Snapshot().Flags) != publishedCount {
		t.Fatal("draft-only updates changed the published snapshot")
	}
}

func TestStoreOwnsUpdatedFlagAndSegment(t *testing.T) {
	store, err := NewStore(testCenterSnapshot(), "")
	if err != nil {
		t.Fatal(err)
	}
	object := map[string][]int{"ids": {1, 2}}
	if _, err := store.UpdateFlag(objectFlag(object)); err != nil {
		t.Fatal(err)
	}
	segment := gfeature.Segment{Key: "beta", Included: []string{"user-1"}}
	if _, err := store.UpdateSegment(segment); err != nil {
		t.Fatal(err)
	}
	object["ids"][0] = 9
	segment.Included[0] = "user-9"
	published, err := store.Publish()
	if err != nil {
		t.Fatal(err)
	}
	if got := published.Flags["object"].Variants["value"].(map[string][]int)["ids"][0]; got != 1 {
		t.Fatalf("updated nested object value = %d", got)
	}
	if got := published.Segments["beta"].Included[0]; got != "user-1" {
		t.Fatalf("updated segment member = %q", got)
	}
}

func objectFlag(value map[string][]int) gfeature.Flag {
	return gfeature.Flag{
		Key: "object", Type: gfeature.TypeObject, Enabled: true, OffVariant: "value",
		Variants: map[string]any{"value": value},
	}
}
