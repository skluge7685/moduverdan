package preflight

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestHostScriptRejectsUnverifiableOrStartingRuntime(t *testing.T) {
	for _, tc := range []struct {
		name, show, expected string
	}{
		{"unavailable systemd", "exit 1", "fail  runtime-state      cannot verify container runtime services"},
		{"starting service", "echo activating", "fail  runtime-state      container runtime state or an active runtime service exists"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			mocks := map[string]string{
				"systemctl": "#!/bin/sh\nif [ \"$1\" = show ]; then " + tc.show + "; else exit 3; fi\n",
				"curl":      "#!/bin/sh\nexit 1\n",
				"getent":    "#!/bin/sh\nexit 1\n",
			}
			for name, content := range mocks {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command("bash", "--noprofile", "--norc", "-s", "--", "--role", "agent", "--api-name", "api.example", "--enrollment")
			cmd.Env = []string{"PATH=" + dir + ":/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
			cmd.Stdin = strings.NewReader(hostScript)
			output, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(output), tc.expected) {
				t.Fatalf("runtime failure missing: %v\n%s", err, output)
			}
		})
	}
}
