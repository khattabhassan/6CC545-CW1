package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"example.edu/6cc545/cw1/internal/config"
)

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

// startNode runs app.Run in the background and waits until /healthz answers.
func startNode(t *testing.T, c config.Config) (stop func()) {
	t.Helper()
	return startNodeVia(t, c, http.DefaultClient, "http://"+c.HTTP+"/healthz")
}

// startNodeVia starts Run and polls healthURL with client until it answers.
func startNodeVia(t *testing.T, c config.Config, client *http.Client, healthURL string) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, c) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		select {
		case err := <-done:
			cancel()
			t.Fatalf("node %s exited during startup: %v", c.ID, err)
		default:
		}
		r, err := client.Get(healthURL)
		if err == nil {
			r.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("node %s did not start: %v", c.ID, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	return func() {
		// The shared client transport may hold a speculatively dialled
		// connection on which no request was ever sent. net/http's Shutdown
		// counts such StateNew connections as active for 5s (Go issue 22682),
		// which exceeds a 1s test Timeout. Closing them client-side is what a
		// well-behaved client does at the end of a session.
		http.DefaultClient.CloseIdleConnections()
		client.CloseIdleConnections()
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("node %s stopped with %v", c.ID, err)
			}
		case <-time.After(10 * time.Second):
			t.Errorf("node %s did not shut down within 10s", c.ID)
		}
	}
}

func eventStats(t *testing.T, httpAddr string) EventStats {
	t.Helper()
	r, err := http.Get("http://" + httpAddr + "/v1/events")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	var s EventStats
	if err := json.NewDecoder(r.Body).Decode(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// registerFile uploads content through the Week 7 route (PUT with the
// expected digest). Since Week 7, file.added follows this verified commit.
func registerFile(t *testing.T, httpAddr, name string) int {
	t.Helper()
	return uploadFile(t, httpAddr, name, []byte("content of "+name), "")
}

func uploadFile(t *testing.T, httpAddr, name string, body []byte, claimedSHA string) int {
	t.Helper()
	if claimedSHA == "" {
		sum := sha256.Sum256(body)
		claimedSHA = hex.EncodeToString(sum[:])
	}
	req, _ := http.NewRequest(http.MethodPut, "http://"+httpAddr+"/v1/files/"+name, bytes.NewReader(body))
	req.Header.Set("X-Content-SHA256", claimedSHA)
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	io.Copy(io.Discard, r.Body)
	return r.StatusCode
}

// The application handler (not a direct bus call) triggers both local
// consumers on A and an inbound notification on B over the real TCP transport.
func TestEventsTwoNodesThroughApplication(t *testing.T) {
	a := config.Config{ID: "node-a", HTTP: freeAddr(t), TCP: freeAddr(t), Timeout: time.Second}
	b := config.Config{ID: "node-b", HTTP: freeAddr(t), TCP: freeAddr(t), Timeout: time.Second}
	a.EventPeers = []string{b.TCP}
	b.EventPeers = []string{a.TCP} // B forwards too: proves no rebroadcast loop
	stopB := startNode(t, b)
	defer stopB()
	stopA := startNode(t, a)
	defer stopA()

	if code := registerFile(t, a.HTTP, "report.txt"); code != http.StatusCreated {
		t.Fatalf("register: %d", code)
	}
	waitFor(t, "B to receive the notification", func() bool { return eventStats(t, b.HTTP).InboundAccepted == 1 })
	waitFor(t, "A's two consumers", func() bool {
		s := eventStats(t, a.HTTP)
		return s.Counted == 1 && len(s.Recent) == 1 && s.ForwardSent == 1
	})
	sa := eventStats(t, a.HTTP)
	if !strings.Contains(sa.Recent[0], "source=local kind=file.added") || !strings.Contains(sa.Recent[0], "name=report.txt") {
		t.Fatalf("logger consumer line: %q", sa.Recent[0])
	}
	sb := eventStats(t, b.HTTP)
	if len(sb.Recent) != 1 || !strings.Contains(sb.Recent[0], "source=peer kind=peer.file.added id=node-a-1 origin=node-a") {
		t.Fatalf("B log: %v", sb.Recent)
	}
	// B must not have re-broadcast A's event back to A (no loop): its own
	// counter and forwarder saw nothing.
	if sb.Counted != 0 || sb.ForwardSent != 0 || eventStats(t, a.HTTP).InboundAccepted != 0 {
		t.Fatalf("rebroadcast detected: B=%+v", sb)
	}
	// A rejected upload (digest mismatch) publishes nothing.
	if code := uploadFile(t, a.HTTP, "report.txt", []byte("tampered"), strings.Repeat("0", 64)); code != http.StatusUnprocessableEntity {
		t.Fatalf("bad digest: %d", code)
	}
	if eventStats(t, a.HTTP).Bus.Published != 1 {
		t.Fatal("rejected upload published an event")
	}
}

// A peer that is down: the forwarder retries a bounded number of times, then
// drops and counts the event. The local write and local consumers succeed.
func TestEventForwardToStoppedPeerIsBoundedDrop(t *testing.T) {
	dead := freeAddr(t) // nothing listens here
	a := config.Config{ID: "node-a", HTTP: freeAddr(t), Timeout: 500 * time.Millisecond, EventPeers: []string{dead}}
	stop := startNode(t, a)
	defer stop()
	start := time.Now()
	if code := registerFile(t, a.HTTP, "x.txt"); code != http.StatusCreated {
		t.Fatalf("register: %d", code)
	}
	waitFor(t, "forward drop", func() bool { return eventStats(t, a.HTTP).ForwardDropped == 1 })
	if took := time.Since(start); took > 8*time.Second {
		t.Fatalf("drop took %v; policy bound is about 6.3s", took)
	}
	s := eventStats(t, a.HTTP)
	if s.Counted != 1 || s.ForwardSent != 0 {
		t.Fatalf("stats %+v", s)
	}
}
