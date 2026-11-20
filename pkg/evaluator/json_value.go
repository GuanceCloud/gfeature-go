package evaluator

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/GuanceCloud/gfeature-go/internal/strictjson"
)

const (
	maxJSONValueDepth = 128
	maxJSONValueNodes = 100_000
)

type jsonValueBudget struct {
	remaining int
}

func newJSONValueBudget() *jsonValueBudget {
	return &jsonValueBudget{remaining: maxJSONValueNodes}
}

func validJSONValue(value any, depth int) bool {
	return validJSONValueWithBudget(value, depth, newJSONValueBudget())
}

func validContextValue(value any, depth int) bool {
	return validValue(value, depth, true, newJSONValueBudget())
}

// ValidateJSONValue rejects values that cannot be represented consistently by
// every GFeature SDK, including unsafe integers and over-budget object graphs.
func ValidateJSONValue(value any) error {
	if !validJSONValue(value, 0) {
		return fmt.Errorf("value exceeds JSON graph limits or contains a non-interoperable value")
	}
	return nil
}

func validSnapshotGraph(value Snapshot) bool {
	return validSnapshotValue(reflect.ValueOf(value), 0, newJSONValueBudget())
}

func validSnapshotValue(value reflect.Value, depth int, budget *jsonValueBudget) bool {
	if depth > maxJSONValueDepth || budget.remaining == 0 || !value.IsValid() {
		return false
	}
	budget.remaining--
	indirections := 0
	for value.Kind() == reflect.Interface || value.Kind() == reflect.Pointer {
		if value.IsNil() {
			return true
		}
		if indirections == maxJSONValueDepth {
			return false
		}
		indirections++
		value = value.Elem()
	}
	switch value.Kind() {
	case reflect.Bool:
		return true
	case reflect.String:
		return validString(value.String())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return strictjson.IsNumber(value.Interface())
	case reflect.Map:
		if value.Type().Key().Kind() != reflect.String {
			return false
		}
		iterator := value.MapRange()
		for iterator.Next() {
			if !validString(iterator.Key().String()) || !validSnapshotValue(iterator.Value(), depth+1, budget) {
				return false
			}
		}
		return true
	case reflect.Slice, reflect.Array:
		for index := 0; index < value.Len(); index++ {
			if !validSnapshotValue(value.Index(index), depth+1, budget) {
				return false
			}
		}
		return true
	case reflect.Struct:
		for index := 0; index < value.NumField(); index++ {
			field := value.Type().Field(index)
			tag := strings.Split(field.Tag.Get("json"), ",")
			if field.PkgPath != "" || tag[0] == "-" {
				continue
			}
			if len(tag) > 1 && slices.Contains(tag[1:], "omitempty") && isEmptyJSONValue(value.Field(index)) {
				continue
			}
			if !validSnapshotValue(value.Field(index), depth+1, budget) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func isEmptyJSONValue(value reflect.Value) bool {
	switch value.Kind() {
	case reflect.Array, reflect.Map, reflect.Slice, reflect.String:
		return value.Len() == 0
	case reflect.Bool:
		return !value.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return value.Int() == 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return value.Uint() == 0
	case reflect.Float32, reflect.Float64:
		return value.Float() == 0
	case reflect.Interface, reflect.Pointer:
		return value.IsNil()
	default:
		return false
	}
}

func validJSONValueWithBudget(value any, depth int, budget *jsonValueBudget) bool {
	return validValue(value, depth, false, budget)
}

func validValue(value any, depth int, allowDatetime bool, budget *jsonValueBudget) bool {
	if depth > maxJSONValueDepth || budget.remaining == 0 {
		return false
	}
	budget.remaining--
	if allowDatetime {
		if timestamp, ok := value.(time.Time); ok {
			_, err := timestamp.MarshalJSON()
			return err == nil
		}
	}
	switch value := value.(type) {
	case nil, bool:
		return true
	case string:
		return validString(value)
	case int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64, float32, float64:
		return strictjson.IsNumber(value)
	}
	reflected := reflect.ValueOf(value)
	switch reflected.Kind() {
	case reflect.Map:
		if reflected.Type().Key().Kind() != reflect.String {
			return false
		}
		iterator := reflected.MapRange()
		for iterator.Next() {
			if !validString(iterator.Key().String()) {
				return false
			}
			if !validValue(iterator.Value().Interface(), depth+1, allowDatetime, budget) {
				return false
			}
		}
		return true
	case reflect.Slice, reflect.Array:
		for index := 0; index < reflected.Len(); index++ {
			if !validValue(reflected.Index(index).Interface(), depth+1, allowDatetime, budget) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// NormalizeContext converts SDK context values (including time.Time) to their JSON representation.
func NormalizeContext(original map[string]any) (map[string]any, error) {
	if !validContextValue(original, 0) {
		return nil, fmt.Errorf("evaluation context contains a non-interoperable JSON value")
	}
	payload, err := json.Marshal(original)
	if err != nil {
		return nil, fmt.Errorf("evaluation context contains an unsupported value: %w", err)
	}
	var normalized map[string]any
	if err := json.Unmarshal(payload, &normalized); err != nil {
		return nil, fmt.Errorf("evaluation context is not valid JSON: %w", err)
	}
	if !validJSONValue(normalized, 0) {
		return nil, fmt.Errorf("evaluation context contains a non-interoperable JSON value")
	}
	normalizeContextDates(original, normalized)
	return normalized, nil
}

// Retain encoding/json's handling of other Go types, including []byte.
func normalizeContextDates(original, decoded any) any {
	if timestamp, ok := original.(time.Time); ok {
		return timestamp.UTC().Format(time.RFC3339Nano)
	}
	source := reflect.ValueOf(original)
	switch target := decoded.(type) {
	case map[string]any:
		if source.Kind() == reflect.Map {
			iter := source.MapRange()
			for iter.Next() {
				key := iter.Key().String()
				if value, ok := target[key]; ok {
					target[key] = normalizeContextDates(iter.Value().Interface(), value)
				}
			}
		}
	case []any:
		if (source.Kind() == reflect.Array || source.Kind() == reflect.Slice) && source.Len() == len(target) {
			for i := range target {
				target[i] = normalizeContextDates(source.Index(i).Interface(), target[i])
			}
		}
	}
	return decoded
}
