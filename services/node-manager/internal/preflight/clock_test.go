package preflight

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestHostClockSkewUsesConservativeLatencyBounds(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	for _, tc := range []struct {
		name       string
		detail     string
		start, end time.Time
		want       Status
	}{
		{"synchronized", fmt.Sprint(now.Unix()), now, now.Add(time.Second), Pass},
		{"behind", fmt.Sprint(now.Add(-31 * time.Second).Unix()), now, now.Add(time.Second), Fail},
		{"ahead", fmt.Sprint(now.Add(31 * time.Second).Unix()), now, now.Add(time.Second), Fail},
		{"uncertain latency", fmt.Sprint(now.Unix()), now.Add(-31 * time.Second), now, Fail},
		{"invalid clock", "invalid", now, now, Fail},
		{"local clock moved backwards", fmt.Sprint(now.Unix()), now, now.Add(-time.Second), Fail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output := hostOutput("")
			lines := strings.Split(output, "\n")
			for i, line := range lines {
				if strings.HasPrefix(line, "pass host-clock ") {
					lines[i] = "pass host-clock " + tc.detail
				}
			}
			checks, err := parseHostReport(strings.Join(lines, "\n"), 0, "agent", false, tc.start, tc.end)
			if err != nil {
				t.Fatal(err)
			}
			for _, check := range checks {
				if check.ID == "clock-skew" {
					if check.Status != tc.want {
						t.Fatalf("clock status = %s, want %s", check.Status, tc.want)
					}
					return
				}
			}
			t.Fatal("clock-skew check missing")
		})
	}
}
