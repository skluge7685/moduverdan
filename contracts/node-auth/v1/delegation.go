// Package nodeauth defines the signed, request-bound node-manager identity contract.
package nodeauth

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const (
	Issuer     = "moduverdan-gateway"
	Audience   = "moduverdan-node-manager"
	Read       = "platform.nodes.read"
	Manage     = "platform.nodes.manage"
	lifetime   = 30 * time.Second
	tokenLimit = 8192
	bodyLimit  = 16384
)

type Actor struct {
	Subject     string
	Permissions []string
	Nonce       string
}

func (a Actor) Can(permission string) bool { return slices.Contains(a.Permissions, permission) }

type requestClaims struct {
	Permissions []string `json:"permissions"`
	Method      string   `json:"method"`
	URI         string   `json:"uri"`
	BodySHA256  string   `json:"body_sha256"`
}

// Sign produces a short-lived delegation bound to the exact request.
func Sign(key ed25519.PrivateKey, subject string, permissions []string, method, uri string, body []byte, now time.Time) (string, error) {
	if len(key) != ed25519.PrivateKeySize || !validSubject(subject) || !validRequest(method, uri, body) || !validPermissions(permissions) {
		return "", errors.New("invalid delegation input")
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", fmt.Errorf("generate delegation nonce: %w", err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.EdDSA, Key: key}, (&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		return "", fmt.Errorf("create delegation signer: %w", err)
	}
	now = now.UTC().Truncate(time.Second)
	digest := sha256.Sum256(body)
	standard := jwt.Claims{
		Issuer: Issuer, Subject: subject, Audience: jwt.Audience{Audience},
		ID: hex.EncodeToString(nonce[:]), IssuedAt: jwt.NewNumericDate(now),
		NotBefore: jwt.NewNumericDate(now), Expiry: jwt.NewNumericDate(now.Add(lifetime)),
	}
	return jwt.Signed(signer).Claims(standard).Claims(requestClaims{
		Permissions: permissions, Method: method, URI: uri, BodySHA256: hex.EncodeToString(digest[:]),
	}).Serialize()
}

// Verify authenticates the gateway and checks request binding and permissions.
// Mutating handlers must also consume Actor.Nonce atomically with the operation.
func Verify(key ed25519.PublicKey, token, method, uri string, body []byte, now time.Time) (Actor, error) {
	if len(key) != ed25519.PublicKeySize || len(token) == 0 || len(token) > tokenLimit || !validRequest(method, uri, body) {
		return Actor{}, errors.New("invalid delegation")
	}
	parsed, err := jwt.ParseSigned(token, []jose.SignatureAlgorithm{jose.EdDSA})
	if err != nil {
		return Actor{}, errors.New("invalid delegation")
	}
	var standard jwt.Claims
	var request requestClaims
	if err := parsed.Claims(key, &standard, &request); err != nil {
		return Actor{}, errors.New("invalid delegation signature")
	}
	if standard.IssuedAt == nil || standard.NotBefore == nil || standard.Expiry == nil ||
		!validSubject(standard.Subject) || !validNonce(standard.ID) || len(standard.Audience) != 1 ||
		standard.Expiry.Time().Sub(standard.IssuedAt.Time()) != lifetime ||
		!standard.NotBefore.Time().Equal(standard.IssuedAt.Time()) ||
		!now.Before(standard.Expiry.Time()) {
		return Actor{}, errors.New("invalid delegation claims")
	}
	if err := standard.ValidateWithLeeway(jwt.Expected{
		Issuer: Issuer, AnyAudience: jwt.Audience{Audience}, Time: now,
	}, 0); err != nil {
		return Actor{}, errors.New("invalid or expired delegation")
	}
	digest := sha256.Sum256(body)
	if request.Method != method || request.URI != uri || request.BodySHA256 != hex.EncodeToString(digest[:]) || !validPermissions(request.Permissions) {
		return Actor{}, errors.New("delegation does not match request")
	}
	return Actor{Subject: standard.Subject, Permissions: slices.Clone(request.Permissions), Nonce: standard.ID}, nil
}

func validSubject(subject string) bool {
	return subject != "" && len(subject) <= 256 && strings.TrimSpace(subject) == subject &&
		strings.IndexFunc(subject, unicode.IsControl) == -1
}

func validRequest(method, uri string, body []byte) bool {
	path, _, _ := strings.Cut(uri, "?")
	validPath := (method == "GET" || method == "POST") &&
		(path == "/v1/nodes" || strings.HasPrefix(path, "/v1/nodes/")) ||
		method == "GET" && path == "/v1/monitoring/nodes"
	return validPath &&
		len(uri) <= 2048 && !strings.Contains(uri, "#") &&
		strings.IndexFunc(uri, unicode.IsControl) == -1 && len(body) <= bodyLimit
}

func validNonce(nonce string) bool {
	decoded, err := hex.DecodeString(nonce)
	return err == nil && len(decoded) == 16 && strings.ToLower(nonce) == nonce
}

func validPermissions(permissions []string) bool {
	return len(permissions) > 0 && len(permissions) <= 2 &&
		(len(permissions) != 2 || permissions[0] != permissions[1]) &&
		!slices.ContainsFunc(permissions, func(permission string) bool { return permission != Read && permission != Manage })
}
