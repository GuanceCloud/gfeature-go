package evaluator

import (
	"fmt"
	"regexp"
	"time"
)

var strictRFC3339 = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,6})?(?:Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$`)

func parseRFC3339(value, label string) (time.Time, error) {
	if !strictRFC3339.MatchString(value) {
		return time.Time{}, fmt.Errorf("%s must be RFC3339 with timezone", label)
	}
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s must be RFC3339: %w", label, err)
	}
	return parsed, nil
}
