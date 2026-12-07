// devtoken is a supplied local demonstration issuer, not a login service.
// With an EC private key (secrets/token-signing.key) it signs ES256 tokens,
// which nodes verify with the public key only. With a raw 32+ byte key
// (secrets/jwt.key) it signs HS256 tokens for the Week 9 teaching mode.
package main

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"flag"
	"fmt"
	"os"
	"time"

	jwt "github.com/golang-jwt/jwt/v5"
)

func main() {
	key := flag.String("key", "../secrets/token-signing.key", "ES256 private key (PEM) or HS256 random key file")
	role := flag.String("role", "reader", "reader or writer")
	sub := flag.String("sub", "student", "test subject")
	ttl := flag.Duration("ttl", 5*time.Minute, "1s..15m")
	iss := flag.String("iss", "cw2-lab", "issuer")
	aud := flag.String("aud", "cw2-api", "audience")
	flag.Parse()
	b, e := os.ReadFile(*key)
	if e != nil {
		fail(e)
	}
	if (*role != "reader" && *role != "writer") || *sub == "" || *iss == "" || *aud == "" || *ttl < time.Second || *ttl > 15*time.Minute {
		fail(fmt.Errorf("invalid claims or lifetime"))
	}
	now := time.Now()
	c := jwt.MapClaims{"sub": *sub, "role": *role, "iss": *iss, "aud": *aud, "iat": now.Unix(), "nbf": now.Add(-time.Second).Unix(), "exp": now.Add(*ttl).Unix()}
	var s string
	if bytes.HasPrefix(bytes.TrimSpace(b), []byte("-----BEGIN")) {
		blk, _ := pem.Decode(b)
		if blk == nil {
			fail(fmt.Errorf("bad PEM key"))
		}
		k, err := x509.ParseECPrivateKey(blk.Bytes)
		if err != nil {
			fail(fmt.Errorf("ES256 key: %w", err))
		}
		s, e = jwt.NewWithClaims(jwt.SigningMethodES256, c).SignedString(k)
	} else {
		if len(b) < 32 {
			fail(fmt.Errorf("invalid key"))
		}
		s, e = jwt.NewWithClaims(jwt.SigningMethodHS256, c).SignedString(b)
	}
	if e != nil {
		fail(e)
	}
	fmt.Println(s)
}
func fail(e error) { fmt.Fprintln(os.Stderr, e); os.Exit(1) }
