package security

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	jwt "github.com/golang-jwt/jwt/v5"
)

func es256Token(t *testing.T, k *ecdsa.PrivateKey, role string, mod func(jwt.MapClaims)) string {
	t.Helper()
	now := time.Now()
	c := jwt.MapClaims{"sub": "s", "role": role, "iss": "cw2-lab", "aud": "cw2-api",
		"nbf": now.Add(-time.Second).Unix(), "exp": now.Add(time.Minute).Unix()}
	if mod != nil {
		mod(c)
	}
	s, err := jwt.NewWithClaims(jwt.SigningMethodES256, c).SignedString(k)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestES256ValidatorNeedsNoSecret(t *testing.T) {
	issuer, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKIXPublicKey(&issuer.PublicKey)
	pub, err := ParseES256PublicKey(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	if err != nil {
		t.Fatal(err)
	}
	v := TokenValidator{PublicKey: pub, Issuer: "cw2-lab", Audience: "cw2-api"}

	if _, err := v.Validate(es256Token(t, issuer, RoleWriter, nil), RoleWriter); err != nil {
		t.Fatalf("valid ES256 writer: %v", err)
	}
	if _, err := v.Validate(es256Token(t, issuer, RoleReader, nil), RoleWriter); !errors.Is(err, ErrForbidden) {
		t.Fatalf("reader as writer: %v", err)
	}
	// A token signed by any other key (for example one a compromised node
	// made up) is rejected: nodes hold no signing key.
	if _, err := v.Validate(es256Token(t, other, RoleWriter, nil), RoleWriter); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("foreign signer: %v", err)
	}
	// Algorithm confusion: an HS256 token keyed with the PUBLIC key bytes.
	hs, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"sub": "s", "role": "writer", "iss": "cw2-lab", "aud": "cw2-api",
		"nbf": time.Now().Unix() - 1, "exp": time.Now().Unix() + 60}).SignedString(der)
	if _, err := v.Validate(hs, RoleWriter); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("HS256 accepted by ES256 validator: %v", err)
	}
	// Expired and wrong audience are still checked.
	if _, err := v.Validate(es256Token(t, issuer, RoleWriter, func(c jwt.MapClaims) { c["exp"] = time.Now().Unix() - 5 }), RoleReader); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("expired: %v", err)
	}
	if _, err := v.Validate(es256Token(t, issuer, RoleWriter, func(c jwt.MapClaims) { c["aud"] = "other" }), RoleReader); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("audience: %v", err)
	}
	// Only P-256 public keys are accepted.
	if _, err := ParseES256PublicKey([]byte("not pem")); err == nil {
		t.Fatal("garbage accepted")
	}
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	d384, _ := x509.MarshalPKIXPublicKey(&p384.PublicKey)
	if _, err := ParseES256PublicKey(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: d384})); err == nil {
		t.Fatal("P-384 accepted for ES256")
	}
}

func TestRevocationListLoadCheckReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "revoked.txt")
	if err := os.WriteFile(path, []byte("# comment\nserial=0A1B\n\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := LoadRevocationList(path)
	if err != nil || r.Len() != 1 {
		t.Fatalf("load: %v len=%d", err, r.Len())
	}
	revoked := &x509.Certificate{SerialNumber: big.NewInt(0x0a1b)}
	fine := &x509.Certificate{SerialNumber: big.NewInt(0x0a1c)}
	if !errors.Is(r.Check(revoked), ErrRevoked) || r.Check(fine) != nil {
		t.Fatal("check")
	}
	// A change is picked up; a malformed file keeps the previous list.
	_ = os.WriteFile(path, []byte("0a1b\n0a1c\n"), 0o600)
	if changed, err := r.reload(); err != nil || !changed || !errors.Is(r.Check(fine), ErrRevoked) {
		t.Fatalf("reload: %v %v", changed, err)
	}
	_ = os.WriteFile(path, []byte("not-hex!\n"), 0o600)
	if _, err := r.reload(); err == nil || !errors.Is(r.Check(fine), ErrRevoked) {
		t.Fatal("malformed file un-revoked a certificate")
	}
	// Startup fails closed on a missing or malformed file; empty path = off.
	if _, err := LoadRevocationList(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("missing file accepted")
	}
	if off, err := LoadRevocationList(""); err != nil || off.Check(revoked) != nil {
		t.Fatal("empty path must revoke nothing")
	}
}
