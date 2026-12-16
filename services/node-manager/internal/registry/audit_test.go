package registry

import "testing"

func TestValidAuditEventAcceptsEveryAPIAction(t *testing.T) {
	for _, action := range []string{"node.monitor", "node.cordon", "node.uncordon", "node.drain", "node.decommission", "node.list"} {
		if !validAuditEvent("admin", action, "success") {
			t.Fatalf("action %q rejected", action)
		}
	}
}

func TestValidAuditEventRejectsUnknownInput(t *testing.T) {
	cases := []struct{ actor, action, outcome string }{
		{"", "node.list", "success"},
		{"admin", "node.unknown", "success"},
		{"admin", "node.list", "maybe"},
	}
	for _, c := range cases {
		if validAuditEvent(c.actor, c.action, c.outcome) {
			t.Fatalf("accepted %+v", c)
		}
	}
}
