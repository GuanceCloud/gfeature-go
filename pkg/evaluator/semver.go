package evaluator

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
)

type semanticVersion struct {
	core       []string
	prerelease []string
}

var (
	versionDigits     = regexp.MustCompile(`^[0-9]+$`)
	versionIdentifier = regexp.MustCompile(`^[0-9A-Za-z-]+$`)
)

func parseVersion(value any) (semanticVersion, bool) {
	text, ok := value.(string)
	if !ok {
		return semanticVersion{}, false
	}
	version, build, hasBuild := strings.Cut(text, "+")
	if hasBuild {
		for id := range strings.SplitSeq(build, ".") {
			if !versionIdentifier.MatchString(id) {
				return semanticVersion{}, false
			}
		}
	}
	core, pre, hasPre := strings.Cut(version, "-")
	parts := strings.Split(core, ".")
	for _, id := range parts {
		if !versionDigits.MatchString(id) || len(id) > 1 && id[0] == '0' {
			return semanticVersion{}, false
		}
	}
	for len(parts) > 0 && parts[len(parts)-1] == "0" {
		parts = parts[:len(parts)-1]
	}
	result := semanticVersion{core: parts}
	if hasPre {
		result.prerelease = strings.Split(pre, ".")
		for _, id := range result.prerelease {
			if !versionIdentifier.MatchString(id) || len(id) > 1 && id[0] == '0' && versionDigits.MatchString(id) {
				return semanticVersion{}, false
			}
		}
	}
	return result, true
}

func compareVersionNumber(left, right string) int {
	if order := cmp.Compare(len(left), len(right)); order != 0 {
		return order
	}
	return strings.Compare(left, right)
}

func comparePrereleaseID(left, right string) int {
	leftNumeric, rightNumeric := versionDigits.MatchString(left), versionDigits.MatchString(right)
	switch {
	case leftNumeric && rightNumeric:
		return compareVersionNumber(left, right)
	case leftNumeric:
		return -1
	case rightNumeric:
		return 1
	default:
		return strings.Compare(left, right)
	}
}

func (v semanticVersion) compare(other semanticVersion) int {
	if order := slices.CompareFunc(v.core, other.core, compareVersionNumber); order != 0 {
		return order
	}
	if len(v.prerelease) == 0 || len(other.prerelease) == 0 {
		return cmp.Compare(len(other.prerelease), len(v.prerelease))
	}
	return slices.CompareFunc(v.prerelease, other.prerelease, comparePrereleaseID)
}

func matchesVersion(operator string, left, right any) bool {
	actual, ok := parseVersion(left)
	if !ok {
		return false
	}
	expected, ok := parseVersion(right)
	if !ok {
		return false
	}
	order := actual.compare(expected)
	switch operator {
	case "semver_equals":
		return order == 0
	case "semver_not_equals":
		return order != 0
	case "semver_less_than":
		return order < 0
	case "semver_less_or_equal":
		return order <= 0
	case "semver_greater_than":
		return order > 0
	case "semver_greater_or_equal":
		return order >= 0
	default:
		return false
	}
}
