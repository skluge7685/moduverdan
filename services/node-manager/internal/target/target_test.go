package target

import (
	"context"
	"errors"
	"net/netip"
	"testing"
)

type fakeResolver struct {
	answers []netip.Addr
	err     error
	calls   int
}

func (r *fakeResolver) LookupNetIP(_ context.Context, network, host string) ([]netip.Addr, error) {
	r.calls++
	if network != "ip" || host != "node.example" {
		return nil, errors.New("unexpected lookup")
	}
	return r.answers, r.err
}

func prefixes(values ...string) []netip.Prefix {
	result := make([]netip.Prefix, 0, len(values))
	for _, value := range values {
		result = append(result, netip.MustParsePrefix(value))
	}
	return result
}

func testPolicy(t *testing.T) Policy {
	t.Helper()
	p, err := NewPolicy(prefixes("0.0.0.0/0", "::/0"), prefixes("10.42.0.0/16", "fd42::/48"), prefixes("10.43.0.0/16", "fd43::/48"))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestNewPolicyRequiresExplicitNetworks(t *testing.T) {
	valid := prefixes("10.0.0.0/8")
	for _, tc := range []struct {
		name                string
		allow, pod, service []netip.Prefix
	}{
		{"missing allow", nil, valid, valid},
		{"missing pod", valid, nil, valid},
		{"missing service", valid, valid, nil},
		{"invalid prefix", []netip.Prefix{{}}, valid, valid},
		{"mapped prefix", prefixes("::ffff:10.0.0.0/104"), valid, valid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewPolicy(tc.allow, tc.pod, tc.service); err == nil {
				t.Fatal("expected invalid configuration to fail")
			}
		})
	}
}

func TestResolveRejectsForbiddenAddresses(t *testing.T) {
	p := testPolicy(t)
	for _, host := range []string{
		"0.1.2.3", "127.0.0.1", "::ffff:127.0.0.1", "::1",
		"169.254.169.254", "fe80::1", "ff02::1", "224.0.0.1",
		"255.255.255.255", "100.100.100.200", "168.63.129.16", "fd00:ec2::254",
		"64:ff9b::a9fe:a9fe", "64:ff9b:1::1", "2002:a9fe:a9fe::1", "2001::1",
		"10.42.1.1", "10.43.2.1", "fd42::1", "fd43::1",
		"fe80::1%eth0",
	} {
		t.Run(host, func(t *testing.T) {
			if _, err := p.Resolve(context.Background(), nil, host, 22); err == nil {
				t.Fatalf("allowed forbidden address %q", host)
			}
		})
	}
	restricted, err := NewPolicy(prefixes("192.168.1.0/24"), prefixes("10.42.0.0/16"), prefixes("10.43.0.0/16"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = restricted.Resolve(context.Background(), nil, "192.168.2.1", 22); err == nil {
		t.Fatal("allowed address outside allowlist")
	}
}

func TestResolvePinsValidatedAddressAndPort(t *testing.T) {
	p := testPolicy(t)
	resolver := &fakeResolver{answers: []netip.Addr{netip.MustParseAddr("192.168.1.9"), netip.MustParseAddr("192.168.1.3")}}
	got, err := p.Resolve(context.Background(), resolver, "node.example", 2222)
	if err != nil || got.AddrPort() != netip.MustParseAddrPort("192.168.1.3:2222") || resolver.calls != 1 {
		t.Fatalf("got %v, %v, %d lookups", got, err, resolver.calls)
	}
	got, err = p.Resolve(context.Background(), resolver, "::ffff:192.168.1.8", 22)
	if err != nil || got.AddrPort() != netip.MustParseAddrPort("192.168.1.8:22") || resolver.calls != 1 {
		t.Fatalf("literal: got %v, %v, %d lookups", got, err, resolver.calls)
	}
}

func TestResolveFailsClosedForDNSAndInput(t *testing.T) {
	p := testPolicy(t)
	for _, tc := range []struct {
		name     string
		policy   Policy
		host     string
		port     int
		resolver *fakeResolver
	}{
		{"unconfigured", Policy{}, "192.168.1.1", 22, nil},
		{"invalid port", p, "node.example", 0, nil},
		{"oversized port", p, "node.example", 65536, nil},
		{"localhost", p, "LocalHost.", 22, nil},
		{"localhost subdomain", p, "x.localhost", 22, nil},
		{"bad host", p, "node.example:22", 22, nil},
		{"invalid label", p, "-node.example", 22, nil},
		{"no resolver", p, "node.example", 22, nil},
		{"lookup error", p, "node.example", 22, &fakeResolver{err: errors.New("offline")}},
		{"empty answers", p, "node.example", 22, &fakeResolver{}},
		{"invalid answer", p, "node.example", 22, &fakeResolver{answers: []netip.Addr{{}}}},
		{"mixed answers", p, "node.example", 22, &fakeResolver{answers: []netip.Addr{netip.MustParseAddr("192.168.1.1"), netip.MustParseAddr("127.0.0.1")}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var resolver Resolver
			if tc.resolver != nil {
				resolver = tc.resolver
			}
			if got, err := tc.policy.Resolve(context.Background(), resolver, tc.host, tc.port); err == nil {
				t.Fatalf("unexpected success: %v", got)
			}
		})
	}
}

func TestPolicyCopiesConfiguredCIDRs(t *testing.T) {
	allow := prefixes("192.168.1.0/24")
	p, err := NewPolicy(allow, prefixes("10.42.0.0/16"), prefixes("10.43.0.0/16"))
	if err != nil {
		t.Fatal(err)
	}
	allow[0] = netip.MustParsePrefix("0.0.0.0/0")
	if _, err := p.Resolve(context.Background(), nil, "192.168.2.1", 22); err == nil {
		t.Fatal("policy changed when caller mutated its input")
	}
}
