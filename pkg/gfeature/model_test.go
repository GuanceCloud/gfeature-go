package gfeature

import (
	"fmt"
	"math"
	"testing"
	"time"
)

const (
	maxSafeInteger       int64 = 1<<53 - 1
	maxPrerequisiteDepth       = 64
)

func testSnapshot() Snapshot {
	return Snapshot{
		SchemaVersion:    1,
		EvaluatorVersion: 1,
		Project:          "checkout",
		Environment:      "test",
		Revision:         7,
		ETag:             "snapshot-7",
		Flags: map[string]Flag{
			"checkout.v2": {
				Key:        "checkout.v2",
				Type:       TypeBoolean,
				Enabled:    true,
				OffVariant: "off",
				Variants:   map[string]any{"on": true, "off": false},
				Rules: []Rule{
					{
						ID: "premium",
						Conditions: []Condition{{
							Attribute: "plan",
							Operator:  "in",
							Values:    []any{"pro", "enterprise"},
						}},
						Serve: &Serve{Variant: "on"},
					},
					{
						ID: "rollout",
						Percentage: []Allocation{
							{Variant: "on", Weight: 2500},
							{Variant: "off", Weight: 7500},
						},
					},
				},
			},
			"disabled": {
				Key:        "disabled",
				Type:       TypeString,
				Enabled:    false,
				OffVariant: "off",
				Variants:   map[string]any{"on": "on", "off": "off"},
			},
		},
	}
}

func TestSnapshotValidate(t *testing.T) {
	if err := testSnapshot().Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
	invalid := testSnapshot()
	invalid.Flags["checkout.v2"].Rules[1].Percentage[0].Weight = 1
	if err := invalid.Validate(); err == nil {
		t.Fatal("Validate() accepted an invalid percentage total")
	}
	invalid = testSnapshot()
	invalid.Flags["checkout.v2"].Rules[1].Percentage = []Allocation{
		{Variant: "on", Weight: math.MaxInt},
		{Variant: "off", Weight: math.MaxInt},
		{Variant: "off", Weight: 10002},
	}
	if err := invalid.Validate(); err == nil {
		t.Fatal("Validate() accepted overflowing percentage weights")
	}
	invalid = testSnapshot()
	invalid.Revision = maxSafeInteger + 1
	if err := invalid.Validate(); err == nil {
		t.Fatal("Validate() accepted a non-interoperable revision")
	}
	invalid = testSnapshot()
	invalid.Flags["number"] = Flag{
		Key: "number", Type: TypeNumber, Enabled: true, OffVariant: "value",
		Variants: map[string]any{"value": float64(maxSafeInteger + 1)},
	}
	if err := invalid.Validate(); err == nil {
		t.Fatal("Validate() accepted a non-interoperable integer value")
	}
	invalid = testSnapshot()
	flag := invalid.Flags["checkout.v2"]
	flag.Rules[0].Conditions[0] = Condition{
		Attribute: "plan", Operator: "equals", Value: float64(maxSafeInteger + 1),
	}
	invalid.Flags[flag.Key] = flag
	if err := invalid.Validate(); err == nil {
		t.Fatal("Validate() accepted a non-interoperable condition value")
	}
	invalid = testSnapshot()
	invalid.Project = string([]byte{0xff})
	if err := invalid.Validate(); err == nil {
		t.Fatal("Validate() accepted an invalid UTF-8 string")
	}
	invalid = testSnapshot()
	flag = invalid.Flags["checkout.v2"]
	flag.Rules = append(flag.Rules, flag.Rules[0])
	invalid.Flags[flag.Key] = flag
	if err := invalid.Validate(); err == nil {
		t.Fatal("Validate() accepted duplicate rule IDs")
	}
	invalid = testSnapshot()
	flag = invalid.Flags["checkout.v2"]
	flag.Rules[0].Conditions[0] = Condition{Attribute: "plan", Operator: "greater_than", Value: "large"}
	invalid.Flags[flag.Key] = flag
	if err := invalid.Validate(); err == nil {
		t.Fatal("Validate() accepted a non-numeric comparison value")
	}
	invalid = testSnapshot()
	invalid.Flags = make(map[string]Flag, maxPrerequisiteDepth+1)
	for index := 0; index <= maxPrerequisiteDepth; index++ {
		key := fmt.Sprintf("flag-%d", index)
		flag := Flag{Key: key, Type: TypeBoolean, Enabled: true, OffVariant: "off", Variants: map[string]any{"on": true, "off": false}}
		if index < maxPrerequisiteDepth {
			flag.Prerequisites = []Prerequisite{{FlagKey: fmt.Sprintf("flag-%d", index+1), Variant: "on"}}
		}
		invalid.Flags[key] = flag
	}
	if err := invalid.Validate(); err == nil {
		t.Fatal("Validate() accepted an excessive prerequisite depth")
	}
	invalid = testSnapshot()
	invalid.GeneratedAt = "2026-02-30T00:00:00Z"
	if err := invalid.Validate(); err == nil {
		t.Fatal("Validate() accepted an invalid calendar date")
	}
	invalid = testSnapshot()
	invalid.GeneratedAt = time.Now().Add(10 * time.Minute).Format(time.RFC3339)
	if err := invalid.Validate(); err == nil {
		t.Fatal("Validate() accepted a generated time too far in the future")
	}
	invalid = testSnapshot()
	invalid.Integrity = &SnapshotIntegrity{Signature: "AA=="}
	if err := invalid.Validate(); err == nil || err.Error() != "signed snapshot requires generated at" {
		t.Fatalf("Validate() signed snapshot without generatedAt error = %v", err)
	}
	invalid = testSnapshot()
	invalid.Flags["object"] = Flag{
		Key: "object", Type: TypeObject, Enabled: true, OffVariant: "value",
		Variants: map[string]any{"value": map[string]any{"unsupported": make(chan int)}},
	}
	if err := invalid.Validate(); err == nil {
		t.Fatal("Validate() accepted a non-JSON object variant")
	}
	cyclic := map[string]any{}
	cyclic["self"] = cyclic
	invalid.Flags["object"] = Flag{
		Key: "object", Type: TypeObject, Enabled: true, OffVariant: "value",
		Variants: map[string]any{"value": cyclic},
	}
	if err := invalid.Validate(); err == nil {
		t.Fatal("Validate() accepted a cyclic object variant")
	}
	invalid = testSnapshot()
	invalid.Flags["object"] = Flag{
		Key: "object", Type: TypeObject, Enabled: true, OffVariant: "value",
		Variants: map[string]any{"value": map[string]any{string([]byte{0xff}): true}},
	}
	if err := invalid.Validate(); err == nil {
		t.Fatal("Validate() accepted an invalid UTF-8 object key")
	}
}

func TestEvaluateRulesAndDefaults(t *testing.T) {
	snapshot := testSnapshot()
	matched := snapshot.Evaluate("checkout.v2", false, map[string]any{"plan": "pro"})
	if matched.Value != true || matched.Variant != "on" || matched.Reason != ReasonTargetingMatch {
		t.Fatalf("premium result = %#v", matched)
	}

	disabled := snapshot.Evaluate("disabled", "fallback", nil)
	if disabled.Value != "off" || disabled.Reason != ReasonDisabled {
		t.Fatalf("disabled result = %#v", disabled)
	}

	missing := snapshot.Evaluate("missing", false, nil)
	if missing.Value != false || missing.ErrorCode != ErrorFlagNotFound {
		t.Fatalf("missing result = %#v", missing)
	}

	wrongType := snapshot.Evaluate("checkout.v2", "fallback", nil)
	if wrongType.Value != "fallback" || wrongType.ErrorCode != ErrorTypeMismatch {
		t.Fatalf("wrong type result = %#v", wrongType)
	}
}

func TestPercentageIsDeterministic(t *testing.T) {
	snapshot := testSnapshot()
	context := map[string]any{"targetingKey": "user-42"}
	first := snapshot.Evaluate("checkout.v2", false, context)
	second := snapshot.Evaluate("checkout.v2", false, context)
	if first.Variant != second.Variant || first.Value != second.Value || first.Reason != ReasonSplit {
		t.Fatalf("percentage results differ: %#v %#v", first, second)
	}
}

func TestEvaluateNestedNumericCondition(t *testing.T) {
	snapshot := testSnapshot()
	flag := snapshot.Flags["checkout.v2"]
	flag.Rules[0].Conditions = []Condition{{Attribute: "profile", Operator: "equals",
		Value: map[string]any{"tiers": []any{float64(1)}}}}
	for _, tc := range []struct {
		tiers any
		match bool
	}{
		{[]any{1}, true}, {[]int{1}, true}, {[]any{true}, false}, {[]int{2}, false},
	} {
		context := map[string]any{"profile": map[string]any{"tiers": tc.tiers}}
		got := snapshot.Evaluate("checkout.v2", false, context)
		if (got.Reason == ReasonTargetingMatch) != tc.match {
			t.Fatalf("tiers %#v: got %s", tc.tiers, got.Reason)
		}
	}
}
