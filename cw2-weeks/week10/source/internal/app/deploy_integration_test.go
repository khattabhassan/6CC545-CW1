package app

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"example.edu/6cc545/cw1/internal/config"
)

// Restart with the same data directory: committed files and the catalogue are
// recovered before /healthz answers.
func TestRestartRecoversCatalogue(t *testing.T) {
	dir := t.TempDir()
	c := config.Config{ID: "node-a", HTTP: freeAddr(t), Timeout: time.Second, DataDir: dir}
	stop := startNode(t, c)
	if code := uploadFile(t, c.HTTP, "persist.txt", []byte("survives restart"), ""); code != http.StatusCreated {
		t.Fatalf("upload %d", code)
	}
	stop()
	stop = startNode(t, c)
	defer stop()
	files := getFiles(t, c.HTTP)
	if len(files) != 1 || files[0]["name"] != "persist.txt" {
		t.Fatalf("after restart: %v", files)
	}
}

// A peer that starts late: the remote call fails fast with a bounded, clear
// transient error, then succeeds once the peer is up. No restart of A needed.
func TestPeerStartingLateRecovers(t *testing.T) {
	bGRPC := freeAddr(t)
	a := config.Config{ID: "node-a", HTTP: freeAddr(t), Timeout: 500 * time.Millisecond, PeerSeeds: []string{bGRPC}}
	// The seed host is 127.0.0.1, not a valid node ID, so register B explicitly.
	stopA := startNode(t, a)
	defer stopA()
	body := `{"id":"node-b","http_address":"127.0.0.1:1","grpc_address":"` + bGRPC + `","status":"unknown"}`
	if r, err := http.Post("http://"+a.HTTP+"/v1/peers", "application/json", strings.NewReader(body)); err != nil || r.StatusCode != 201 {
		t.Fatalf("register peer: %v %v", r, err)
	}
	remote := func() (int, map[string]any) {
		r, err := http.Get("http://" + a.HTTP + "/v1/remote-files?peer_id=node-b")
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		var m map[string]any
		json.NewDecoder(r.Body).Decode(&m)
		return r.StatusCode, m
	}
	start := time.Now()
	code, m := remote()
	if code != http.StatusServiceUnavailable && code != http.StatusGatewayTimeout {
		t.Fatalf("peer down: %d %v", code, m)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("failure was not bounded: %v", time.Since(start))
	}
	b := config.Config{ID: "node-b", HTTP: freeAddr(t), GRPC: bGRPC, Timeout: time.Second}
	stopB := startNode(t, b)
	defer stopB()
	waitFor(t, "peer recovery", func() bool { c, _ := remote(); return c == http.StatusOK })
	_, m = remote()
	if m["node_id"] != "node-b" {
		t.Fatalf("identity from RPC: %v", m)
	}
}
