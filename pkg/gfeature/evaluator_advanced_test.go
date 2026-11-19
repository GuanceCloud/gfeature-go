package gfeature

import (
	"fmt"
	"testing"
	"time"
)

func TestSharedPrerequisiteDAGIsEvaluatedInLinearTime(t *testing.T) {
	snapshot := testSnapshot()
	snapshot.Flags = make(map[string]Flag)
	newFlag := func(key string, prerequisites []Prerequisite) Flag {
		return Flag{
			Key: key, Type: TypeBoolean, Enabled: true, OffVariant: "on",
			Variants:      map[string]any{"on": true, "off": false},
			Prerequisites: prerequisites,
		}
	}
	left, right := "left-0", "right-0"
	snapshot.Flags[left] = newFlag(left, nil)
	snapshot.Flags[right] = newFlag(right, nil)
	for depth := 1; depth <= 30; depth++ {
		nextLeft := fmt.Sprintf("left-%d", depth)
		nextRight := fmt.Sprintf("right-%d", depth)
		prerequisites := []Prerequisite{{FlagKey: left, Variant: "on"}, {FlagKey: right, Variant: "on"}}
		snapshot.Flags[nextLeft] = newFlag(nextLeft, prerequisites)
		snapshot.Flags[nextRight] = newFlag(nextRight, prerequisites)
		left, right = nextLeft, nextRight
	}
	if err := snapshot.Validate(); err != nil {
		t.Fatal(err)
	}

	done := make(chan Resolution, 1)
	go func() { done <- snapshot.Evaluate(left, false, nil) }()
	select {
	case resolution := <-done:
		if resolution.Value != true || resolution.Variant != "on" {
			t.Fatalf("resolution = %#v", resolution)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("shared prerequisite DAG evaluation did not complete in linear time")
	}

	defaults := make(map[string]any, len(snapshot.Flags))
	for key := range snapshot.Flags {
		defaults[key] = false
	}
	bulkDone := make(chan map[string]Resolution, 1)
	go func() { bulkDone <- snapshot.EvaluateMany(defaults, nil) }()
	select {
	case resolutions := <-bulkDone:
		if len(resolutions) != len(snapshot.Flags) || resolutions[right].Value != true {
			t.Fatalf("bulk resolutions are incomplete: %d", len(resolutions))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("bulk shared prerequisite DAG evaluation did not complete in linear time")
	}
}

func TestRepeatedSegmentRulesAreMemoizedPerEvaluation(t *testing.T) {
	const (
		ruleCount      = 5_800
		conditionCount = 9_500
	)
	snapshot := testSnapshot()
	conditions := make([]Condition, conditionCount)
	for index := 0; index < conditionCount-1; index++ {
		conditions[index] = Condition{Attribute: "present", Operator: "exists"}
	}
	conditions[conditionCount-1] = Condition{Attribute: "present", Operator: "equals", Value: "never"}
	snapshot.Segments = map[string]Segment{
		"expensive": {Key: "expensive", Conditions: conditions},
	}
	flag := snapshot.Flags["checkout.v2"]
	flag.Rules = make([]Rule, ruleCount)
	for index := range flag.Rules {
		flag.Rules[index] = Rule{ID: fmt.Sprintf("rule-%d", index), Segment: "expensive", Serve: &Serve{Variant: "on"}}
	}
	snapshot.Flags[flag.Key] = flag
	if err := snapshot.Validate(); err != nil {
		t.Fatal(err)
	}

	done := make(chan Resolution, 1)
	go func() { done <- snapshot.Evaluate(flag.Key, false, map[string]any{"present": "value"}) }()
	select {
	case resolution := <-done:
		if resolution.Value != false || resolution.Reason != ReasonDefault {
			t.Fatalf("resolution = %#v", resolution)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("repeated segment rules caused quadratic evaluation work")
	}
}

func TestSegmentMatching(t *testing.T) {
	snapshot := testSnapshot()
	snapshot.Segments = map[string]Segment{
		"beta": {
			Key:      "beta",
			Included: []string{"included-user"},
			Excluded: []string{"blocked-user"},
			Conditions: []Condition{{
				Attribute: "country",
				Operator:  "equals",
				Value:     "SG",
			}},
		},
	}
	flag := snapshot.Flags["checkout.v2"]
	flag.Rules = []Rule{{ID: "beta", Segment: "beta", Serve: &Serve{Variant: "on"}}}
	snapshot.Flags[flag.Key] = flag
	if err := snapshot.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}

	tests := []struct {
		name    string
		context map[string]any
		want    bool
	}{
		{name: "explicit inclusion", context: map[string]any{"targetingKey": "included-user"}, want: true},
		{name: "condition", context: map[string]any{"targetingKey": "other", "country": "SG"}, want: true},
		{name: "exclusion wins", context: map[string]any{"targetingKey": "blocked-user", "country": "SG"}, want: false},
		{name: "no match", context: map[string]any{"targetingKey": "other", "country": "US"}, want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			resolution := snapshot.Evaluate("checkout.v2", false, test.context)
			if resolution.Value != test.want {
				t.Fatalf("resolution = %#v", resolution)
			}
		})
	}
}

func TestFlagPrerequisites(t *testing.T) {
	snapshot := testSnapshot()
	snapshot.Flags["shipping.experiment"] = Flag{
		Key:        "shipping.experiment",
		Type:       TypeBoolean,
		Enabled:    true,
		OffVariant: "off",
		Variants:   map[string]any{"on": true, "off": false},
		Prerequisites: []Prerequisite{{
			FlagKey: "checkout.v2",
			Variant: "on",
		}},
		Rules: []Rule{{ID: "enabled", Serve: &Serve{Variant: "on"}}},
	}
	if err := snapshot.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}

	matched := snapshot.Evaluate("shipping.experiment", false, map[string]any{"plan": "pro"})
	if matched.Value != true || matched.Variant != "on" {
		t.Fatalf("matched prerequisite = %#v", matched)
	}
	failed := snapshot.Evaluate("shipping.experiment", false, map[string]any{"plan": "free"})
	if failed.Value != false || failed.Reason != ReasonPrerequisiteFailed {
		t.Fatalf("failed prerequisite = %#v", failed)
	}

	checkout := snapshot.Flags["checkout.v2"]
	checkout.Prerequisites = []Prerequisite{{FlagKey: "disabled", Variant: "on"}}
	snapshot.Flags[checkout.Key] = checkout
	disabled := snapshot.Flags["disabled"]
	disabled.Prerequisites = []Prerequisite{{FlagKey: "checkout.v2", Variant: "on"}}
	snapshot.Flags[disabled.Key] = disabled
	if err := snapshot.Validate(); err == nil {
		t.Fatal("Validate() accepted a prerequisite cycle")
	}
}

func TestTimeWindowRules(t *testing.T) {
	snapshot := testSnapshot()
	flag := snapshot.Flags["checkout.v2"]
	flag.Rules = []Rule{{
		ID: "launch-window",
		TimeWindow: &TimeWindow{
			Start: "2026-07-20T10:00:00Z",
			End:   "2026-07-20T11:00:00Z",
		},
		Serve: &Serve{Variant: "on"},
	}}
	snapshot.Flags[flag.Key] = flag
	if err := snapshot.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}

	tests := []struct {
		name string
		now  time.Time
		want bool
	}{
		{name: "before", now: time.Date(2026, 7, 20, 9, 59, 59, 0, time.UTC), want: false},
		{name: "start inclusive", now: time.Date(2026, 7, 20, 10, 0, 0, 0, time.UTC), want: true},
		{name: "end exclusive", now: time.Date(2026, 7, 20, 11, 0, 0, 0, time.UTC), want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			resolution := snapshot.EvaluateAt("checkout.v2", false, nil, test.now)
			if resolution.Value != test.want {
				t.Fatalf("resolution = %#v", resolution)
			}
		})
	}
}
