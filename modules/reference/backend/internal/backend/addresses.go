package backend

import (
	"fmt"
	"net"
	"net/url"
	"strings"
)

// ValidateAddresses keeps a production deployment free of addresses that only work on one machine:
// the database and NATS are reached by name (Kubernetes Service DNS), never by loopback or a fixed IP,
// and neither may be missing. Development (PLATFORM_ENV=development) skips this check.
func ValidateAddresses(databaseURL, natsURL string) error {
	if natsURL == "" {
		return fmt.Errorf("NATS_URL must be set")
	}
	for name, value := range map[string]string{"DATABASE_URL": databaseURL, "NATS_URL": natsURL} {
		// A NATS client may be given several servers.
		for _, address := range strings.Split(value, ",") {
			parsed, err := url.Parse(strings.TrimSpace(address))
			if err != nil || parsed.Hostname() == "" {
				return fmt.Errorf("%s must be a URL with a host name", name)
			}
			host := parsed.Hostname()
			if host == "localhost" || strings.HasSuffix(host, ".localhost") {
				return fmt.Errorf("%s: %q is a loopback name; use the service name (PLATFORM_ENV=development allows local addresses)", name, host)
			}
			if net.ParseIP(host) != nil {
				return fmt.Errorf("%s: %q is an IP address; use a DNS name so the address can move with the node", name, host)
			}
		}
	}
	return nil
}
