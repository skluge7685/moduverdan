package preflight

import (
	"strings"
	"testing"
	"time"
)

func TestHostReportMapsPortsAndExistingK3sWithoutAssumingSuccess(t *testing.T) {
	for _, tc := range []struct {
		name, output string
		exitCode     int
		portStatus   Status
		k3sStatus    Status
		runtime      Status
	}{
		{"clear", hostOutput(""), 0, Pass, Pass, Pass},
		{"port busy", hostOutput("port-10250"), 1, Fail, Pass, Pass},
		{"existing k3s", hostOutput("existing-k3s"), 1, Pass, Fail, Pass},
		{"runtime state", hostOutput("runtime-state"), 1, Pass, Pass, Fail},
		{"inspection failed", strings.Replace(hostOutput(""), "0 failure(s)", "1 failure(s)", 1), 1, Fail, Pass, Pass},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output := tc.output
			if tc.name == "inspection failed" {
				output = strings.Replace(output, "pass port-6443 checked", "fail ports cannot inspect\npass port-6443 checked", 1)
			}
			checks, err := parseHostReport(output, tc.exitCode, "agent", false, time.Now(), time.Now())
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]Status{}
			for _, check := range checks {
				got[check.ID] = check.Status
			}
			if got["ports"] != tc.portStatus || got["k3s-state"] != tc.k3sStatus || got["runtime-state"] != tc.runtime {
				t.Fatalf("ports=%q k3s=%q runtime=%q", got["ports"], got["k3s-state"], got["runtime-state"])
			}
		})
	}
}
