// Command peercheck attacks a running node's private mTLS peer listener with
// the requests an intruder on the peer network would try, and reports whether
// each one is refused. It is an evidence tool for the secure deployment
// (Weeks 9-10); it never sends a request that the node would accept, so it
// does not change the cluster's membership or files.
//
// Run it on the private bridge, for example:
//
//	docker run --rm --network cw2-secure_peers -v <root>:/w -w /w/source golang \
//	  go run ./cmd/peercheck -target https://node-b:9444 -expect node-b \
//	  -ca /w/secrets/ca.crt -ca-key /w/secrets/ca.key \
//	  -cert /w/secrets/node-a/server.crt -key /w/secrets/node-a/server.key -id node-a
//
// The node-a credentials stand for a stolen but genuine peer certificate.
// The CA key is used only to mint a certificate for a non-enrolled identity.
package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const uriPrefix = "spiffe://cw2.local/"

type check struct {
	name, expect string
	ok           bool
	observed     string
}

func main() {
	target := flag.String("target", "https://node-b:9444", "peer listener to test")
	expect := flag.String("expect", "node-b", "identity the server certificate must carry")
	caFile := flag.String("ca", "", "lab CA certificate (PEM)")
	caKeyFile := flag.String("ca-key", "", "lab CA key (PEM), only to mint a non-enrolled identity; optional")
	certFile := flag.String("cert", "", "a genuine enrolled peer certificate (PEM)")
	keyFile := flag.String("key", "", "its key (PEM)")
	id := flag.String("id", "node-a", "identity in -cert")
	flag.Parse()

	caPEM, err := os.ReadFile(*caFile)
	if err != nil {
		fail(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		fail(errors.New("no CA certificate in -ca"))
	}
	genuine, err := tls.LoadX509KeyPair(*certFile, *keyFile)
	if err != nil {
		fail(err)
	}
	host := strings.TrimPrefix(*target, "https://")
	if i := strings.LastIndex(host, ":"); i > 0 {
		host = host[:i]
	}
	var results []check
	add := func(c check) {
		results = append(results, c)
		mark := "PASS"
		if !c.ok {
			mark = "FAIL"
		}
		fmt.Printf("[%s] %s\n       expected: %s\n       observed: %s\n\n", mark, c.name, c.expect, c.observed)
	}

	// The tool itself checks who answers: a node must not be impersonated either.
	client := func(certs []tls.Certificate) *http.Client {
		cfg := &tls.Config{
			RootCAs: pool, ServerName: host, MinVersion: tls.VersionTLS12,
			VerifyConnection: func(cs tls.ConnectionState) error {
				if len(cs.PeerCertificates) == 0 {
					return errors.New("no server certificate")
				}
				for _, u := range cs.PeerCertificates[0].URIs {
					if u.String() == uriPrefix+*expect {
						return nil
					}
				}
				return fmt.Errorf("server is not %s", *expect)
			},
		}
		if len(certs) > 0 {
			// Always present the certificate, even one the server's CA list
			// does not name, so the SERVER has to reject a rogue certificate
			// (the Go client would otherwise quietly send none).
			c := certs[0]
			cfg.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return &c, nil }
		}
		return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: cfg}}
	}
	genuineClient := client([]tls.Certificate{genuine})

	// 0. Baseline: the genuine credentials do reach the listener.
	code, body, err := do(genuineClient, http.MethodGet, *target+"/v1/peer/catalog", nil)
	add(check{"baseline: genuine " + *id + " certificate reads the catalogue", "HTTP 200, server identity " + *expect,
		err == nil && code == 200, result(code, body, err)})

	// 1. No client certificate.
	code, body, err = do(client(nil), http.MethodGet, *target+"/v1/peer/catalog", nil)
	add(check{"no client certificate", "TLS handshake refused (or 401), no data",
		refused(code, err, 401), result(code, body, err)})

	// 2. A certificate for the same identity, issued by an attacker's own CA.
	rogue, err := mint(nil, nil, *id)
	if err != nil {
		fail(err)
	}
	code, body, err = do(client([]tls.Certificate{rogue}), http.MethodGet, *target+"/v1/peer/catalog", nil)
	add(check{"certificate for " + *id + " signed by a rogue CA (presented to the server)", "TLS handshake refused by the server, no data",
		refused(code, err, 401), result(code, body, err)})

	// 3. A real lab certificate for an identity that is not enrolled.
	if *caKeyFile != "" {
		caCert, caKey, err := loadCA(caPEM, *caKeyFile)
		if err != nil {
			fail(err)
		}
		outsider, err := mint(caCert, caKey, "node-x")
		if err != nil {
			fail(err)
		}
		code, body, err = do(client([]tls.Certificate{outsider}), http.MethodGet, *target+"/v1/peer/catalog", nil)
		add(check{"lab-CA certificate for non-enrolled node-x", "HTTP 403 peer_not_allowed",
			err == nil && code == 403, result(code, body, err)})
	}

	// 4. Replay: an announcement from the start of the run (incarnation 1, sequence 1).
	ann := func(claimID string, inc, seq uint64) []byte {
		b, _ := json.Marshal(map[string]any{"announcement": map[string]any{
			"id": claimID, "address": "https://" + claimID + ":9444", "incarnation": inc, "sequence": seq}})
		return b
	}
	code, body, err = do(genuineClient, http.MethodPost, *target+"/v1/peer/announce", ann(*id, 1, 1))
	add(check{"replayed old announcement from " + *id + " (incarnation 1, sequence 1)", "HTTP 409 (not newer than the stored watermark)",
		err == nil && code == 409, result(code, body, err)})

	// 5. Impersonation: genuine node-a certificate, announcement claims node-c.
	code, body, err = do(genuineClient, http.MethodPost, *target+"/v1/peer/announce", ann("node-c", 99, 99))
	add(check{"announcement claiming node-c sent with " + *id + "'s certificate", "HTTP 403 (claim does not match certificate)",
		err == nil && code == 403, result(code, body, err)})

	// 6. Forged event origin: the sender is node-a, the event claims node-c wrote a file.
	ev, _ := json.Marshal(map[string]string{"ID": "node-c-999", "Kind": "file.added", "Origin": "node-c", "Name": "forged.txt"})
	msg, _ := json.Marshal(map[string]any{"version": 1, "request_id": "ev0123456789abcdef", "node_id": *id, "text": "cw2-event " + string(ev)})
	code, body, err = do(genuineClient, http.MethodPost, *target+"/v1/peer/events", msg)
	add(check{"event with origin node-c sent with " + *id + "'s certificate", "HTTP 403 (origin must equal the certificate identity)",
		err == nil && code == 403, result(code, body, err)})

	// 7. Oversized and malformed announcements.
	big := append(ann(*id, 1, 1)[:0:0], []byte(`{"announcement":{"id":"`+*id+`","address":"`+strings.Repeat("a", 70<<10)+`"}}`)...)
	code, body, err = do(genuineClient, http.MethodPost, *target+"/v1/peer/announce", big)
	add(check{"70 KiB announcement (limit 64 KiB)", "HTTP 400 or 413, nothing stored",
		err == nil && (code == 400 || code == 413), result(code, body, err)})
	code, body, err = do(genuineClient, http.MethodPost, *target+"/v1/peer/announce", []byte(`{"announcement":{"id":"`+*id+`"},"admin":true}`))
	add(check{"announcement with an unknown field", "HTTP 400",
		err == nil && code == 400, result(code, body, err)})

	failed := 0
	for _, r := range results {
		if !r.ok {
			failed++
		}
	}
	fmt.Printf("%d checks, %d passed, %d failed\n", len(results), len(results)-failed, failed)
	if failed > 0 {
		os.Exit(1)
	}
}

func do(c *http.Client, method, u string, body []byte) (int, string, error) {
	req, err := http.NewRequest(method, u, bytes.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
	return resp.StatusCode, strings.TrimSpace(string(b)), nil
}

// refused: the connection failed in the TLS layer, or the node answered with the given code.
func refused(code int, err error, alt int) bool { return err != nil || code == alt }

func result(code int, body string, err error) string {
	if err != nil {
		return "connection refused: " + err.Error()
	}
	if len(body) > 160 {
		body = body[:160] + "..."
	}
	return fmt.Sprintf("HTTP %d %s", code, body)
}

// mint issues a client certificate with URI identity id. With a nil parent it
// creates its own (rogue) CA first.
func mint(parent *x509.Certificate, parentKey *ecdsa.PrivateKey, id string) (tls.Certificate, error) {
	if parent == nil {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return tls.Certificate{}, err
		}
		tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "rogue CA"},
			NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), IsCA: true,
			BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
		if err != nil {
			return tls.Certificate{}, err
		}
		if parent, err = x509.ParseCertificate(der); err != nil {
			return tls.Certificate{}, err
		}
		parentKey = k
	}
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	uri, _ := url.Parse(uriPrefix + id)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: id},
		DNSNames: []string{id}, URIs: []*url.URL{uri}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &k.PublicKey, parentKey)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}, nil
}

func loadCA(caPEM []byte, keyFile string) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	b, _ := pem.Decode(caPEM)
	if b == nil {
		return nil, nil, errors.New("bad CA PEM")
	}
	c, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		return nil, nil, err
	}
	kb, err := os.ReadFile(keyFile)
	if err != nil {
		return nil, nil, err
	}
	kp, _ := pem.Decode(kb)
	if kp == nil {
		return nil, nil, errors.New("bad CA key PEM")
	}
	if k, err := x509.ParseECPrivateKey(kp.Bytes); err == nil {
		return c, k, nil
	}
	any, err := x509.ParsePKCS8PrivateKey(kp.Bytes)
	if err != nil {
		return nil, nil, err
	}
	k, ok := any.(*ecdsa.PrivateKey)
	if !ok {
		return nil, nil, errors.New("CA key is not ECDSA")
	}
	return c, k, nil
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "peercheck:", err)
	os.Exit(2)
}
