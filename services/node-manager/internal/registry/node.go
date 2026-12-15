// Package registry stores non-secret node enrollment metadata.
package registry

import (
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"time"

	"github.com/moduverdan/moduverdan/services/node-manager/internal/target"
)

var (
	dnsLabel   = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	labelValue = regexp.MustCompile(`^([A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?)?$`)
)

type Input struct {
	Name            string            `json:"name"`
	InternalAddress string            `json:"internalAddress"`
	ExternalAddress string            `json:"externalAddress,omitempty"`
	SSHPort         int               `json:"sshPort"`
	Role            string            `json:"role"`
	Zone            string            `json:"zone"`
	Labels          map[string]string `json:"labels"`
}

type Node struct {
	Input
	ID        string    `json:"id"`
	State     string    `json:"state"`
	CreatedBy string    `json:"createdBy"`
	CreatedAt time.Time `json:"createdAt"`
}

// Validate checks syntax only. A connection additionally requires target.Policy
// to resolve and pin its address; registration never authorizes a connection.
func (n Input) Validate() error {
	if !validDNSLabel(n.Name) {
		return errors.New("invalid node name")
	}
	if !validAddress(n.InternalAddress) || n.ExternalAddress != "" && !validAddress(n.ExternalAddress) {
		return errors.New("invalid node address")
	}
	if n.SSHPort < 1 || n.SSHPort > 65535 {
		return errors.New("invalid SSH port")
	}
	if n.Role != "agent" && n.Role != "server" {
		return errors.New("invalid node role")
	}
	if n.Role == "server" && n.ExternalAddress != "" {
		return errors.New("external nodes must be agents")
	}
	if !validDNSLabel(n.Zone) {
		return errors.New("invalid zone")
	}
	if len(n.Labels) > 32 {
		return errors.New("too many node labels")
	}
	for key, value := range n.Labels {
		parts := strings.Split(key, "/")
		if len(parts) > 2 || !validLabelName(parts[len(parts)-1]) || len(value) > 63 || !labelValue.MatchString(value) {
			return fmt.Errorf("invalid node label %q", key)
		}
		if len(parts) == 2 && (!validLabelPrefix(parts[0]) || reservedPrefix(parts[0])) {
			return fmt.Errorf("invalid or reserved node label prefix %q", parts[0])
		}
	}
	return nil
}

func validDNSLabel(s string) bool { return len(s) > 0 && len(s) <= 63 && dnsLabel.MatchString(s) }

func validAddress(s string) bool {
	if addr, err := netip.ParseAddr(s); err == nil {
		return addr.Zone() == ""
	}
	return target.ValidHostname(s)
}

func validLabelName(s string) bool {
	return len(s) > 0 && len(s) <= 63 && labelValue.MatchString(s)
}

func validLabelPrefix(s string) bool {
	if len(s) == 0 || len(s) > 253 {
		return false
	}
	for _, part := range strings.Split(s, ".") {
		if !validDNSLabel(part) {
			return false
		}
	}
	return true
}

func reservedPrefix(s string) bool {
	return s == "kubernetes.io" || strings.HasSuffix(s, ".kubernetes.io") ||
		s == "k8s.io" || strings.HasSuffix(s, ".k8s.io")
}
