// Package config validates node-manager runtime configuration.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/moduverdan/moduverdan/services/node-manager/internal/target"
)

type Config struct {
	DatabaseURL    string
	Listen         string
	HealthListen   string
	TLSCert        string
	TLSKey         string
	ClientCA       string
	GatewayKey     string
	ClusterAPIName string
	RegistryHost   string
	KubeAPIURL     string
	KubeCAFile     string
	KubeTokenFile  string
	BundleDir      string
	// ServerTokenNamespace holds the Secret with the K3s server node-token. Optional.
	ServerTokenNamespace string
	Policy               target.Policy
}

func Load() (Config, error) {
	environment := os.Getenv("PLATFORM_ENV")
	if environment == "" {
		environment = "production"
	}
	if environment != "development" && environment != "production" {
		return Config{}, errors.New("PLATFORM_ENV must be production or development")
	}
	c := Config{
		DatabaseURL: os.Getenv("NODE_MANAGER_DATABASE_URL"), Listen: os.Getenv("NODE_MANAGER_LISTEN"),
		HealthListen: os.Getenv("NODE_MANAGER_HEALTH_LISTEN"), TLSCert: os.Getenv("NODE_MANAGER_TLS_CERT"),
		TLSKey: os.Getenv("NODE_MANAGER_TLS_KEY"), ClientCA: os.Getenv("NODE_MANAGER_CLIENT_CA"),
		GatewayKey:           os.Getenv("NODE_MANAGER_GATEWAY_PUBLIC_KEY"),
		ClusterAPIName:       os.Getenv("NODE_MANAGER_CLUSTER_API_NAME"),
		RegistryHost:         os.Getenv("NODE_MANAGER_REGISTRY_HOST"),
		KubeAPIURL:           os.Getenv("NODE_MANAGER_KUBE_API_URL"),
		KubeCAFile:           os.Getenv("NODE_MANAGER_KUBE_CA_FILE"),
		KubeTokenFile:        os.Getenv("NODE_MANAGER_KUBE_TOKEN_FILE"),
		BundleDir:            os.Getenv("NODE_MANAGER_BUNDLE_DIR"),
		ServerTokenNamespace: os.Getenv("NODE_MANAGER_SERVER_TOKEN_NAMESPACE"),
	}
	if c.KubeAPIURL != "" || c.KubeCAFile != "" || c.KubeTokenFile != "" || c.BundleDir != "" {
		if c.KubeAPIURL == "" || c.KubeCAFile == "" || c.KubeTokenFile == "" || c.BundleDir == "" {
			return Config{}, errors.New("enrollment needs NODE_MANAGER_KUBE_API_URL, NODE_MANAGER_KUBE_CA_FILE, NODE_MANAGER_KUBE_TOKEN_FILE and NODE_MANAGER_BUNDLE_DIR together")
		}
	}
	for _, value := range []struct{ name, value string }{
		{"NODE_MANAGER_DATABASE_URL", c.DatabaseURL}, {"NODE_MANAGER_LISTEN", c.Listen},
		{"NODE_MANAGER_HEALTH_LISTEN", c.HealthListen}, {"NODE_MANAGER_TLS_CERT", c.TLSCert},
		{"NODE_MANAGER_TLS_KEY", c.TLSKey}, {"NODE_MANAGER_CLIENT_CA", c.ClientCA},
		{"NODE_MANAGER_GATEWAY_PUBLIC_KEY", c.GatewayKey},
	} {
		if value.value == "" {
			return Config{}, fmt.Errorf("%s is required", value.name)
		}
	}
	for _, address := range []string{c.Listen, c.HealthListen} {
		_, port, err := net.SplitHostPort(address)
		number, portErr := strconv.Atoi(port)
		if err != nil || portErr != nil || number < 1 || number > 65535 {
			return Config{}, errors.New("node-manager listen addresses must include a nonzero port")
		}
	}
	database, err := url.Parse(c.DatabaseURL)
	if err != nil || (database.Scheme != "postgres" && database.Scheme != "postgresql") ||
		database.Hostname() == "" || database.Path == "" {
		return Config{}, errors.New("NODE_MANAGER_DATABASE_URL must be an absolute PostgreSQL URL")
	}
	if environment == "production" {
		host := database.Hostname()
		if !target.ValidHostname(host) {
			return Config{}, errors.New("production database requires a non-local DNS name")
		}
		if c.ClusterAPIName != "" {
			if !target.ValidHostname(c.ClusterAPIName) {
				return Config{}, errors.New("NODE_MANAGER_CLUSTER_API_NAME must be a non-local DNS name")
			}
			if _, err := netip.ParseAddr(c.ClusterAPIName); err == nil {
				return Config{}, errors.New("NODE_MANAGER_CLUSTER_API_NAME must be a DNS name")
			}
		}
		if c.RegistryHost != "" && !target.ValidHostname(c.RegistryHost) {
			return Config{}, errors.New("NODE_MANAGER_REGISTRY_HOST must be a non-local DNS name")
		}
		if _, err := netip.ParseAddr(host); err == nil {
			return Config{}, errors.New("production database requires a DNS name, not an IP")
		}
		query, err := url.ParseQuery(database.RawQuery)
		if err != nil || len(query["sslmode"]) != 1 || query["sslmode"][0] != "verify-full" {
			return Config{}, errors.New("production database requires sslmode=verify-full")
		}
	}
	allowed, err := parseCIDRs("NODE_MANAGER_ALLOWED_SSH_CIDRS")
	if err != nil {
		return Config{}, err
	}
	pod, err := parseCIDRs("NODE_MANAGER_POD_CIDRS")
	if err != nil {
		return Config{}, err
	}
	service, err := parseCIDRs("NODE_MANAGER_SERVICE_CIDRS")
	if err != nil {
		return Config{}, err
	}
	c.Policy, err = target.NewPolicy(allowed, pod, service)
	if err != nil {
		return Config{}, err
	}
	return c, nil
}

func parseCIDRs(name string) ([]netip.Prefix, error) {
	var prefixes []netip.Prefix
	for _, value := range strings.Split(os.Getenv(name), ",") {
		value = strings.TrimSpace(value)
		if value == "" {
			return nil, fmt.Errorf("%s requires explicit CIDRs", name)
		}
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			return nil, fmt.Errorf("%s contains an invalid CIDR", name)
		}
		prefixes = append(prefixes, prefix)
	}
	return prefixes, nil
}
