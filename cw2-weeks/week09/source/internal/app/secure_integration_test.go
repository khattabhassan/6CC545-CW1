package app

// Week 9 integration tests: the real Run with SECURITY_MODE=required.
// Certificates and keys are generated per test into t.TempDir(); nothing
// secret is committed.

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	pb "example.edu/6cc545/cw1/api/files/v1"
	"example.edu/6cc545/cw1/internal/config"
	"example.edu/6cc545/cw1/internal/events"
	"example.edu/6cc545/cw1/internal/rpcfiles"
	"example.edu/6cc545/cw1/internal/security"
	jwt "github.com/golang-jwt/jwt/v5"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

type testPKI struct {
	dir    string
	caFile string
	jwtKey []byte
}

func (p testPKI) cert(id string) string { return filepath.Join(p.dir, id, "server.crt") }
func (p testPKI) key(id string) string  { return filepath.Join(p.dir, id, "server.key") }

func writePEMFile(t *testing.T, path, kind string, der []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
}

// newTestPKI creates a CA and certificates shaped like cmd/devcert's: DNS
// SANs {id, localhost}, IP 127.0.0.1, URI spiffe://cw2.local/<id>. A leaf
// named "nouri" has no URI identity.
func newTestPKI(t *testing.T, ids ...string) testPKI {
	t.Helper()
	dir := t.TempDir()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	now := time.Now()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	p := testPKI{dir: dir, caFile: filepath.Join(dir, "ca.crt")}
	writePEMFile(t, p.caFile, "CERTIFICATE", caDER)
	for i, id := range ids {
		k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		leaf := &x509.Certificate{SerialNumber: big.NewInt(int64(i + 2)), Subject: pkix.Name{CommonName: id}, DNSNames: []string{id, "localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}}
		if id != "nouri" {
			u, _ := url.Parse(security.PeerURIPrefix + id)
			leaf.URIs = []*url.URL{u}
		}
		der, err := x509.CreateCertificate(rand.Reader, leaf, caCert, &k.PublicKey, caKey)
		if err != nil {
			t.Fatal(err)
		}
		kb, _ := x509.MarshalECPrivateKey(k)
		writePEMFile(t, p.cert(id), "CERTIFICATE", der)
		writePEMFile(t, p.key(id), "EC PRIVATE KEY", kb)
	}
	p.jwtKey = make([]byte, 32)
	_, _ = rand.Read(p.jwtKey)
	if err := os.WriteFile(filepath.Join(dir, "jwt.key"), p.jwtKey, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func secureConfig(p testPKI, id string) config.Config {
	return config.Config{
		ID: id, HTTP: "127.0.0.1:0", Timeout: time.Second, SecurityMode: config.SecurityRequired,
		TLSCertFile: p.cert(id), TLSKeyFile: p.key(id), CAFile: p.caFile,
		JWTKeyFile: filepath.Join(p.dir, "jwt.key"), JWTIssuer: "cw2-lab", JWTAudience: "cw2-api",
	}
}

func token(t *testing.T, key []byte, role string, mutate func(jwt.MapClaims)) string {
	t.Helper()
	now := time.Now()
	c := jwt.MapClaims{"sub": "tester", "role": role, "iss": "cw2-lab", "aud": "cw2-api", "nbf": now.Add(-time.Second).Unix(), "exp": now.Add(time.Minute).Unix()}
	if mutate != nil {
		mutate(c)
	}
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, c).SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// apiClient trusts the lab CA and presents no client certificate.
func apiClient(t *testing.T, p testPKI) *http.Client {
	cfg, err := security.ClientTLSForAPI(p.caFile, "localhost")
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{TLSClientConfig: cfg}}
}

// peerClient presents id's certificate (mutual TLS).
func peerClient(t *testing.T, p testPKI, id, caFile string) *http.Client {
	cfg, err := security.ClientTLS(p.cert(id), p.key(id), caFile, "localhost")
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{TLSClientConfig: cfg}}
}

func do(t *testing.T, c *http.Client, method, u, bearer string, body []byte, hdr map[string]string) (int, http.Header, []byte) {
	t.Helper()
	req, _ := http.NewRequest(method, u, bytes.NewReader(body))
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	r, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, u, err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return r.StatusCode, r.Header, b
}

func sha(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func startSecure(t *testing.T, c config.Config, p testPKI) func() {
	t.Helper()
	return startNodeVia(t, c, apiClient(t, p), "https://"+c.HTTP+"/healthz")
}

// Startup fails closed on missing, inconsistent or weak material, and no
// listener is left open.
func TestSecureStartupFailsClosed(t *testing.T) {
	p := newTestPKI(t, "node-a", "node-b")
	short := filepath.Join(p.dir, "short.key")
	_ = os.WriteFile(short, []byte("too-short"), 0o600)
	cases := map[string]func(*config.Config){
		"missing CA":            func(c *config.Config) { c.CAFile = filepath.Join(p.dir, "absent.crt") },
		"short JWT key":         func(c *config.Config) { c.JWTKeyFile = short },
		"identity != NODE_ID":   func(c *config.Config) { c.TLSCertFile, c.TLSKeyFile = p.cert("node-b"), p.key("node-b") },
		"key does not match":    func(c *config.Config) { c.TLSKeyFile = p.key("node-b") },
		"plaintext TCP enabled": func(c *config.Config) { c.TCP = "127.0.0.1:0" },
		"no JWT key":            func(c *config.Config) { c.JWTKeyFile = "" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			c := secureConfig(p, "node-a")
			c.HTTP = freeAddr(t)
			mutate(&c)
			err := Run(context.Background(), c)
			if err == nil {
				t.Fatal("secure node started with bad configuration")
			}
			if ln, lerr := net.Listen("tcp", c.HTTP); lerr != nil {
				t.Fatalf("listener left open after failed start: %v", lerr)
			} else {
				ln.Close()
			}
		})
	}
}

func TestSecureAPIRolesAndTLS(t *testing.T) {
	p := newTestPKI(t, "node-a")
	c := secureConfig(p, "node-a")
	c.HTTP = freeAddr(t)
	stop := startSecure(t, c, p)
	defer stop()
	api := apiClient(t, p)
	base := "https://" + c.HTTP
	reader := token(t, p.jwtKey, "reader", nil)
	writer := token(t, p.jwtKey, "writer", nil)
	body := []byte("secure v1")
	put := map[string]string{"X-Content-SHA256": sha(body)}

	if code, _, _ := do(t, api, "GET", base+"/healthz", "", nil, nil); code != 200 {
		t.Fatalf("healthz must stay public: %d", code)
	}
	// Plain HTTP on the HTTPS port carries no application data.
	if r, err := http.Get("http://" + c.HTTP + "/v1/files"); err == nil {
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode != 400 || strings.Contains(string(b), "[") {
			t.Fatalf("plaintext request answered %d %q", r.StatusCode, b)
		}
	}
	code, h, _ := do(t, api, "GET", base+"/v1/files", "", nil, nil)
	if code != 401 || !strings.HasPrefix(h.Get("WWW-Authenticate"), "Bearer") {
		t.Fatalf("no token: %d %q", code, h.Get("WWW-Authenticate"))
	}
	if code, _, _ := do(t, api, "GET", base+"/v1/not-a-route", "", nil, nil); code != 401 {
		t.Fatalf("unknown route must also be protected: %d", code)
	}
	if code, _, _ := do(t, api, "PUT", base+"/v1/files/a.txt", reader, body, put); code != 403 {
		t.Fatalf("reader PUT: %d, want 403", code)
	}
	if code, _, _ := do(t, api, "PUT", base+"/v1/files/a.txt", writer, body, put); code != 201 {
		t.Fatalf("writer PUT: %d, want 201", code)
	}
	if code, _, b := do(t, api, "GET", base+"/v1/files/a.txt", reader, nil, nil); code != 200 || string(b) != "secure v1" {
		t.Fatalf("reader GET: %d %q", code, b)
	}
	bad := map[string]string{
		"expired":        token(t, p.jwtKey, "writer", func(m jwt.MapClaims) { m["exp"] = time.Now().Add(-time.Minute).Unix() }),
		"wrong audience": token(t, p.jwtKey, "writer", func(m jwt.MapClaims) { m["aud"] = "other" }),
		"wrong issuer":   token(t, p.jwtKey, "writer", func(m jwt.MapClaims) { m["iss"] = "other" }),
		"unknown role":   token(t, p.jwtKey, "admin", nil),
		"wrong key":      token(t, bytes.Repeat([]byte("k"), 32), "writer", nil),
		"no nbf":         token(t, p.jwtKey, "writer", func(m jwt.MapClaims) { delete(m, "nbf") }),
		"malformed":      "not.a.jwt",
	}
	for name, tok := range bad {
		if code, _, _ := do(t, api, "GET", base+"/v1/files", tok, nil, nil); code != 401 {
			t.Errorf("%s token: %d, want 401", name, code)
		}
	}
}

// Two secure nodes: an authorised upload on A notifies B over mutual TLS,
// and A's remote-files call reaches B over mTLS gRPC with identity checks.
func TestSecureTwoNodesEventsAndRemoteFiles(t *testing.T) {
	p := newTestPKI(t, "node-a", "node-b")
	a, b := secureConfig(p, "node-a"), secureConfig(p, "node-b")
	for _, c := range []*config.Config{&a, &b} {
		c.HTTP, c.GRPC, c.PeerHTTP = freeAddr(t), freeAddr(t), freeAddr(t)
	}
	a.EventPeers = []string{b.PeerHTTP}
	b.EventPeers = []string{a.PeerHTTP}
	stopB := startSecure(t, b, p)
	defer stopB()
	stopA := startSecure(t, a, p)
	defer stopA()
	api := apiClient(t, p)
	writer := token(t, p.jwtKey, "writer", nil)
	body := []byte("hello B")
	if code, _, _ := do(t, api, "PUT", "https://"+a.HTTP+"/v1/files/n.txt", writer, body, map[string]string{"X-Content-SHA256": sha(body)}); code != 201 {
		t.Fatalf("upload: %d", code)
	}
	waitFor(t, "B accepts the notification over mTLS", func() bool {
		_, _, raw := do(t, api, "GET", "https://"+b.HTTP+"/v1/events", writer, nil, nil)
		var s EventStats
		return json.Unmarshal(raw, &s) == nil && s.InboundAccepted == 1
	})

	// Remote metadata over mTLS gRPC. Loopback tests cannot use service names,
	// so register B by hand with its real gRPC address.
	_, _, _ = do(t, api, "GET", "https://"+a.HTTP+"/v1/status", writer, nil, nil)
	reg := map[string]string{"id": "node-b", "http_address": b.HTTP, "grpc_address": b.GRPC, "status": "unknown"}
	rb, _ := json.Marshal(reg)
	if code, _, out := do(t, api, "POST", "https://"+a.HTTP+"/v1/peers", writer, rb, map[string]string{"Content-Type": "application/json"}); code != 201 {
		t.Fatalf("register peer: %d %s", code, out)
	}
	code, _, out := do(t, api, "GET", "https://"+a.HTTP+"/v1/remote-files?peer_id=node-b", writer, nil, nil)
	if code != 200 || !strings.Contains(string(out), `"node_id":"node-b"`) {
		t.Fatalf("remote-files: %d %s", code, out)
	}
	// Register B's address under the wrong ID: the mTLS call must notice that
	// the certificate says node-b, not node-x.
	reg = map[string]string{"id": "node-x", "http_address": b.HTTP, "grpc_address": b.GRPC, "status": "unknown"}
	rb, _ = json.Marshal(reg)
	do(t, api, "POST", "https://"+a.HTTP+"/v1/peers", writer, rb, map[string]string{"Content-Type": "application/json"})
	if code, _, out := do(t, api, "GET", "https://"+a.HTTP+"/v1/remote-files?peer_id=node-x", writer, nil, nil); code != 502 || !strings.Contains(string(out), "peer_identity_rejected") {
		t.Fatalf("impersonated peer: %d %s", code, out)
	}
}

func TestPeerListenerRequiresMutualTLS(t *testing.T) {
	p := newTestPKI(t, "node-a", "node-b", "nouri")
	rogue := newTestPKI(t, "node-b") // same names, different CA
	c := secureConfig(p, "node-a")
	c.HTTP, c.PeerHTTP = freeAddr(t), freeAddr(t)
	stop := startSecure(t, c, p)
	defer stop()
	writer := token(t, p.jwtKey, "writer", nil)
	body := []byte("peer copy")
	do(t, apiClient(t, p), "PUT", "https://"+c.HTTP+"/v1/files/p.txt", writer, body, map[string]string{"X-Content-SHA256": sha(body)})
	peerURL := "https://" + c.PeerHTTP

	// No client certificate: the handshake itself fails (not a 401 page).
	if _, err := apiClient(t, p).Get(peerURL + "/v1/peer/files/p.txt"); err == nil {
		t.Fatal("peer listener accepted a client without a certificate")
	}
	// A certificate from another CA is refused, even with the right name.
	if _, err := peerClient(t, rogue, "node-b", p.caFile).Get(peerURL + "/v1/peer/files/p.txt"); err == nil {
		t.Fatal("peer listener accepted an untrusted CA")
	}
	// A JWT is not a substitute for a client certificate.
	req, _ := http.NewRequest("GET", peerURL+"/v1/peer/files/p.txt", nil)
	req.Header.Set("Authorization", "Bearer "+writer)
	if _, err := apiClient(t, p).Do(req); err == nil {
		t.Fatal("bearer token opened the peer listener")
	}
	// Trusted certificate without a node identity: TLS succeeds, request 401.
	if code, _, _ := do(t, peerClient(t, p, "nouri", p.caFile), "GET", peerURL+"/v1/peer/files/p.txt", "", nil, nil); code != 401 {
		t.Fatalf("certificate without URI identity: %d", code)
	}
	nodeB := peerClient(t, p, "node-b", p.caFile)
	code, h, got := do(t, nodeB, "GET", peerURL+"/v1/peer/files/p.txt", "", nil, nil)
	if code != 200 || string(got) != "peer copy" || h.Get("X-Content-SHA256") != sha(body) {
		t.Fatalf("enrolled peer fetch: %d %q", code, got)
	}
	if code, _, _ := do(t, nodeB, "PUT", peerURL+"/v1/peer/files/p.txt", "", body, nil); code != 405 {
		t.Fatalf("peer route must be read-only: %d", code)
	}
	// node-b may not inject an event claiming to come from node-c.
	m, _ := encodeForIPC("node-c", eventFor("node-c", "x.txt"))
	raw, _ := json.Marshal(m)
	if code, _, _ := do(t, nodeB, "POST", peerURL+"/v1/peer/events", "", raw, nil); code != 403 {
		t.Fatalf("spoofed origin: %d, want 403", code)
	}
	m, _ = encodeForIPC("node-b", eventFor("node-b", "x.txt"))
	raw, _ = json.Marshal(m)
	if code, _, _ := do(t, nodeB, "POST", peerURL+"/v1/peer/events", "", raw, nil); code != 202 {
		t.Fatalf("genuine peer event: %d, want 202", code)
	}
}

func TestSecureGRPCBindsRequesterToCertificate(t *testing.T) {
	p := newTestPKI(t, "node-a", "node-b")
	c := secureConfig(p, "node-a")
	c.HTTP, c.GRPC = freeAddr(t), freeAddr(t)
	stop := startSecure(t, c, p)
	defer stop()

	call := func(creds credentials.TransportCredentials, requester string) error {
		conn, err := grpc.NewClient("passthrough:///"+c.GRPC, grpc.WithTransportCredentials(creds))
		if err != nil {
			return err
		}
		defer conn.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, err = pb.NewFileServiceClient(conn).ListFiles(ctx, &pb.ListFilesRequest{RequesterId: requester})
		return err
	}
	bCfg, _ := security.ClientTLS(p.cert("node-b"), p.key("node-b"), p.caFile, "localhost")
	if err := call(credentials.NewTLS(bCfg), "node-b"); err != nil {
		t.Fatalf("node-b as itself: %v", err)
	}
	if err := call(credentials.NewTLS(bCfg), "node-c"); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("node-b claiming node-c: %v, want PermissionDenied", err)
	}
	if err := call(insecure.NewCredentials(), "node-b"); err == nil {
		t.Fatal("plaintext gRPC accepted in secure mode")
	}
	noCert, _ := security.ClientTLSForAPI(p.caFile, "localhost")
	if err := call(credentials.NewTLS(noCert), "node-b"); err == nil {
		t.Fatal("gRPC accepted a client without a certificate")
	}
	// Client side: dialling A while expecting node-b is refused after the
	// handshake, because A's certificate identity is node-a.
	_, err := rpcfiles.FetchSecure(context.Background(), c.GRPC, "node-b", "node-b", time.Second, bCfg)
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("wrong expected peer: %v", err)
	}
	var ue interface{ GRPCStatus() *status.Status }
	if !errors.As(err, &ue) {
		t.Fatalf("want a gRPC status error, got %T", err)
	}
}

func eventFor(origin, name string) events.Event {
	return events.Event{ID: origin + "-99", Kind: TopicFileAdded, Origin: origin, Name: name}
}
