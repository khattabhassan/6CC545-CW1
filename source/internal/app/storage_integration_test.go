package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"example.edu/6cc545/cw1/internal/config"
	"example.edu/6cc545/cw1/internal/rpcfiles"
)

func getFiles(t *testing.T, httpAddr string) []map[string]any {
	t.Helper()
	r, err := http.Get("http://" + httpAddr + "/v1/files")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	var out []map[string]any
	if err := json.NewDecoder(r.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// Through the real HTTP route: one valid write and several invalid ones. Only
// the committed write produces file.added; rejected writes leave no file, no
// catalogue entry and no event. REST and gRPC list the same committed data.
func TestStorageRoutePublishesOnlyAfterCommit(t *testing.T) {
	dataDir := t.TempDir()
	c := config.Config{ID: "node-a", HTTP: freeAddr(t), GRPC: freeAddr(t), Timeout: time.Second, DataDir: dataDir, MaxFileBytes: 64}
	stop := startNode(t, c)
	defer stop()

	body := []byte("verified content\n")
	if code := uploadFile(t, c.HTTP, "good.txt", body, ""); code != http.StatusCreated {
		t.Fatalf("valid upload: %d", code)
	}
	rejects := []struct {
		name string
		body []byte
		sha  string
		want int
	}{
		{"bad.txt", []byte("abc"), strings.Repeat("0", 64), http.StatusUnprocessableEntity}, // digest mismatch
		{"big.bin", make([]byte, 65), "", http.StatusRequestEntityTooLarge},                 // over the limit
		{"CON.txt", []byte("x"), "", http.StatusBadRequest},                                 // unsafe name
		{"nodigest.txt", []byte("x"), "short", http.StatusBadRequest},                       // malformed digest
	}
	for _, r := range rejects {
		if code := uploadFile(t, c.HTTP, r.name, r.body, r.sha); code != r.want {
			t.Errorf("%s: got %d want %d", r.name, code, r.want)
		}
	}
	waitFor(t, "consumers", func() bool { return eventStats(t, c.HTTP).Counted == 1 })
	s := eventStats(t, c.HTTP)
	if s.Bus.Published != 1 || len(s.Recent) != 1 || !strings.Contains(s.Recent[0], "name=good.txt") {
		t.Fatalf("events: %+v", s)
	}
	files := getFiles(t, c.HTTP)
	if len(files) != 1 || files[0]["name"] != "good.txt" {
		t.Fatalf("catalogue: %v", files)
	}
	entries, _ := os.ReadDir(filepath.Join(dataDir, "files"))
	if len(entries) != 1 || entries[0].Name() != "good.txt" {
		t.Fatalf("storage dir: %v", entries)
	}
	// Download returns the exact bytes and digest.
	r, err := http.Get("http://" + c.HTTP + "/v1/files/good.txt")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(r.Body)
	r.Body.Close()
	sum := sha256.Sum256(body)
	if string(got) != string(body) || r.Header.Get("X-Content-SHA256") != hex.EncodeToString(sum[:]) {
		t.Fatalf("download mismatch %q %s", got, r.Header.Get("X-Content-SHA256"))
	}
	// gRPC ListFiles serves the same store.
	resp, err := rpcfiles.Fetch(context.Background(), c.GRPC, "node-b", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.GetFiles()) != 1 || resp.GetFiles()[0].GetName() != "good.txt" || resp.GetFiles()[0].GetSha256() != hex.EncodeToString(sum[:]) {
		t.Fatalf("gRPC catalogue differs: %v", resp.GetFiles())
	}
	// Missing file.
	if r, _ := http.Get("http://" + c.HTTP + "/v1/files/missing.txt"); r.StatusCode != http.StatusNotFound {
		t.Fatalf("missing: %d", r.StatusCode)
	}
}

// A failed replacement keeps the previous committed version.
func TestFailedReplacementKeepsOldVersionThroughRoute(t *testing.T) {
	c := config.Config{ID: "node-a", HTTP: freeAddr(t), Timeout: time.Second, DataDir: t.TempDir()}
	stop := startNode(t, c)
	defer stop()
	uploadFile(t, c.HTTP, "doc.txt", []byte("v1"), "")
	if code := uploadFile(t, c.HTTP, "doc.txt", []byte("v2-corrupt"), strings.Repeat("a", 64)); code != http.StatusUnprocessableEntity {
		t.Fatalf("got %d", code)
	}
	r, _ := http.Get("http://" + c.HTTP + "/v1/files/doc.txt")
	b, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if string(b) != "v1" {
		t.Fatalf("old version lost: %q", b)
	}
}
