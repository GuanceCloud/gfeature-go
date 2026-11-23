package evaluator

import (
	"math"
	"reflect"
	"unicode/utf8"

	"github.com/GuanceCloud/gfeature-go/internal/strictjson"
)

type ValueType string

const (
	TypeBoolean ValueType = "boolean"
	TypeString  ValueType = "string"
	TypeNumber  ValueType = "number"
	TypeObject  ValueType = "object"
)

// Snapshot is an immutable, published set of flags and reusable segments.
type Snapshot struct {
	SchemaVersion    int                `json:"schemaVersion"`
	EvaluatorVersion int                `json:"evaluatorVersion"`
	Project          string             `json:"project"`
	Environment      string             `json:"environment"`
	Revision         int64              `json:"revision"`
	ETag             string             `json:"etag,omitempty"`
	GeneratedAt      string             `json:"generatedAt,omitempty"`
	Segments         map[string]Segment `json:"segments,omitempty"`
	Flags            map[string]Flag    `json:"flags"`
	Integrity        *SnapshotIntegrity `json:"integrity,omitempty"`
	rawDocument      []byte
}

type SnapshotIntegrity struct {
	Algorithm          string `json:"algorithm"`
	Canonicalization   string `json:"canonicalization"`
	Checksum           string `json:"checksum"`
	KeyID              string `json:"keyId,omitempty"`
	SignatureAlgorithm string `json:"signatureAlgorithm,omitempty"`
	Signature          string `json:"signature,omitempty"`
}

type Segment struct {
	Key        string      `json:"key"`
	Included   []string    `json:"included,omitempty"`
	Excluded   []string    `json:"excluded,omitempty"`
	Conditions []Condition `json:"conditions,omitempty"`
}

type Flag struct {
	Key              string         `json:"key"`
	Type             ValueType      `json:"type"`
	Enabled          bool           `json:"enabled"`
	OffVariant       string         `json:"offVariant"`
	ForcedVariantKey string         `json:"forcedVariantKey,omitempty"`
	Variants         map[string]any `json:"variants"`
	Prerequisites    []Prerequisite `json:"prerequisites,omitempty"`
	Rules            []Rule         `json:"rules,omitempty"`
	Metadata         map[string]any `json:"metadata,omitempty"`
}

type Prerequisite struct {
	FlagKey string `json:"flagKey"`
	Variant string `json:"variant"`
}

type Rule struct {
	ID              string        `json:"id"`
	Segment         string        `json:"segment,omitempty"`
	TimeWindow      *TimeWindow   `json:"timeWindow,omitempty"`
	Conditions      []Condition   `json:"conditions,omitempty"`
	ConditionGroups [][]Condition `json:"conditionGroups,omitempty"`
	MatchTrafficBps *int          `json:"matchTrafficBps,omitempty"`
	Serve           *Serve        `json:"serve,omitempty"`
	Percentage      []Allocation  `json:"percentage,omitempty"`
}

type TimeWindow struct {
	Start string `json:"start,omitempty"`
	End   string `json:"end,omitempty"`
}

type Condition struct {
	Attribute string `json:"attribute"`
	Operator  string `json:"operator"`
	Value     any    `json:"value,omitempty"`
	Values    []any  `json:"values,omitempty"`
}

type Serve struct {
	Variant string `json:"variant"`
}

// Weight is expressed in basis points: 10000 means 100%.
type Allocation struct {
	Variant string `json:"variant"`
	Weight  int    `json:"weight"`
}

type Resolution struct {
	Value        any
	Variant      string
	Reason       string
	ErrorCode    string
	ErrorMessage string
	Metadata     map[string]any
}

const (
	ReasonDefault            = "DEFAULT"
	ReasonStatic             = "STATIC"
	ReasonDisabled           = "DISABLED"
	ReasonTargetingMatch     = "TARGETING_MATCH"
	ReasonSplit              = "SPLIT"
	ReasonPrerequisiteFailed = "PREREQUISITE_FAILED"
	ReasonStale              = "STALE"
	ReasonError              = "ERROR"

	ErrorFlagNotFound     = "FLAG_NOT_FOUND"
	ErrorTypeMismatch     = "TYPE_MISMATCH"
	ErrorParse            = "PARSE_ERROR"
	ErrorInvalidContext   = "INVALID_CONTEXT"
	ErrorProviderNotReady = "PROVIDER_NOT_READY"
	ErrorProviderFatal    = "PROVIDER_FATAL"
	ErrorGeneral          = "GENERAL"
)

// Matches reports whether value conforms to the snapshot value type and JSON limits.
func (typ ValueType) Matches(value any) bool {
	return matchesTypeWithBudget(value, typ, newJSONValueBudget())
}

func matchesTypeWithBudget(value any, typ ValueType, budget *jsonValueBudget) bool {
	switch typ {
	case TypeBoolean:
		_, ok := value.(bool)
		return ok
	case TypeString:
		text, ok := value.(string)
		return ok && validString(text)
	case TypeNumber:
		return strictjson.IsNumber(value)
	case TypeObject:
		if value == nil {
			return false
		}
		kind := reflect.ValueOf(value).Kind()
		return (kind == reflect.Map || kind == reflect.Slice || kind == reflect.Array) && validJSONValueWithBudget(value, 0, budget)
	default:
		return false
	}
}

func matchesRuntimeType(value any, typ ValueType) bool {
	switch typ {
	case TypeBoolean:
		_, ok := value.(bool)
		return ok
	case TypeString:
		_, ok := value.(string)
		return ok
	case TypeNumber:
		switch number := value.(type) {
		case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
			return true
		case float32:
			return !math.IsNaN(float64(number)) && !math.IsInf(float64(number), 0)
		case float64:
			return !math.IsNaN(number) && !math.IsInf(number, 0)
		default:
			return false
		}
	case TypeObject:
		if value == nil {
			return false
		}
		kind := reflect.ValueOf(value).Kind()
		return kind == reflect.Map || kind == reflect.Slice || kind == reflect.Array
	default:
		return false
	}
}

func metadataValue(value any) bool {
	if value == nil {
		return false
	}
	if _, ok := value.(bool); ok {
		return true
	}
	if text, ok := value.(string); ok {
		return validString(text)
	}
	return strictjson.IsNumber(value)
}

func validString(value string) bool {
	return utf8.ValidString(value)
}

func validStrings(values ...string) bool {
	for _, value := range values {
		if !validString(value) {
			return false
		}
	}
	return true
}
