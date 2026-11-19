package strictjson

import "math"

// MaxSafeInteger is the largest interoperable JSON integer.
const MaxSafeInteger int64 = 1<<53 - 1

// IsNumber reports whether value is a finite, interoperable JSON number.
func IsNumber(value any) bool {
	switch number := value.(type) {
	case int:
		return int64(number) >= -MaxSafeInteger && int64(number) <= MaxSafeInteger
	case int8:
		return true
	case int16:
		return true
	case int32:
		return true
	case int64:
		return number >= -MaxSafeInteger && number <= MaxSafeInteger
	case uint:
		return uint64(number) <= uint64(MaxSafeInteger)
	case uint8:
		return true
	case uint16:
		return true
	case uint32:
		return true
	case uint64:
		return number <= uint64(MaxSafeInteger)
	case float32:
		return interoperableFloat(float64(number))
	case float64:
		return interoperableFloat(number)
	default:
		return false
	}
}

func interoperableFloat(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0) && (math.Trunc(value) != value || math.Abs(value) <= float64(MaxSafeInteger))
}

// Float64 converts a Go numeric value, returning NaN for other types.
func Float64(value any) float64 {
	switch number := value.(type) {
	case int:
		return float64(number)
	case int8:
		return float64(number)
	case int16:
		return float64(number)
	case int32:
		return float64(number)
	case int64:
		return float64(number)
	case uint:
		return float64(number)
	case uint8:
		return float64(number)
	case uint16:
		return float64(number)
	case uint32:
		return float64(number)
	case uint64:
		return float64(number)
	case float32:
		return float64(number)
	case float64:
		return number
	default:
		return math.NaN()
	}
}
