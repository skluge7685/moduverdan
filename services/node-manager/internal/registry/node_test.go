package registry

import (
	"context"
	"strings"
	"testing"
)

func sampleInput() Input {
	return Input{
		Name: "test-node", InternalAddress: "node.example", SSHPort: 22,
		Role: "agent", Zone: "zone-a", Labels: map[string]string{"example.org/storage": "ssd"},
	}
}

func TestValidateNodeRegistration(t *testing.T) {
	if err := sampleInput().Validate(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		change func(*Input)
	}{
		{"name", func(n *Input) { n.Name = "invalid_node" }},
		{"address", func(n *Input) { n.InternalAddress = "node:22" }},
		{"external address", func(n *Input) { n.ExternalAddress = "fe80::1%eth0" }},
		{"port", func(n *Input) { n.SSHPort = 65536 }},
		{"role", func(n *Input) { n.Role = "other" }},
		{"external server", func(n *Input) { n.Role, n.ExternalAddress = "server", "192.0.2.1" }},
		{"zone", func(n *Input) { n.Zone = "invalid zone" }},
		{"label name", func(n *Input) { n.Labels = map[string]string{"bad/name/more": "yes"} }},
		{"label value", func(n *Input) { n.Labels = map[string]string{"tier": "bad value"} }},
		{"reserved label", func(n *Input) { n.Labels = map[string]string{"node-role.kubernetes.io/control-plane": ""} }},
		{"reserved k8s label", func(n *Input) { n.Labels = map[string]string{"example.k8s.io/key": "value"} }},
		{"label prefix", func(n *Input) { n.Labels = map[string]string{"bad_prefix/key": "value"} }},
		{"empty label prefix", func(n *Input) { n.Labels = map[string]string{"/key": "value"} }},
		{"too many labels", func(n *Input) {
			n.Labels = map[string]string{}
			for i := 0; i < 33; i++ {
				n.Labels[strings.Repeat("x", i+1)] = "ok"
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := sampleInput()
			tc.change(&node)
			if err := node.Validate(); err == nil {
				t.Fatal("invalid node accepted")
			}
		})
	}
}

func TestStoreRejectsInvalidRequestsBeforeDatabase(t *testing.T) {
	store := &Store{}
	if _, err := store.Register(context.Background(), "", strings.Repeat("a", 32), sampleInput()); err == nil {
		t.Fatal("missing actor accepted")
	}
	node := sampleInput()
	node.Role = "bad"
	if _, err := store.Register(context.Background(), "admin", strings.Repeat("a", 32), node); err == nil {
		t.Fatal("invalid node accepted")
	}
	if _, err := store.Register(context.Background(), "admin", "bad", sampleInput()); err == nil {
		t.Fatal("invalid nonce accepted")
	}
	for _, tc := range []struct {
		cursor string
		limit  int
	}{{"", 0}, {"", 201}, {"bad", 10}, {strings.Repeat("z", 32), 10}, {strings.Repeat("A", 32), 10}} {
		if _, err := store.List(context.Background(), tc.cursor, tc.limit); err == nil {
			t.Fatal("invalid listing request accepted")
		}
	}
}
