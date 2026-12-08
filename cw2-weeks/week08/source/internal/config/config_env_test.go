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
