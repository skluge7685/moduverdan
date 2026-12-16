package platform

import (
	"bytes"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	nodeauth "github.com/moduverdan/moduverdan/contracts/node-auth/v1"
)

const nodeBodyLimit = 16384
const nodeResponseLimit = 1024 * 1024

var nodeOperationPath = regexp.MustCompile(`^/api/admin/nodes/([0-9a-f]{32})/(observe-host-key|confirm-host-key|preflight|approve|enroll|enrollment|history|cordon|uncordon|drain|decommission)$`)

// nodeMethodAllowed reports whether an operation accepts the HTTP method.
// Enrollment and history are reads, drain status is a read and starting a drain
// is a POST, and every other operation is a POST.
func nodeMethodAllowed(operation, method string) bool {
	switch operation {
	case "enrollment", "history":
		return method == http.MethodGet
	case "drain":
		return method == http.MethodGet || method == http.MethodPost
	default:
		return method == http.MethodPost
	}
}

func NewNodeProxy(config Config, logger *slog.Logger) (http.Handler, error) {
	if err := config.validateNodeManager(); err != nil {
		return nil, err
	}
	if config.NodeManagerURL == "" {
		return nil, nil
	}
	if logger == nil {
		return nil, errors.New("node proxy logger is required")
	}
	cert, err := tls.LoadX509KeyPair(config.NodeManagerClientCert, config.NodeManagerClientKey)
	if err != nil {
		return nil, fmt.Errorf("load node-manager client certificate: %w", err)
	}
	ca, err := os.ReadFile(config.NodeManagerCA)
	if err != nil {
		return nil, fmt.Errorf("load node-manager CA: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return nil, errors.New("node-manager CA contains no certificates")
	}
	encoded, err := os.ReadFile(config.NodeDelegationKey)
	if err != nil {
		return nil, fmt.Errorf("load node delegation key: %w", err)
	}
	block, rest := pem.Decode(encoded)
	if block == nil || block.Type != "PRIVATE KEY" || strings.TrimSpace(string(rest)) != "" {
		return nil, errors.New("node delegation key must be a PKCS#8 PEM private key")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("invalid node delegation private key")
	}
	key, ok := parsed.(ed25519.PrivateKey)
	if !ok || len(key) != ed25519.PrivateKeySize {
		return nil, errors.New("node delegation private key must be Ed25519")
	}
	target, err := url.Parse(config.NodeManagerURL)
	if err != nil {
		return nil, errors.New("invalid node-manager URL")
	}
	transport := &http.Transport{
		Proxy: nil,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{cert},
		},
	}
	client := &http.Client{Transport: transport, Timeout: 75 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	return nodeProxy(target, client, key, config.PublicOrigin, logger), nil
}

func nodeProxy(target *url.URL, client *http.Client, key ed25519.PrivateKey, origin string, logger *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, ok := UserFromContext(r.Context())
		if !ok || user.Subject == "" {
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		permission := nodeauth.Read
		switch r.Method {
		case http.MethodGet:
		case http.MethodPost:
			permission = nodeauth.Manage
			if !validSameOrigin(r.Header.Get("Origin"), origin) {
				http.Error(w, "request origin is not allowed", http.StatusForbidden)
				return
			}
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !user.Can(permission) {
			http.Error(w, "permission denied", http.StatusForbidden)
			return
		}
		if r.Body == nil {
			r.Body = http.NoBody
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, nodeBodyLimit))
		if err != nil {
			http.Error(w, "node request body is too large or unreadable", http.StatusRequestEntityTooLarge)
			return
		}
		defer clear(body)
		destination := *target
		destination.Path = "/v1/nodes"
		if r.URL.Path == "/api/admin/monitoring/nodes" {
			if r.Method != http.MethodGet {
				http.Error(w, "invalid node operation", http.StatusBadRequest)
				return
			}
			destination.Path = "/v1/monitoring/nodes"
		} else if r.URL.Path != "/api/admin/nodes" {
			parts := nodeOperationPath.FindStringSubmatch(r.URL.Path)
			if len(parts) != 3 || !nodeMethodAllowed(parts[2], r.Method) {
				http.Error(w, "invalid node operation", http.StatusBadRequest)
				return
			}
			destination.Path += "/" + parts[1] + "/" + parts[2]
		}
		destination.RawPath = ""
		destination.RawQuery = r.URL.RawQuery
		token, err := nodeauth.Sign(key, user.Subject, []string{permission}, r.Method, destination.RequestURI(), body, time.Now())
		if err != nil {
			logger.Error("sign node delegation", "error", err)
			http.Error(w, "node service unavailable", http.StatusServiceUnavailable)
			return
		}
		out, err := http.NewRequestWithContext(r.Context(), r.Method, destination.String(), bytes.NewReader(body))
		if err != nil {
			logger.Error("create node request", "error", err)
			http.Error(w, "node service unavailable", http.StatusServiceUnavailable)
			return
		}
		out.Header.Set("Authorization", "Bearer "+token)
		if contentType := r.Header.Get("Content-Type"); contentType != "" {
			out.Header.Set("Content-Type", contentType)
		}
		// The host is the operator-configured HTTPS origin; user input supplies only the query.
		response, err := client.Do(out) //nolint:gosec // G704: the destination authority is never user-controlled.
		if err != nil {
			logger.Error("node service request failed", "error", err)
			http.Error(w, "node service unavailable", http.StatusBadGateway)
			return
		}
		defer func() { _ = response.Body.Close() }()
		if response.StatusCode >= 300 && response.StatusCode < 400 {
			logger.Error("node service attempted a redirect", "status", response.StatusCode)
			http.Error(w, "node service unavailable", http.StatusBadGateway)
			return
		}
		payload, err := io.ReadAll(io.LimitReader(response.Body, nodeResponseLimit+1))
		if err != nil || len(payload) > nodeResponseLimit {
			logger.Error("node service response invalid", "error", err)
			http.Error(w, "node service unavailable", http.StatusBadGateway)
			return
		}
		if contentType := response.Header.Get("Content-Type"); contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(response.StatusCode)
		if _, err := w.Write(payload); err != nil {
			logger.Error("write node response", "error", err)
		}
	})
}
