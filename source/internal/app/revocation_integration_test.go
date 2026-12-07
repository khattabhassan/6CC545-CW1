package app

// ES256 client tokens (nodes hold no signing key) and live certificate
// revocation on the real node.

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	jwt "github.com/golang-jwt/jwt/v5"
)

func es256Issuer(t *testing.T, p testPKI) (*ecdsa.PrivateKey, string) {
	t.Helper()
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKIXPublicKey(&k.PublicKey)
	path := filepath.Join(p.dir, "token-signing.pub")
	writePEMFile(t, path, "PUBLIC KEY", der)
	return k, path
}

func es256(t *testing.T, k *ecdsa.PrivateKey, role string) string {
	t.Helper()
	now := time.Now()
	s, err := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{"sub": "tester", "role": role, "iss": "cw2-lab", "aud": "cw2-api",
		"nbf": now.Add(-time.Second).Unix(), "exp": now.Add(time.Minute).Unix()}).SignedString(k)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestES256NodeAcceptsOnlyIssuerTokens(t *testing.T) {
	p := newTestPKI(t, "node-a")
	issuer, pub := es256Issuer(t, p)
	c := secureConfig(p, "node-a")
	c.JWTKeyFile, c.JWTPublicKeyFile = "", pub
	c.HTTP = freeAddr(t)
	stop := startSecure(t, c, p)
	defer stop()
	api, body := apiClient(t, p), []byte("es256")
	hdr := map[string]string{"X-Content-SHA256": sha(body)}
	url := "https://" + c.HTTP + "/v1/files/e.txt"

	if code, _, _ := do(t, api, "PUT", url, es256(t, issuer, "writer"), body, hdr); code != 201 {
		t.Fatalf("issuer-signed writer token: %d", code)
	}
	if code, _, _ := do(t, api, "PUT", url, es256(t, issuer, "reader"), body, hdr); code != 403 {
		t.Fatalf("reader PUT: %d", code)
	}
	// A key the node does not hold, e.g. one a compromised node invented.
	forger, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if code, _, _ := do(t, api, "GET", url, es256(t, forger, "writer"), nil, nil); code != 401 {
		t.Fatalf("forged ES256 token: %d", code)
	}
	// An HS256 token is refused outright in ES256 mode.
	if code, _, _ := do(t, api, "GET", url, token(t, p.jwtKey, "writer", nil), nil, nil); code != 401 {
		t.Fatalf("HS256 token in ES256 mode: %d", code)
	}
}

func TestRevocationCutsOffPeerLive(t *testing.T) {
	p := newTestPKI(t, "node-a", "node-b") // serials: node-a 2, node-b 3
	revoked := filepath.Join(p.dir, "revoked.txt")
	if err := os.WriteFile(revoked, []byte("# none yet\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := secureConfig(p, "node-a")
	c.HTTP, c.PeerHTTP, c.RevocationFile = freeAddr(t), freeAddr(t), revoked
	stop := startSecure(t, c, p)
	defer stop()
	catalog := "https://" + c.PeerHTTP + "/v1/peer/files/none.txt"
	nodeB := peerClient(t, p, "node-b", p.caFile) // keeps its connection alive
	if code, _, _ := do(t, nodeB, "GET", catalog, "", nil, nil); code != 404 {
		t.Fatalf("enrolled peer before revocation: %d", code)
	}

	if err := os.WriteFile(revoked, []byte("serial=03\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(6 * time.Second)
	for {
		code, _, b := do(t, nodeB, "GET", catalog, "", nil, nil) // same keep-alive connection
		if code == 403 && strings.Contains(string(b), "certificate_revoked") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("revocation not applied within 6s: %d %s", code, b)
		}
		time.Sleep(200 * time.Millisecond)
	}
	// A new connection with the revoked certificate fails in the handshake.
	if _, err := peerClient(t, p, "node-b", p.caFile).Get(catalog); err == nil {
		t.Fatal("revoked certificate completed a new handshake")
	}
}

func TestRevokedOwnCertificateFailsStartup(t *testing.T) {
	p := newTestPKI(t, "node-a")
	revoked := filepath.Join(p.dir, "revoked.txt")
	_ = os.WriteFile(revoked, []byte("02\n"), 0o600)
	c := secureConfig(p, "node-a")
	c.RevocationFile = revoked
	if _, err := loadSecurity(c); err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("node started with its own certificate revoked: %v", err)
	}
	_ = os.WriteFile(revoked, []byte("zz\n"), 0o600)
	if _, err := loadSecurity(c); err == nil {
		t.Fatal("malformed revocation file accepted at startup")
	}
}
