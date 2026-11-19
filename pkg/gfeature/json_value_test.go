package gfeature

import (
	"fmt"
	"testing"
	"time"

	"github.com/open-feature/go-sdk/openfeature"
)

func TestJSONGraphWorkBudgetRejectsSharedDAGs(t *testing.T) {
	value := any([]any{true})
	for depth := 0; depth < 40; depth++ {
		value = []any{value, value}
	}

	snapshot := testSnapshot()
	snapshot.Flags["graph"] = Flag{
		Key: "graph", Type: TypeObject, Enabled: true, OffVariant: "value",
		Variants: map[string]any{"value": value},
	}
	snapshotDone := make(chan error, 1)
	go func() { snapshotDone <- snapshot.Validate() }()
	select {
	case err := <-snapshotDone:
		if err == nil {
			t.Fatal("Validate() accepted an exponentially expanding JSON graph")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("snapshot JSON graph validation exceeded its work budget")
	}

	contextDone := make(chan error, 1)
	go func() {
		_, err := normalizeEvaluationContext(openfeature.FlattenedContext{"graph": value})
		contextDone <- err
	}()
	select {
	case err := <-contextDone:
		if err == nil {
			t.Fatal("evaluation context accepted an exponentially expanding JSON graph")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("evaluation-context JSON graph validation exceeded its work budget")
	}
}

func TestSnapshotGraphBudgetCoversSharedProtocolStructures(t *testing.T) {
	const width = 10_000
	rules := make([]Rule, width)
	serve := &Serve{Variant: "on"}
	for index := range rules {
		rules[index] = Rule{ID: fmt.Sprintf("rule-%d", index), Serve: serve}
	}
	variants := map[string]any{"on": true}
	snapshot := testSnapshot()
	snapshot.Flags = make(map[string]Flag, width)
	for index := 0; index < width; index++ {
		key := fmt.Sprintf("flag-%d", index)
		snapshot.Flags[key] = Flag{
			Key: key, Type: TypeBoolean, Enabled: true, OffVariant: "on",
			Variants: variants, Rules: rules,
		}
	}

	done := make(chan error, 1)
	go func() { done <- snapshot.Validate() }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Validate() accepted shared protocol structures beyond the graph work budget")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("snapshot protocol-structure validation exceeded its work budget")
	}
}

func TestSnapshotGraphRejectsInterfacePointerCycles(t *testing.T) {
	var cycle any
	cycle = &cycle
	snapshot := testSnapshot()
	flag := snapshot.Flags["checkout.v2"]
	flag.Metadata = map[string]any{"cycle": cycle}
	snapshot.Flags[flag.Key] = flag

	done := make(chan error, 1)
	go func() { done <- snapshot.Validate() }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Validate() accepted an interface-pointer cycle")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("snapshot validation did not terminate for an interface-pointer cycle")
	}
}
