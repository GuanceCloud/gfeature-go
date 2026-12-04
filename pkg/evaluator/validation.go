package evaluator

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/GuanceCloud/gfeature-go/internal/strictjson"
)

const maxPrerequisiteDepth = 64

// Validate checks the schema and evaluator versions, flag graph, rules and limits.
func (s Snapshot) Validate() error {
	if !validSnapshotGraph(s) {
		return fmt.Errorf("snapshot exceeds JSON graph work budget or contains a non-interoperable value")
	}
	jsonBudget := newJSONValueBudget()
	if !validStrings(s.Project, s.Environment, s.ETag, s.GeneratedAt) {
		return fmt.Errorf("snapshot contains an invalid UTF-8 string")
	}
	if s.Integrity != nil && !validStrings(
		s.Integrity.Algorithm, s.Integrity.Canonicalization, s.Integrity.Checksum,
		s.Integrity.KeyID, s.Integrity.SignatureAlgorithm, s.Integrity.Signature,
	) {
		return fmt.Errorf("snapshot integrity contains an invalid UTF-8 string")
	}
	if s.SchemaVersion != SnapshotSchemaVersion {
		return fmt.Errorf("unsupported snapshot schema version %d", s.SchemaVersion)
	}
	if s.EvaluatorVersion != EvaluatorVersion {
		return fmt.Errorf("unsupported evaluator version %d", s.EvaluatorVersion)
	}
	if s.Project == "" || s.Environment == "" {
		return fmt.Errorf("project and environment are required")
	}
	if s.Revision < 1 || s.Revision > strictjson.MaxSafeInteger {
		return fmt.Errorf("revision must be a positive interoperable integer")
	}
	if strings.ContainsAny(s.ETag, "\r\n") {
		return fmt.Errorf("etag contains a newline")
	}
	if s.GeneratedAt != "" {
		generatedAt, err := parseRFC3339(s.GeneratedAt, "generated at")
		if err != nil {
			return err
		}
		if generatedAt.After(time.Now().Add(5 * time.Minute)) {
			return fmt.Errorf("generated at is too far in the future")
		}
	}
	if s.Integrity != nil && s.Integrity.Signature != "" && s.GeneratedAt == "" {
		return fmt.Errorf("signed snapshot requires generated at")
	}
	if len(s.Flags) == 0 {
		return fmt.Errorf("snapshot must contain at least one flag")
	}
	for key, segment := range s.Segments {
		if err := validateSegment(key, segment, jsonBudget); err != nil {
			return err
		}
	}
	for key, flag := range s.Flags {
		if err := validateFlag(key, flag, s, jsonBudget); err != nil {
			return err
		}
	}
	if err := validatePrerequisiteGraph(s.Flags); err != nil {
		return err
	}
	return validateIntegrityShape(s.Integrity)
}

func validateSegment(mapKey string, segment Segment, jsonBudget *jsonValueBudget) error {
	if !validStrings(mapKey, segment.Key) {
		return fmt.Errorf("segment contains an invalid UTF-8 string")
	}
	if segment.Key == "" || segment.Key != mapKey {
		return fmt.Errorf("segment key mismatch for %q", mapKey)
	}
	if len(segment.Included) == 0 && len(segment.Excluded) == 0 && len(segment.Conditions) == 0 {
		return fmt.Errorf("segment %q has no matching criteria", segment.Key)
	}
	excluded := make(map[string]struct{}, len(segment.Excluded))
	for _, key := range segment.Excluded {
		if key == "" || !validString(key) {
			return fmt.Errorf("segment %q contains an empty excluded key", segment.Key)
		}
		excluded[key] = struct{}{}
	}
	for _, key := range segment.Included {
		if key == "" || !validString(key) {
			return fmt.Errorf("segment %q contains an empty included key", segment.Key)
		}
		if _, exists := excluded[key]; exists {
			return fmt.Errorf("segment %q both includes and excludes %q", segment.Key, key)
		}
	}
	for _, condition := range segment.Conditions {
		if err := validateCondition(condition, jsonBudget); err != nil {
			return fmt.Errorf("segment %q: %w", segment.Key, err)
		}
	}
	return nil
}

func validateFlag(mapKey string, flag Flag, snapshot Snapshot, jsonBudget *jsonValueBudget) error {
	if !validStrings(mapKey, flag.Key, string(flag.Type), flag.OffVariant) {
		return fmt.Errorf("flag contains an invalid UTF-8 string")
	}
	if flag.Key == "" || flag.Key != mapKey {
		return fmt.Errorf("flag key mismatch for %q", mapKey)
	}
	switch flag.Type {
	case TypeBoolean, TypeString, TypeNumber, TypeObject:
	default:
		return fmt.Errorf("flag %q has unsupported type %q", flag.Key, flag.Type)
	}
	if len(flag.Variants) == 0 {
		return fmt.Errorf("flag %q has no variants", flag.Key)
	}
	if _, ok := flag.Variants[flag.OffVariant]; !ok {
		return fmt.Errorf("flag %q references missing off variant %q", flag.Key, flag.OffVariant)
	}
	if flag.ForcedVariantKey != "" {
		if _, ok := flag.Variants[flag.ForcedVariantKey]; !ok {
			return fmt.Errorf("flag %q references missing forced variant %q", flag.Key, flag.ForcedVariantKey)
		}
	}
	for variant, value := range flag.Variants {
		if !validString(variant) {
			return fmt.Errorf("flag %q contains an invalid UTF-8 variant", flag.Key)
		}
		if !matchesTypeWithBudget(value, flag.Type, jsonBudget) {
			return fmt.Errorf("flag %q variant %q does not match type %q", flag.Key, variant, flag.Type)
		}
	}
	for _, prerequisite := range flag.Prerequisites {
		if !validStrings(prerequisite.FlagKey, prerequisite.Variant) {
			return fmt.Errorf("flag %q contains an invalid UTF-8 prerequisite", flag.Key)
		}
		dependency, ok := snapshot.Flags[prerequisite.FlagKey]
		if !ok {
			return fmt.Errorf("flag %q prerequisite references missing flag %q", flag.Key, prerequisite.FlagKey)
		}
		if _, ok := dependency.Variants[prerequisite.Variant]; !ok {
			return fmt.Errorf("flag %q prerequisite references missing variant %q on %q", flag.Key, prerequisite.Variant, prerequisite.FlagKey)
		}
	}
	ruleIDs := make(map[string]struct{}, len(flag.Rules))
	for i, rule := range flag.Rules {
		if !validStrings(rule.ID, rule.Segment) {
			return fmt.Errorf("flag %q rule %d contains an invalid UTF-8 string", flag.Key, i)
		}
		if rule.ID == "" {
			return fmt.Errorf("flag %q rule %d has no id", flag.Key, i)
		}
		if _, exists := ruleIDs[rule.ID]; exists {
			return fmt.Errorf("flag %q has duplicate rule id %q", flag.Key, rule.ID)
		}
		ruleIDs[rule.ID] = struct{}{}
		if rule.Segment != "" {
			if _, ok := snapshot.Segments[rule.Segment]; !ok {
				return fmt.Errorf("flag %q rule %q references missing segment %q", flag.Key, rule.ID, rule.Segment)
			}
		}
		if err := validateTimeWindow(rule.TimeWindow); err != nil {
			return fmt.Errorf("flag %q rule %q: %w", flag.Key, rule.ID, err)
		}
		if rule.Serve != nil && len(rule.Percentage) > 0 {
			return fmt.Errorf("flag %q rule %q has both serve and percentage", flag.Key, rule.ID)
		}
		if rule.Serve == nil && len(rule.Percentage) == 0 {
			return fmt.Errorf("flag %q rule %q has no action", flag.Key, rule.ID)
		}
		if rule.Serve != nil {
			if !validString(rule.Serve.Variant) {
				return fmt.Errorf("flag %q rule %q contains an invalid UTF-8 variant", flag.Key, rule.ID)
			}
			if _, ok := flag.Variants[rule.Serve.Variant]; !ok {
				return fmt.Errorf("flag %q rule %q references missing variant %q", flag.Key, rule.ID, rule.Serve.Variant)
			}
		}
		if err := validatePercentage(flag, rule); err != nil {
			return err
		}
		if err := validateRuleTargeting(rule, jsonBudget); err != nil {
			return fmt.Errorf("flag %q rule %q: %w", flag.Key, rule.ID, err)
		}
	}
	for key, value := range flag.Metadata {
		if !validString(key) || !metadataValue(value) {
			return fmt.Errorf("flag %q metadata %q has unsupported value type", flag.Key, key)
		}
	}
	return nil
}

func validateRuleTargeting(rule Rule, budget *jsonValueBudget) error {
	if rule.MatchTrafficBps != nil && (*rule.MatchTrafficBps < 0 || *rule.MatchTrafficBps > 10000) {
		return fmt.Errorf("matchTrafficBps must be an integer between 0 and 10000")
	}
	if rule.ConditionGroups != nil && rule.Conditions != nil {
		return fmt.Errorf("conditions and conditionGroups cannot be combined")
	}
	for _, condition := range rule.Conditions {
		if err := validateCondition(condition, budget); err != nil {
			return err
		}
	}
	for _, group := range rule.ConditionGroups {
		if len(group) == 0 {
			return fmt.Errorf("condition group must contain at least one condition")
		}
		for _, condition := range group {
			if condition.Values != nil && len(condition.Values) == 0 {
				return fmt.Errorf("group condition values must be a non-empty array")
			}
			if err := validateCondition(condition, budget); err != nil {
				return err
			}
		}
	}
	return nil
}

func validatePercentage(flag Flag, rule Rule) error {
	if len(rule.Percentage) == 0 {
		return nil
	}
	weight := int64(0)
	for _, allocation := range rule.Percentage {
		if !validString(allocation.Variant) {
			return fmt.Errorf("flag %q rule %q contains an invalid UTF-8 variant", flag.Key, rule.ID)
		}
		if allocation.Weight < 0 || allocation.Weight > 10000 {
			return fmt.Errorf("flag %q rule %q weight %d is outside 0..10000", flag.Key, rule.ID, allocation.Weight)
		}
		if _, ok := flag.Variants[allocation.Variant]; !ok {
			return fmt.Errorf("flag %q rule %q references missing variant %q", flag.Key, rule.ID, allocation.Variant)
		}
		weight += int64(allocation.Weight)
	}
	if weight != 10000 {
		return fmt.Errorf("flag %q rule %q percentage total is %d, want 10000", flag.Key, rule.ID, weight)
	}
	return nil
}

func validateCondition(condition Condition, jsonBudget *jsonValueBudget) error {
	if !validStrings(condition.Attribute, condition.Operator) {
		return fmt.Errorf("condition contains an invalid UTF-8 string")
	}
	if condition.Value != nil && !validJSONValueWithBudget(condition.Value, 0, jsonBudget) {
		return fmt.Errorf("condition value is not interoperable JSON")
	}
	if condition.Values != nil && !validJSONValueWithBudget(condition.Values, 0, jsonBudget) {
		return fmt.Errorf("condition values are not interoperable JSON")
	}
	if condition.Attribute == "" {
		return fmt.Errorf("condition attribute is required")
	}
	switch condition.Operator {
	case "equals", "not_equals":
		if condition.Value == nil {
			return fmt.Errorf("operator %q requires value", condition.Operator)
		}
	case "semver_equals", "semver_not_equals", "semver_less_than", "semver_less_or_equal", "semver_greater_than", "semver_greater_or_equal":
		if _, ok := parseVersion(condition.Value); !ok {
			return fmt.Errorf("operator %q requires a valid version string", condition.Operator)
		}
	case "starts_with", "ends_with":
		if _, ok := condition.Value.(string); !ok {
			return fmt.Errorf("operator %q requires a string value", condition.Operator)
		}
	case "greater_than", "greater_or_equal", "less_than", "less_or_equal":
		if !strictjson.IsNumber(condition.Value) {
			return fmt.Errorf("operator %q requires a numeric value", condition.Operator)
		}
	case "in", "not_in":
		if len(condition.Values) == 0 {
			return fmt.Errorf("operator %q requires values", condition.Operator)
		}
	case "exists":
	default:
		return fmt.Errorf("unsupported operator %q", condition.Operator)
	}
	return nil
}

func validateTimeWindow(window *TimeWindow) error {
	if window == nil {
		return nil
	}
	if !validStrings(window.Start, window.End) {
		return fmt.Errorf("time window contains an invalid UTF-8 string")
	}
	if window.Start == "" && window.End == "" {
		return fmt.Errorf("time window requires start or end")
	}
	var start, end time.Time
	var err error
	if window.Start != "" {
		start, err = parseRFC3339(window.Start, "time window start")
		if err != nil {
			return err
		}
	}
	if window.End != "" {
		end, err = parseRFC3339(window.End, "time window end")
		if err != nil {
			return err
		}
	}
	if !start.IsZero() && !end.IsZero() && !start.Before(end) {
		return fmt.Errorf("time window start must be before end")
	}
	return nil
}

func validatePrerequisiteGraph(flags map[string]Flag) error {
	states := make(map[string]uint8, len(flags))
	depths := make(map[string]int, len(flags))
	var visit func(string, int) (int, error)
	visit = func(key string, pathDepth int) (int, error) {
		if pathDepth > maxPrerequisiteDepth {
			return 0, fmt.Errorf("flag prerequisite chain at %q exceeds depth %d", key, maxPrerequisiteDepth)
		}
		switch states[key] {
		case 1:
			return 0, fmt.Errorf("flag prerequisite cycle includes %q", key)
		case 2:
			return depths[key], nil
		}
		states[key] = 1
		depth := 1
		for _, prerequisite := range flags[key].Prerequisites {
			childDepth, err := visit(prerequisite.FlagKey, pathDepth+1)
			if err != nil {
				return 0, err
			}
			if childDepth+1 > depth {
				depth = childDepth + 1
			}
		}
		if depth > maxPrerequisiteDepth {
			return 0, fmt.Errorf("flag prerequisite chain at %q exceeds depth %d", key, maxPrerequisiteDepth)
		}
		states[key] = 2
		depths[key] = depth
		return depth, nil
	}
	for key := range flags {
		if _, err := visit(key, 1); err != nil {
			return err
		}
	}
	return nil
}

func validateIntegrityShape(integrity *SnapshotIntegrity) error {
	if integrity == nil {
		return nil
	}
	if integrity.Algorithm != "sha256" {
		return fmt.Errorf("unsupported snapshot integrity algorithm %q", integrity.Algorithm)
	}
	if integrity.Canonicalization != "JCS" {
		return fmt.Errorf("unsupported snapshot canonicalization %q", integrity.Canonicalization)
	}
	digest, err := hex.DecodeString(integrity.Checksum)
	if err != nil || len(digest) != 32 || len(integrity.Checksum) != 64 || integrity.Checksum != strings.ToLower(integrity.Checksum) {
		return fmt.Errorf("snapshot checksum must be a SHA-256 hex digest")
	}
	if integrity.Signature == "" {
		if integrity.KeyID != "" || integrity.SignatureAlgorithm != "" {
			return fmt.Errorf("snapshot signature metadata requires a signature")
		}
		return nil
	}
	if integrity.KeyID == "" {
		return fmt.Errorf("signed snapshot requires key id")
	}
	if integrity.SignatureAlgorithm != "ed25519" {
		return fmt.Errorf("unsupported snapshot signature algorithm %q", integrity.SignatureAlgorithm)
	}
	signature, err := base64.StdEncoding.DecodeString(integrity.Signature)
	if err != nil || len(signature) != ed25519.SignatureSize {
		return fmt.Errorf("snapshot signature is not valid Ed25519 base64")
	}
	return nil
}
