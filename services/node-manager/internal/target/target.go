// Package target validates and pins an SSH destination before enrollment.
package target

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"sort"
	"strings"
)

type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

type Policy struct {
	allowed  []netip.Prefix
	excluded []netip.Prefix
}

func (p Policy) Configured() bool { return len(p.allowed) > 0 && len(p.excluded) > 0 }

// Destination can only be obtained from a successful policy check.
type Destination struct {
	address netip.AddrPort
}

func (d Destination) AddrPort() netip.AddrPort { return d.address }

// NewPolicy requires explicit allow, pod and service networks, including both
// address families where the cluster uses them.
func NewPolicy(allowed, pod, service []netip.Prefix) (Policy, error) {
	if len(allowed) == 0 || len(pod) == 0 || len(service) == 0 {
		return Policy{}, fmt.Errorf("allow, pod and service CIDRs must all be configured")
	}
	p := Policy{}
	for _, list := range [][]netip.Prefix{allowed, pod, service} {
		for _, prefix := range list {
			if !prefix.IsValid() || prefix.Addr().Is4In6() || prefix.Addr().Zone() != "" {
				return Policy{}, fmt.Errorf("invalid CIDR %q", prefix)
			}
		}
	}
	p.allowed = append(p.allowed, allowed...)
	p.excluded = append(p.excluded, pod...)
	p.excluded = append(p.excluded, service...)
	for _, cidr := range []string{
		"0.0.0.0/8", "127.0.0.0/8", "169.254.0.0/16", "224.0.0.0/4", "240.0.0.0/4",
		"100.100.100.200/32", "168.63.129.16/32",
		"::/96", "64:ff9b::/96", "64:ff9b:1::/48", "2001::/32", "2002::/16",
		"fe80::/10", "ff00::/8", "fd00:ec2::254/128",
	} {
		p.excluded = append(p.excluded, netip.MustParsePrefix(cidr))
	}
	return p, nil
}

// Resolve validates every DNS answer and returns the numeric address to dial.
// Callers must use the returned AddrPort directly, without resolving host again.
func (p Policy) Resolve(ctx context.Context, resolver Resolver, host string, port int) (Destination, error) {
	if !p.Configured() {
		return Destination{}, fmt.Errorf("target policy is not configured")
	}
	if port < 1 || port > 65535 {
		return Destination{}, fmt.Errorf("invalid SSH port")
	}
	var addresses []netip.Addr
	if addr, err := netip.ParseAddr(host); err == nil {
		addresses = []netip.Addr{addr}
	} else {
		if !ValidHostname(host) {
			return Destination{}, fmt.Errorf("invalid SSH host")
		}
		if resolver == nil {
			return Destination{}, fmt.Errorf("DNS resolver is required")
		}
		var err error
		addresses, err = resolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return Destination{}, fmt.Errorf("resolve SSH host: %w", err)
		}
	}
	if len(addresses) == 0 {
		return Destination{}, fmt.Errorf("SSH host has no addresses")
	}
	candidates := make([]netip.Addr, 0, len(addresses))
	for _, addr := range addresses {
		if !addr.IsValid() || addr.Zone() != "" {
			return Destination{}, fmt.Errorf("SSH host has an invalid address")
		}
		addr = addr.Unmap()
		if !addr.IsGlobalUnicast() || contains(p.excluded, addr) || !contains(p.allowed, addr) {
			return Destination{}, fmt.Errorf("SSH host has a prohibited address: %s", addr)
		}
		candidates = append(candidates, addr)
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].Compare(candidates[j]) < 0 })
	return Destination{address: netip.AddrPortFrom(candidates[0], uint16(port))}, nil
}

func contains(prefixes []netip.Prefix, addr netip.Addr) bool {
	for _, prefix := range prefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// ValidHostname reports whether host is a syntactically valid non-local DNS name.
func ValidHostname(host string) bool {
	host = strings.TrimSuffix(host, ".")
	if len(host) == 0 || len(host) > 253 || strings.EqualFold(host, "localhost") ||
		strings.HasSuffix(strings.ToLower(host), ".localhost") {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			switch {
			case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-':
			default:
				return false
			}
		}
	}
	return true
}

var _ Resolver = (*net.Resolver)(nil)
