package modulebundle

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var versionPattern = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$`)

type version [3]int

// parseVersion reads a semantic version. A pre-release counts as its release
// (0.1.0-rc.2 is treated as 0.1.0), so release candidates of the platform can
// run modules that require the upcoming release.
func parseVersion(text string) (version, error) {
	match := versionPattern.FindStringSubmatch(strings.TrimSpace(text))
	if match == nil {
		return version{}, fmt.Errorf("%q is not a version like 1.2.3", text)
	}
	var v version
	for i := range v {
		number, err := strconv.Atoi(match[i+1])
		if err != nil {
			return version{}, fmt.Errorf("version %q is out of range", text)
		}
		v[i] = number
	}
	return v, nil
}

func (v version) compare(other version) int {
	for i := range v {
		switch {
		case v[i] < other[i]:
			return -1
		case v[i] > other[i]:
			return 1
		}
	}
	return 0
}

// Satisfies reports whether a version meets a constraint such as ">=1.2.0",
// ">=1.0.0 <2.0.0", "^1.2.3", "~1.2.3", "1.2.x" or "A || B". Comparators
// separated by spaces must all hold; "||" separates alternatives.
func Satisfies(versionText, constraint string) (bool, error) {
	v, err := parseVersion(versionText)
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(constraint) == "" {
		return false, fmt.Errorf("empty version constraint")
	}
	for _, alternative := range strings.Split(constraint, "||") {
		matched := true
		fields := strings.Fields(alternative)
		if len(fields) == 0 {
			return false, fmt.Errorf("empty alternative in constraint %q", constraint)
		}
		for _, comparator := range fields {
			ok, err := satisfiesComparator(v, comparator)
			if err != nil {
				return false, err
			}
			matched = matched && ok
		}
		if matched {
			return true, nil
		}
	}
	return false, nil
}

func satisfiesComparator(v version, comparator string) (bool, error) {
	if comparator == "*" || strings.EqualFold(comparator, "x") {
		return true, nil
	}
	operator := ""
	for _, prefix := range []string{">=", "<=", ">", "<", "=", "^", "~"} {
		if strings.HasPrefix(comparator, prefix) {
			operator = prefix
			break
		}
	}
	operand := strings.TrimPrefix(comparator, operator)
	if strings.ContainsAny(operand, "xX*") {
		return wildcardMatch(v, operand)
	}
	target, err := parseVersion(operand)
	if err != nil {
		return false, fmt.Errorf("invalid constraint %q: %w", comparator, err)
	}
	switch operator {
	case ">=":
		return v.compare(target) >= 0, nil
	case "<=":
		return v.compare(target) <= 0, nil
	case ">":
		return v.compare(target) > 0, nil
	case "<":
		return v.compare(target) < 0, nil
	case "", "=":
		return v.compare(target) == 0, nil
	case "~": // same major and minor
		return v.compare(target) >= 0 && v[0] == target[0] && v[1] == target[1], nil
	default: // "^": same major (or same minor below 1.0.0)
		if v.compare(target) < 0 {
			return false, nil
		}
		if target[0] == 0 {
			return v[0] == 0 && v[1] == target[1], nil
		}
		return v[0] == target[0], nil
	}
}

func wildcardMatch(v version, operand string) (bool, error) {
	parts := strings.Split(operand, ".")
	if len(parts) > 3 {
		return false, fmt.Errorf("invalid constraint %q", operand)
	}
	for i, part := range parts {
		if strings.EqualFold(part, "x") || part == "*" {
			return true, nil
		}
		number, err := strconv.Atoi(part)
		if err != nil {
			return false, fmt.Errorf("invalid constraint %q", operand)
		}
		if v[i] != number {
			return false, nil
		}
	}
	return true, nil
}
