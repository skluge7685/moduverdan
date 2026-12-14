package modulebundle

import "testing"

func TestSatisfies(t *testing.T) {
	for _, test := range []struct {
		version, constraint string
		want                bool
	}{
		{"0.1.0", ">=0.1.0", true},
		{"0.1.0-rc.2", ">=0.1.0", true}, // a release candidate counts as its release
		{"0.0.9", ">=0.1.0", false},
		{"1.28.5", ">=1.28.0 <2.0.0", true},
		{"2.0.0", ">=1.28.0 <2.0.0", false},
		{"1.2.3", "=1.2.3", true},
		{"1.2.3", "1.2.3", true},
		{"1.2.4", "1.2.3", false},
		{"1.9.0", "^1.2.3", true},
		{"2.0.0", "^1.2.3", false},
		{"1.2.2", "^1.2.3", false},
		{"0.2.9", "^0.2.3", true},
		{"0.3.0", "^0.2.3", false},
		{"1.2.9", "~1.2.3", true},
		{"1.3.0", "~1.2.3", false},
		{"1.2.7", "1.2.x", true},
		{"1.3.0", "1.2.x", false},
		{"1.9.9", "1.x", true},
		{"5.0.0", "*", true},
		{"3.0.0", ">=1.0.0 <2.0.0 || >=3.0.0", true},
		{"2.5.0", ">=1.0.0 <2.0.0 || >=3.0.0", false},
		{"1.2.3", "<=1.2.3", true},
		{"1.2.3", ">1.2.3", false},
		{"v1.2.3", ">=1.2.0", true},
	} {
		got, err := Satisfies(test.version, test.constraint)
		if err != nil || got != test.want {
			t.Errorf("Satisfies(%q, %q) = %v, %v; want %v", test.version, test.constraint, got, err, test.want)
		}
	}
}

func TestSatisfiesRejectsInvalidInput(t *testing.T) {
	for _, test := range [][2]string{
		{"1.2", ">=1.0.0"}, {"latest", ">=1.0.0"}, {"1.0.0", ""}, {"1.0.0", ">=banana"},
		{"1.0.0", " || "}, {"1.0.0", "1.2.3.4.x"}, {"1.0.0", "1.a.x"}, {"99999999999999999999.0.0", ">=1.0.0"},
	} {
		if _, err := Satisfies(test[0], test[1]); err == nil {
			t.Errorf("Satisfies(%q, %q) must fail", test[0], test[1])
		}
	}
}

func TestQuantities(t *testing.T) {
	for text, want := range map[string]int64{"100m": 100, "1": 1000, "2": 2000, "500m": 500} {
		if got, err := parseCPU(text); err != nil || got != want {
			t.Errorf("parseCPU(%q) = %d, %v", text, got, err)
		}
	}
	for text, want := range map[string]int64{"64Mi": 64 << 20, "1Gi": 1 << 30, "512Ki": 512 << 10} {
		if got, err := parseMemory(text); err != nil || got != want {
			t.Errorf("parseMemory(%q) = %d, %v", text, got, err)
		}
	}
	for _, bad := range []string{"", "0", "-1", "1.5", "100M", "abc", "99999999999m"} {
		if _, err := parseCPU(bad); err == nil {
			t.Errorf("parseCPU(%q) must fail", bad)
		}
	}
	for _, bad := range []string{"", "0Mi", "64", "64MB", "1Ti", "99999999999Gi"} {
		if _, err := parseMemory(bad); err == nil {
			t.Errorf("parseMemory(%q) must fail", bad)
		}
	}
}
