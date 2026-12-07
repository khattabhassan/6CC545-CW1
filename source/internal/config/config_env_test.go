package config

import (
	"io"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

var containerEnv = map[string]string{
	"NODE_MODE": "container", "NODE_ID": "node-b", "HTTP_ADDR": "0.0.0.0:8080", "GRPC_ADDR": "0.0.0.0:9090",
	"HTTP_ADVERTISE": "http://node-b:8080", "GRPC_ADVERTISE": "node-b:9090", "DATA_DIR": "/data",
	"PEER_SEEDS": "node-a:9090, node-c:9090", "TCP_ADDR": "0.0.0.0:7000", "EVENT_PEERS": "node-a:7000",
}

func TestEnvironmentConfiguresContainerNode(t *testing.T) {
	c, err := ParseEnv(nil, io.Discard, env(containerEnv))
	if err != nil {
		t.Fatal(err)
	}
	if c.ID != "node-b" || c.HTTP != "0.0.0.0:8080" || c.DataDir != "/data" || c.Mode != ModeContainer ||
		len(c.PeerSeeds) != 2 || c.PeerSeeds[1] != "node-c:9090" || c.GRPCAdvertise != "node-b:9090" {
		t.Fatalf("%+v", c)
	}
}

func TestFlagOverridesEnvironment(t *testing.T) {
	c, err := ParseEnv([]string{"-id", "node-z", "-timeout", "3s"}, io.Discard, env(containerEnv))
	if err != nil {
		t.Fatal(err)
	}
	if c.ID != "node-z" || c.Timeout != 3*time.Second || c.HTTP != "0.0.0.0:8080" {
		t.Fatalf("precedence wrong: %+v", c)
	}
}

func TestDefaultsWithoutEnvironment(t *testing.T) {
	c, err := ParseEnv(nil, io.Discard, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.ID != "node-a" || c.HTTP != "127.0.0.1:8081" || c.Mode != ModeLocal {
		t.Fatalf("%+v", c)
	}
}

func TestInvalidOrMissingValues(t *testing.T) {
	cases := map[string]map[string]string{
		"local mode keeps loopback-only": {"HTTP_ADDR": "0.0.0.0:8080"},
		"unknown mode":                   {"NODE_MODE": "cloud"},
		"container needs DATA_DIR":       {"NODE_MODE": "container", "HTTP_ADDR": "0.0.0.0:8080"},
		"container gRPC needs advertise": {"NODE_MODE": "container", "HTTP_ADDR": "0.0.0.0:8080", "DATA_DIR": "/d", "GRPC_ADDR": "0.0.0.0:9090"},
		"advertise never 0.0.0.0":        {"NODE_MODE": "container", "HTTP_ADDR": "0.0.0.0:8080", "DATA_DIR": "/d", "GRPC_ADDR": "0.0.0.0:9090", "GRPC_ADVERTISE": "0.0.0.0:9090"},
		"seed must be service or https":  {"PEER_SEEDS": "8.8.8.8:9090"},
		"seed with path":                 {"PEER_SEEDS": "https://node-b:9444/x"},
		"bad timeout":                    {"NODE_TIMEOUT": "forever"},
		"bad size":                       {"MAX_FILE_BYTES": "-5"},
		"multi-label host":               {"NODE_MODE": "container", "HTTP_ADDR": "0.0.0.0:8080", "DATA_DIR": "/d", "EVENT_PEERS": "evil.example.com:7000"},
	}
	for name, e := range cases {
		if _, err := ParseEnv(nil, io.Discard, env(e)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestSeedForms(t *testing.T) {
	for _, s := range []string{"node-b:9090", "127.0.0.1:9090", "https://node-b:9444"} {
		if err := ValidSeed(s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	for _, s := range []string{"node-b", "http://node-b:9444", "https://u@node-b:9444", "Node_B:1"} {
		if ValidSeed(s) == nil {
			t.Errorf("%s accepted", s)
		}
	}
	if !strings.Contains(envNames["peer-seeds"], "PEER_SEEDS") {
		t.Fatal("env mapping")
	}
}

func TestSecurityModeFailsClosed(t *testing.T) {
	full := map[string]string{
		"SECURITY_MODE": "required", "TLS_CERT_FILE": "c.crt", "TLS_KEY_FILE": "c.key",
		"CA_FILE": "ca.crt", "JWT_KEY_FILE": "jwt.key",
	}
	env := func(m map[string]string, drop string, extra ...string) func(string) (string, bool) {
		return func(k string) (string, bool) {
			for i := 0; i+1 < len(extra); i += 2 {
				if extra[i] == k {
					return extra[i+1], true
				}
			}
			if k == drop {
				return "", false
			}
			v, ok := m[k]
			return v, ok
		}
	}
	if _, err := ParseEnv(nil, io.Discard, env(full, "")); err != nil {
		t.Fatalf("complete secure config rejected: %v", err)
	}
	for _, k := range []string{"TLS_CERT_FILE", "TLS_KEY_FILE", "CA_FILE", "JWT_KEY_FILE"} {
		if _, err := ParseEnv(nil, io.Discard, env(full, k)); err == nil || !strings.Contains(err.Error(), k) {
			t.Errorf("missing %s: %v", k, err)
		}
	}
	bad := [][]string{
		{"SECURITY_MODE", "maybe"},
		{"TCP_ADDR", "127.0.0.1:7000"},                // plaintext transport in secure mode
		{"UDP_ADDR", "127.0.0.1:7001"},                // plaintext transport in secure mode
		{"EVENT_PEERS", "127.0.0.1:9444"},             // no peer listener to send from
		{"HTTP_ADVERTISE", "http://localhost:8443"},   // secure mode advertises https only
		{"PEER_HTTP_ADVERTISE", "http://node-a:9444"}, // idem
	}
	for _, b := range bad {
		if _, err := ParseEnv(nil, io.Discard, env(full, "", b...)); err == nil {
			t.Errorf("%s=%s accepted in secure mode", b[0], b[1])
		}
	}
	// The peer listener never exists without mutual TLS.
	if _, err := ParseEnv(nil, io.Discard, env(map[string]string{"PEER_HTTP_ADDR": "127.0.0.1:9444"}, "")); err == nil {
		t.Error("peer listener accepted with SECURITY_MODE=off")
	}
}

func TestDemoSlowConsumerBounds(t *testing.T) {
	c, err := ParseEnv(nil, io.Discard, env(map[string]string{"DEMO_SLOW_CONSUMER": "2s"}))
	if err != nil || c.DemoSlowConsumer != 2*time.Second {
		t.Fatalf("2s: %v %v", c.DemoSlowConsumer, err)
	}
	if c, err := ParseEnv(nil, io.Discard, env(nil)); err != nil || c.DemoSlowConsumer != 0 {
		t.Fatalf("default must be off: %v %v", c.DemoSlowConsumer, err)
	}
	for _, bad := range []string{"6s", "-1s", "soon"} {
		if _, err := ParseEnv(nil, io.Discard, env(map[string]string{"DEMO_SLOW_CONSUMER": bad})); err == nil {
			t.Fatalf("%s accepted", bad)
		}
	}
}

func TestTokenKeyChoice(t *testing.T) {
	base := map[string]string{"SECURITY_MODE": "required", "TLS_CERT_FILE": "c.crt", "TLS_KEY_FILE": "c.key", "CA_FILE": "ca.crt"}
	with := func(kv ...string) map[string]string {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	c, err := ParseEnv(nil, io.Discard, env(with("JWT_PUBLIC_KEY_FILE", "jwt.pub", "REVOKED_FILE", "revoked.txt")))
	if err != nil || c.JWTPublicKeyFile != "jwt.pub" || c.RevocationFile != "revoked.txt" {
		t.Fatalf("ES256 config rejected: %v %+v", err, c)
	}
	if _, err := ParseEnv(nil, io.Discard, env(with("JWT_PUBLIC_KEY_FILE", "jwt.pub", "JWT_KEY_FILE", "jwt.key"))); err == nil {
		t.Fatal("both token keys accepted")
	}
	if _, err := ParseEnv(nil, io.Discard, env(with())); err == nil || !strings.Contains(err.Error(), "JWT_KEY_FILE") {
		t.Fatalf("no token key: %v", err)
	}
	if _, err := ParseEnv(nil, io.Discard, env(map[string]string{"REVOKED_FILE": "revoked.txt"})); err == nil {
		t.Fatal("revocation without security accepted")
	}
}
