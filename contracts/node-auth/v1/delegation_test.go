package nodeauth

import (
	"crypto/ed25519"
	"crypto/rand"
	"strings"
	"testing"
	"time"
)

func TestDelegationIsRequestBoundAndExpires(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	body := []byte(`{"name":"test"}`)
	token, err := Sign(private, "administrator", []string{Read, Manage}, "POST", "/v1/nodes?source=admin", body, now)
	if err != nil {
		t.Fatal(err)
	}
	actor, err := Verify(public, token, "POST", "/v1/nodes?source=admin", body, now)
	if err != nil || actor.Subject != "administrator" || !actor.Can(Manage) || !actor.Can(Read) || actor.Nonce == "" {
		t.Fatalf("invalid actor: %#v, %v", actor, err)
	}
	otherPublic, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name        string
		key         ed25519.PublicKey
		token       string
		method, uri string
		body        []byte
		time        time.Time
	}{
		{"different key", otherPublic, token, "POST", "/v1/nodes?source=admin", body, now},
		{"changed body", public, token, "POST", "/v1/nodes?source=admin", []byte("other"), now},
		{"changed method", public, token, "GET", "/v1/nodes?source=admin", body, now},
		{"changed query", public, token, "POST", "/v1/nodes?source=other", body, now},
		{"expired", public, token, "POST", "/v1/nodes?source=admin", body, now.Add(30 * time.Second)},
		{"issued in future", public, token, "POST", "/v1/nodes?source=admin", body, now.Add(-time.Second)},
		{"tampered", public, token + "a", "POST", "/v1/nodes?source=admin", body, now},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Verify(tc.key, tc.token, tc.method, tc.uri, tc.body, tc.time); err == nil {
				t.Fatal("invalid delegation accepted")
			}
		})
	}
}

func TestSignRejectsInvalidInputs(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, tc := range []struct {
		subject     string
		permissions []string
		method, uri string
		body        []byte
	}{
		{"", []string{Read}, "GET", "/v1/nodes", nil},
		{"name\nother", []string{Read}, "GET", "/v1/nodes", nil},
		{"user", []string{Read, Read}, "GET", "/v1/nodes", nil},
		{"user", []string{"platform.admin"}, "GET", "/v1/nodes", nil},
		{"user", []string{Read}, "DELETE", "/v1/nodes", nil},
		{"user", []string{Read}, "GET", "/v1/nodes-else", nil},
		{"user", []string{Read}, "GET", "/v1/nodes#fragment", nil},
		{"user", []string{Read}, "GET", "/v1/nodes", make([]byte, bodyLimit+1)},
		{"user", []string{Read}, "GET", "/v1/monitoring/nodes-else", nil},
		{"user", []string{Read}, "POST", "/v1/monitoring/nodes", nil},
	} {
		if _, err := Sign(private, tc.subject, tc.permissions, tc.method, tc.uri, tc.body, now); err == nil {
			t.Fatalf("accepted invalid request %#v", tc)
		}
	}
	if _, err := Sign(private, "user", []string{Read}, "GET", "/v1/monitoring/nodes", nil, now); err != nil {
		t.Fatalf("rejected monitoring read: %v", err)
	}
	if _, err := Verify(public, strings.Repeat("x", tokenLimit+1), "GET", "/v1/nodes", nil, now); err == nil {
		t.Fatal("accepted oversized token")
	}
	if _, err := Sign(nil, "user", []string{Read}, "GET", "/v1/nodes", nil, now); err == nil {
		t.Fatal("accepted missing signing key")
	}
}
