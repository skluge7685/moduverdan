package modulebundle

import (
	"fmt"
	"regexp"
	"strconv"
)

var (
	cpuPattern    = regexp.MustCompile(`^([1-9][0-9]*)(m)?$`)
	memoryPattern = regexp.MustCompile(`^([1-9][0-9]*)(Ki|Mi|Gi)$`)
)

// parseCPU returns millicores: "500m" is 500, "2" is 2000.
func parseCPU(text string) (int64, error) {
	match := cpuPattern.FindStringSubmatch(text)
	if match == nil {
		return 0, fmt.Errorf("cpu %q must be like 250m or 2", text)
	}
	value, err := strconv.ParseInt(match[1], 10, 64)
	if err != nil || value > 1_000_000 {
		return 0, fmt.Errorf("cpu %q is out of range", text)
	}
	if match[2] == "" {
		value *= 1000
	}
	return value, nil
}

// parseMemory returns bytes for quantities like "64Mi" or "2Gi".
func parseMemory(text string) (int64, error) {
	match := memoryPattern.FindStringSubmatch(text)
	if match == nil {
		return 0, fmt.Errorf("memory %q must be like 256Mi or 2Gi", text)
	}
	value, err := strconv.ParseInt(match[1], 10, 64)
	if err != nil || value > 1<<30 {
		return 0, fmt.Errorf("memory %q is out of range", text)
	}
	unit := map[string]int64{"Ki": 1 << 10, "Mi": 1 << 20, "Gi": 1 << 30}[match[2]]
	return value * unit, nil
}
