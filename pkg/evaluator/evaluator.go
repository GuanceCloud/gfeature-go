package evaluator

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/GuanceCloud/gfeature-go/internal/strictjson"
)

// Evaluate applies the versioned GFeature semantics using the current time.
func (s Snapshot) Evaluate(flagKey string, defaultValue any, context map[string]any) Resolution {
	return s.EvaluateAt(flagKey, defaultValue, context, time.Now().UTC())
}

// EvaluateAt is deterministic and exists for time-window testing and replay.
func (s Snapshot) EvaluateAt(flagKey string, defaultValue any, context map[string]any, now time.Time) Resolution {
	return s.evaluateFlag(flagKey, defaultValue, context, now.UTC(), make(map[string]bool), make(map[string]Resolution), make(map[string]bool), false)
}

// AnnotateFallback attaches attribution from the snapshot used by the calling SDK.
func (s Snapshot) AnnotateFallback(flagKey string, result *Resolution) {
	flag, ok := s.Flags[flagKey]
	if !ok || result.ErrorCode == "" {
		return
	}
	if result.Metadata == nil {
		result.Metadata = map[string]any{}
	}
	if version, ok := flag.Metadata["gfeature.flag_version"].(string); ok {
		result.Metadata["gfeature.flag_version"] = version
	}
	match := ""
	for key, value := range flag.Variants {
		if valuesEqual(value, result.Value) {
			if match != "" {
				return
			}
			match = key
		}
	}
	if match != "" {
		result.Metadata["gfeature.fallback_variant"] = match
	}
}

// EvaluateMany evaluates several flags with one prerequisite memo. It is useful
// for OFREP bulk responses and keeps shared prerequisite DAGs linear.
func (s Snapshot) EvaluateMany(defaultValues map[string]any, context map[string]any) map[string]Resolution {
	return s.EvaluateManyAt(defaultValues, context, time.Now().UTC())
}

// EvaluateManyAt evaluates all requested flags at the supplied time.
func (s Snapshot) EvaluateManyAt(defaultValues map[string]any, context map[string]any, now time.Time) map[string]Resolution {
	results := make(map[string]Resolution, len(defaultValues))
	memo := make(map[string]Resolution)
	segmentMemo := make(map[string]bool)
	for flagKey, defaultValue := range defaultValues {
		results[flagKey] = s.evaluateFlag(flagKey, defaultValue, context, now.UTC(), make(map[string]bool), memo, segmentMemo, false)
	}
	return results
}

func (s Snapshot) evaluateFlag(flagKey string, defaultValue any, context map[string]any, now time.Time, visiting map[string]bool, memo map[string]Resolution, segmentMemo map[string]bool, cacheResult bool) (resolution Resolution) {
	if cacheResult {
		if cached, ok := memo[flagKey]; ok {
			return cached
		}
	}
	flag, ok := s.Flags[flagKey]
	if !ok {
		return NewErrorResolution(defaultValue, ErrorFlagNotFound, fmt.Sprintf("flag %q was not found", flagKey))
	}
	if !matchesRuntimeType(defaultValue, flag.Type) {
		return NewErrorResolution(defaultValue, ErrorTypeMismatch, fmt.Sprintf("default value for %q does not match %s", flagKey, flag.Type))
	}
	if visiting[flagKey] {
		return NewErrorResolution(defaultValue, ErrorParse, fmt.Sprintf("flag prerequisite cycle reached %q", flagKey))
	}
	if len(visiting) >= maxPrerequisiteDepth {
		return NewErrorResolution(defaultValue, ErrorParse, fmt.Sprintf("flag prerequisite chain exceeds depth %d", maxPrerequisiteDepth))
	}
	if cacheResult {
		defer func() { memo[flagKey] = resolution }()
	}
	if !flag.Enabled {
		return s.variantResolution(flag, flag.OffVariant, ReasonDisabled, "")
	}

	if flag.ForcedVariantKey != "" {
		resolution := s.variantResolution(flag, flag.ForcedVariantKey, ReasonStatic, "")
		if resolution.ErrorCode == "" {
			resolution.Metadata["gfeature.override"] = true
		}
		return resolution
	}

	visiting[flagKey] = true
	defer delete(visiting, flagKey)
	for _, prerequisite := range flag.Prerequisites {
		dependency, ok := s.Flags[prerequisite.FlagKey]
		if !ok {
			return NewErrorResolution(defaultValue, ErrorParse, fmt.Sprintf("prerequisite flag %q is missing", prerequisite.FlagKey))
		}
		dependencyDefault := dependency.Variants[dependency.OffVariant]
		result := s.evaluateFlag(prerequisite.FlagKey, dependencyDefault, context, now, visiting, memo, segmentMemo, true)
		if result.ErrorCode != "" || result.Variant != prerequisite.Variant {
			resolution := s.variantResolution(flag, flag.OffVariant, ReasonPrerequisiteFailed, "")
			resolution.Metadata["gfeature.prerequisite_flag"] = prerequisite.FlagKey
			resolution.Metadata["gfeature.prerequisite_variant"] = prerequisite.Variant
			return resolution
		}
	}

	targetingKey, _ := contextString(context, "targetingKey")
	for _, rule := range flag.Rules {
		if !timeWindowActive(rule.TimeWindow, now) {
			continue
		}
		if rule.Segment != "" && !s.segmentMatches(rule.Segment, context, segmentMemo) {
			continue
		}
		if !ruleMatches(rule, context) || !inRollout(flagKey, targetingKey, rule.MatchTrafficBps) {
			continue
		}
		if rule.Serve != nil {
			return s.variantResolution(flag, rule.Serve.Variant, ReasonTargetingMatch, rule.ID)
		}
		if len(rule.Percentage) > 0 {
			if targetingKey == "" {
				continue
			}
			variant := splitVariant(flagKey, targetingKey, rule.Percentage)
			return s.variantResolution(flag, variant, ReasonSplit, rule.ID)
		}
	}
	return s.variantResolution(flag, flag.OffVariant, ReasonDefault, "")
}

func ruleMatches(rule Rule, context map[string]any) bool {
	if len(rule.ConditionGroups) == 0 {
		return conditionsMatch(rule.Conditions, context)
	}
	for _, group := range rule.ConditionGroups {
		if conditionsMatch(group, context) {
			return true
		}
	}
	return false
}

func inRollout(flagKey, targetingKey string, exposure *int) bool {
	if exposure == nil || *exposure == 10000 {
		return true
	}
	return *exposure > 0 && targetingKey != "" &&
		bucketFor(flagKey+":exposure:"+targetingKey) < uint64(*exposure)
}

func (s Snapshot) segmentMatches(key string, context map[string]any, memo map[string]bool) bool {
	if matched, ok := memo[key]; ok {
		return matched
	}
	segment, ok := s.Segments[key]
	matched := ok && segmentMatches(segment, context)
	memo[key] = matched
	return matched
}

func (s Snapshot) variantResolution(flag Flag, variant, reason, ruleID string) Resolution {
	value, ok := flag.Variants[variant]
	if !ok {
		return NewErrorResolution(nil, ErrorParse, fmt.Sprintf("variant %q is missing from flag %q", variant, flag.Key))
	}
	metadata := make(map[string]any, len(flag.Metadata)+3)
	for key, value := range flag.Metadata {
		metadata[key] = value
	}
	metadata["gfeature.snapshot_revision"] = s.Revision
	metadata["gfeature.source"] = "snapshot"
	if ruleID != "" {
		metadata["gfeature.rule_id"] = ruleID
	}
	return Resolution{Value: cloneJSONValue(value), Variant: variant, Reason: reason, Metadata: metadata}
}

// NewErrorResolution pairs the caller's default with a failed evaluation.
func NewErrorResolution(defaultValue any, code, message string) Resolution {
	return Resolution{Value: defaultValue, Reason: ReasonError, ErrorCode: code, ErrorMessage: message}
}

func segmentMatches(segment Segment, context map[string]any) bool {
	targetingKey, _ := contextString(context, "targetingKey")
	for _, key := range segment.Excluded {
		if targetingKey != "" && targetingKey == key {
			return false
		}
	}
	for _, key := range segment.Included {
		if targetingKey != "" && targetingKey == key {
			return true
		}
	}
	if len(segment.Conditions) > 0 {
		return conditionsMatch(segment.Conditions, context)
	}
	return len(segment.Included) == 0
}

func timeWindowActive(window *TimeWindow, now time.Time) bool {
	if window == nil {
		return true
	}
	if window.Start != "" {
		start, err := parseRFC3339(window.Start, "time window start")
		if err != nil || now.Before(start) {
			return false
		}
	}
	if window.End != "" {
		end, err := parseRFC3339(window.End, "time window end")
		if err != nil || !now.Before(end) {
			return false
		}
	}
	return true
}

func conditionsMatch(conditions []Condition, context map[string]any) bool {
	for _, condition := range conditions {
		if !conditionMatch(condition, context) {
			return false
		}
	}
	return true
}

func conditionMatch(condition Condition, context map[string]any) bool {
	value, exists := context[condition.Attribute]
	if condition.Operator == "exists" {
		return exists && value != nil
	}
	if !exists || value == nil {
		return false
	}
	switch condition.Operator {
	case "equals":
		return valuesEqual(value, condition.Value)
	case "not_equals":
		return !valuesEqual(value, condition.Value)
	case "in":
		for _, candidate := range condition.Values {
			if valuesEqual(value, candidate) {
				return true
			}
		}
		return false
	case "not_in":
		for _, candidate := range condition.Values {
			if valuesEqual(value, candidate) {
				return false
			}
		}
		return true
	case "starts_with":
		left, leftOK := value.(string)
		right, rightOK := condition.Value.(string)
		return leftOK && rightOK && strings.HasPrefix(left, right)
	case "ends_with":
		left, leftOK := value.(string)
		right, rightOK := condition.Value.(string)
		return leftOK && rightOK && strings.HasSuffix(left, right)
	case "greater_than":
		return compareNumbers(value, condition.Value, func(left, right float64) bool { return left > right })
	case "greater_or_equal":
		return compareNumbers(value, condition.Value, func(left, right float64) bool { return left >= right })
	case "less_than":
		return compareNumbers(value, condition.Value, func(left, right float64) bool { return left < right })
	case "less_or_equal":
		return compareNumbers(value, condition.Value, func(left, right float64) bool { return left <= right })
	case "semver_equals", "semver_not_equals", "semver_less_than", "semver_less_or_equal", "semver_greater_than", "semver_greater_or_equal":
		return matchesVersion(condition.Operator, value, condition.Value)
	default:
		return false
	}
}

func valuesEqual(left, right any) bool {
	return equalAtDepth(left, right, 0)
}

func equalAtDepth(left, right any, depth int) bool {
	if depth > maxJSONValueDepth {
		return false
	}
	if strictjson.IsNumber(left) && strictjson.IsNumber(right) {
		return strictjson.Float64(left) == strictjson.Float64(right)
	}
	l, r := reflect.ValueOf(left), reflect.ValueOf(right)
	switch l.Kind() {
	case reflect.Map:
		if r.Kind() != reflect.Map || l.Type().Key().Kind() != reflect.String || r.Type().Key().Kind() != reflect.String ||
			l.IsNil() != r.IsNil() || l.Len() != r.Len() {
			return false
		}
		iter := l.MapRange()
		for iter.Next() {
			value := r.MapIndex(iter.Key().Convert(r.Type().Key()))
			if !value.IsValid() || !equalAtDepth(iter.Value().Interface(), value.Interface(), depth+1) {
				return false
			}
		}
		return true
	case reflect.Array, reflect.Slice:
		if (r.Kind() != reflect.Array && r.Kind() != reflect.Slice) || l.Len() != r.Len() {
			return false
		}
		if l.Len() == 0 {
			return (l.Kind() == reflect.Slice && l.IsNil()) == (r.Kind() == reflect.Slice && r.IsNil())
		}
		for index := 0; index < l.Len(); index++ {
			if !equalAtDepth(l.Index(index).Interface(), r.Index(index).Interface(), depth+1) {
				return false
			}
		}
		return true
	default:
		return reflect.DeepEqual(left, right)
	}
}

func compareNumbers(left, right any, compare func(float64, float64) bool) bool {
	if !strictjson.IsNumber(left) || !strictjson.IsNumber(right) {
		return false
	}
	return compare(strictjson.Float64(left), strictjson.Float64(right))
}

func contextString(context map[string]any, key string) (string, bool) {
	value, ok := context[key]
	if !ok {
		return "", false
	}
	result, ok := value.(string)
	return result, ok
}

func bucketFor(input string) uint64 {
	digest := sha256.Sum256([]byte(input))
	return binary.BigEndian.Uint64(digest[:8]) % 10000
}

func splitVariant(flagKey, targetingKey string, allocations []Allocation) string {
	bucket := bucketFor(flagKey + ":" + targetingKey)
	var total uint64
	for _, allocation := range allocations {
		total += uint64(allocation.Weight)
		if bucket < total {
			return allocation.Variant
		}
	}
	return allocations[len(allocations)-1].Variant
}
