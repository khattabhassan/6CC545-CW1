package app

// Week 10 integration tests: real secure nodes (membership, transfer,
// conflicts, restart) and the reconciler against controlled fake peers
// (bad integrity, equivocation, racing writes, cancellation).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"example.edu/6cc545/cw1/internal/config"
	"example.edu/6cc545/cw1/internal/membership"
	"example.edu/6cc545/cw1/internal/security"
	"example.edu/6cc545/cw1/internal/storage"
	"example.edu/6cc545/cw1/internal/syncstate"
)

func w10Config(t *testing.T, p testPKI, id, dataDir string) config.Config {
	c := secureConfig(p, id)
	c.HTTP, c.GRPC, c.PeerHTTP = freeAddr(t), freeAddr(t), freeAddr(t)
	c.DataDir = dataDir
	c.GossipInterval, c.PeerTTL, c.SyncInterval = 100*time.Millisecond, 600*time.Millisecond, 200*time.Millisecond
	return c
}

func getJSON(t *testing.T, client *http.Client, u, tok string, v any) {
	t.Helper()
	code, _, b := do(t, client, "GET", u, tok, nil, nil)
	if code != 200 {
		t.Fatalf("GET %s: %d %s", u, code, b)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("GET %s: %v", u, err)
	}
}

type membershipDoc struct {
	Self struct {
		Incarnation uint64 `json:"incarnation"`
	} `json:"self"`
	Live []struct {
		ID string `json:"id"`
	} `json:"live"`
}

func liveIDs(t *testing.T, api *http.Client, c config.Config, tok string) []string {
	var m membershipDoc
	getJSON(t, api, "https://"+c.HTTP+"/v1/membership", tok, &m)
	var ids []string
	for _, l := range m.Live {
		ids = append(ids, l.ID)
	}
	sort.Strings(ids)
	return ids
}

type syncDoc struct {
	Catalog     []syncstate.Versioned `json:"catalog"`
	Quarantined map[string]string     `json:"quarantined"`
}

func entry(t *testing.T, api *http.Client, c config.Config, tok, name string) (syncstate.Versioned, bool) {
	var d syncDoc
	getJSON(t, api, "https://"+c.HTTP+"/v1/sync", tok, &d)
	for _, v := range d.Catalog {
		if v.Name == name {
			return v, true
		}
	}
	return syncstate.Versioned{}, false
}

func waitUntil(t *testing.T, what string, d time.Duration, f func() bool) {
	t.Helper()
	end := time.Now().Add(d)
	for !f() {
		if time.Now().After(end) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Three nodes on a seed ring discover each other, a write on A reaches B and
// C with the same digest, and concurrent writes to one name converge to the
// same (version, writer) everywhere, stable over later rounds.
func TestThreeNodesMembershipTransferAndConflict(t *testing.T) {
	p := newTestPKI(t, "node-a", "node-b", "node-c")
	a := w10Config(t, p, "node-a", t.TempDir())
	b := w10Config(t, p, "node-b", t.TempDir())
	c := w10Config(t, p, "node-c", t.TempDir())
	a.PeerSeeds = []string{"https://" + b.PeerHTTP}
	b.PeerSeeds = []string{"https://" + c.PeerHTTP}
	c.PeerSeeds = []string{"https://" + a.PeerHTTP}
	nodes := []config.Config{a, b, c}
	for _, n := range nodes {
		defer startSecure(t, n, p)()
	}
	api := apiClient(t, p)
	r := token(t, p.jwtKey, "reader", nil)
	w := token(t, p.jwtKey, "writer", nil)

	waitUntil(t, "full membership on every node", 10*time.Second, func() bool {
		for _, n := range nodes {
			if len(liveIDs(t, api, n, r)) != 2 {
				return false
			}
		}
		return true
	})
	if got := liveIDs(t, api, a, r); strings.Join(got, ",") != "node-b,node-c" {
		t.Fatalf("A sees %v (C was only a third-party candidate at first)", got)
	}

	body := []byte("from A")
	if code, _, _ := do(t, api, "PUT", "https://"+a.HTTP+"/v1/files/doc.txt", w, body, map[string]string{"X-Content-SHA256": sha(body)}); code != 201 {
		t.Fatal("upload on A failed")
	}
	for _, n := range []config.Config{b, c} {
		n := n
		waitUntil(t, n.ID+" receives doc.txt", 10*time.Second, func() bool {
			code, h, got := do(t, api, "GET", "https://"+n.HTTP+"/v1/files/doc.txt", r, nil, nil)
			return code == 200 && string(got) == "from A" && h.Get("X-Content-SHA256") == sha(body)
		})
	}

	// Concurrent writers of one name on B and C.
	var wg sync.WaitGroup
	for _, n := range []config.Config{b, c} {
		wg.Add(1)
		go func(n config.Config) {
			defer wg.Done()
			x := []byte("written on " + n.ID)
			do(t, api, "PUT", "https://"+n.HTTP+"/v1/files/race.txt", w, x, map[string]string{"X-Content-SHA256": sha(x)})
		}(n)
	}
	wg.Wait()
	var winner syncstate.Versioned
	waitUntil(t, "all nodes agree on race.txt", 10*time.Second, func() bool {
		var seen []syncstate.Versioned
		for _, n := range nodes {
			v, ok := entry(t, api, n, r, "race.txt")
			if !ok {
				return false
			}
			seen = append(seen, v)
		}
		for _, v := range seen[1:] {
			if v.Version != seen[0].Version || v.WriterID != seen[0].WriterID || v.SHA256 != seen[0].SHA256 {
				return false
			}
		}
		winner = seen[0]
		return true
	})
	if want := sha([]byte("written on " + winner.WriterID)); winner.SHA256 != want {
		t.Fatalf("winner metadata %+v does not match its writer's content", winner)
	}
	time.Sleep(600 * time.Millisecond) // several more anti-entropy rounds
	for _, n := range nodes {
		if v, _ := entry(t, api, n, r, "race.txt"); v.Version != winner.Version || v.WriterID != winner.WriterID {
			t.Fatalf("%s changed its decision to %+v", n.ID, v)
		}
		_, _, got := do(t, api, "GET", "https://"+n.HTTP+"/v1/files/race.txt", r, nil, nil)
		if string(got) != "written on "+winner.WriterID {
			t.Fatalf("%s serves %q, metadata says writer %s", n.ID, got, winner.WriterID)
		}
	}
}

// Announcements: identity bound to the certificate, replay rejected, bounded
// input, allow-list, and watermarks + incarnation durable across a restart.
func TestAnnounceReplayIdentityAndRestart(t *testing.T) {
	p := newTestPKI(t, "node-a", "node-b", "node-c")
	dir := t.TempDir()
	a := w10Config(t, p, "node-a", dir)
	a.AllowedPeers = []string{"node-a", "node-b"}
	stop := startSecure(t, a, p)
	asB := peerClient(t, p, "node-b", p.caFile)
	asC := peerClient(t, p, "node-c", p.caFile)
	announce := func(cl *http.Client, body string) int {
		code, _, _ := do(t, cl, "POST", "https://"+a.PeerHTTP+"/v1/peer/announce", "", []byte(body), nil)
		return code
	}
	ann := func(id string, inc, seq int) string {
		return fmt.Sprintf(`{"announcement":{"id":%q,"address":"https://127.0.0.1:1","incarnation":%d,"sequence":%d}}`, id, inc, seq)
	}
	if code := announce(asB, ann("node-b", 5, 10)); code != 200 {
		t.Fatalf("fresh announcement: %d", code)
	}
	for name, tc := range map[string]struct {
		cl   *http.Client
		body string
		want int
	}{
		"exact replay":           {asB, ann("node-b", 5, 10), 409},
		"older sequence":         {asB, ann("node-b", 5, 9), 409},
		"older incarnation":      {asB, ann("node-b", 4, 99), 409},
		"claims another node":    {asB, ann("node-a", 9, 9), 403},
		"not on allow-list":      {asC, ann("node-c", 1, 1), 403},
		"zero sequence":          {asB, ann("node-b", 6, 0), 400},
		"http address":           {asB, `{"announcement":{"id":"node-b","address":"http://x:1","incarnation":6,"sequence":1}}`, 400},
		"unknown field":          {asB, `{"announcement":{"id":"node-b","address":"https://x:1","incarnation":6,"sequence":1},"admin":true}`, 400},
		"too many candidates":    {asB, `{"announcement":{"id":"node-b","address":"https://x:1","incarnation":6,"sequence":1},"candidates":[` + strings.TrimSuffix(strings.Repeat(`"https://x:1",`, 33), ",") + `]}`, 400},
		"oversize (over 64 KiB)": {asB, `{"announcement":{"id":"node-b","address":"https://x:1","incarnation":6,"sequence":1},"candidates":["` + strings.Repeat("a", 70000) + `"]}`, 400},
	} {
		if code := announce(tc.cl, tc.body); code != tc.want {
			t.Errorf("%s: %d, want %d", name, code, tc.want)
		}
	}
	api := apiClient(t, p)
	r := token(t, p.jwtKey, "reader", nil)
	var before membershipDoc
	getJSON(t, api, "https://"+a.HTTP+"/v1/membership", r, &before)
	stop()

	// Restart on the same data directory: higher incarnation; the old
	// announcement is still a replay although node-b has long expired.
	a.HTTP, a.GRPC, a.PeerHTTP = freeAddr(t), freeAddr(t), freeAddr(t)
	defer startSecure(t, a, p)()
	var after membershipDoc
	getJSON(t, api, "https://"+a.HTTP+"/v1/membership", r, &after)
	if after.Self.Incarnation != before.Self.Incarnation+1 {
		t.Fatalf("incarnation %d -> %d", before.Self.Incarnation, after.Self.Incarnation)
	}
	if len(after.Live) != 0 {
		t.Fatalf("restored watermarks must not make anyone live: %+v", after.Live)
	}
	if code := announce(asB, ann("node-b", 5, 10)); code != 409 {
		t.Fatalf("captured announcement after restart: %d, want 409", code)
	}
	if code := announce(asB, ann("node-b", 6, 1)); code != 200 {
		t.Fatalf("node-b's next incarnation: %d", code)
	}
}

func TestDurableStateFailsClosed(t *testing.T) {
	p := newTestPKI(t, "node-a")
	dir := t.TempDir()
	a := w10Config(t, p, "node-a", dir)
	startSecure(t, a, p)()
	idFile := filepath.Join(dir, "state", "identity.json")
	for name, damage := range map[string]func(){
		"corrupt identity": func() { _ = os.WriteFile(idFile, []byte("{not json"), 0o600) },
		"missing identity": func() { _ = os.Remove(idFile) },
		"other node's dir": func() { _ = os.WriteFile(idFile, []byte(`{"node_id":"node-z","incarnation":3}`), 0o600) },
		"corrupt catalogue": func() {
			_ = os.WriteFile(idFile, []byte(`{"node_id":"node-a","incarnation":3}`), 0o600)
			_ = os.WriteFile(filepath.Join(dir, "state", "catalog.json"), []byte(`{"entries":[{"name":"../x"}]}`), 0o600)
		},
	} {
		damage()
		a.HTTP, a.GRPC, a.PeerHTTP = freeAddr(t), freeAddr(t), freeAddr(t)
		if err := Run(context.Background(), a); err == nil {
			t.Errorf("%s: node started", name)
		} else {
			t.Logf("%s: refused: %v", name, err)
		}
	}
}

// ---- reconciler against controlled fake peers ----

type fakePeer struct {
	srv     *httptest.Server
	catalog []syncstate.Versioned
	files   map[string][]byte
	stall   chan struct{} // when non-nil, file responses block until closed
}

func newFakePeer(t *testing.T, p testPKI, id string) *fakePeer {
	f := &fakePeer{files: map[string][]byte{}}
	cfg, err := security.ServerTLS(p.cert(id), p.key(id), p.caFile, true)
	if err != nil {
		t.Fatal(err)
	}
	f.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/peer/catalog":
			_ = json.NewEncoder(w).Encode(f.catalog)
		case strings.HasPrefix(r.URL.Path, "/v1/peer/files/"):
			if f.stall != nil {
				w.Header().Set("Content-Length", "1000")
				w.WriteHeader(200)
				w.(http.Flusher).Flush()
				select {
				case <-f.stall:
				case <-r.Context().Done():
				}
				return
			}
			_, _ = w.Write(f.files[strings.TrimPrefix(r.URL.Path, "/v1/peer/files/")])
		default:
			http.NotFound(w, r)
		}
	}))
	f.srv.TLS = cfg
	f.srv.StartTLS()
	t.Cleanup(f.srv.Close)
	return f
}

type syncRig struct {
	s     *syncer
	store *storage.Store
	book  *versionBook
	peer  membership.Peer
}

func newSyncRig(t *testing.T, p testPKI, fake *fakePeer, peerID string) *syncRig {
	c := secureConfig(p, "node-a")
	c.Timeout = 500 * time.Millisecond
	k, err := loadSecurity(c)
	if err != nil {
		t.Fatal(err)
	}
	store, err := storage.New(t.TempDir(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	book, err := newVersionBook("node-a", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hub, err := newEventHub(context.Background(), "node-a", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hub.Stop)
	table, _ := membership.New(8, time.Minute)
	a := membership.Announcement{ID: peerID, Address: fake.srv.URL, Incarnation: 1, Sequence: 1}
	if err := table.Accept(a, peerID, time.Now()); err != nil {
		t.Fatal(err)
	}
	s := newSyncer(c, k, book, store, table, hub)
	t.Cleanup(s.closeClients)
	peer, _ := table.Get(peerID)
	return &syncRig{s: s, store: store, book: book, peer: peer}
}

func (r *syncRig) localWrite(t *testing.T, name string, body []byte) syncstate.Versioned {
	t.Helper()
	vs := versionedStore{Store: r.store, book: r.book}
	if _, err := vs.Put(context.Background(), name, bytes.NewReader(body), int64(len(body)), sha(body)); err != nil {
		t.Fatal(err)
	}
	v, _ := r.book.Get(name)
	return v
}

func (r *syncRig) content(t *testing.T, name string) string {
	rc, _, err := r.store.Open(name)
	if err != nil {
		return "<" + err.Error() + ">"
	}
	defer rc.Close()
	var b bytes.Buffer
	_, _ = b.ReadFrom(rc)
	return b.String()
}

func rec(name string, body []byte, ver uint64, writer string) syncstate.Versioned {
	return syncstate.Versioned{Metadata: storage.Metadata{Name: name, Size: int64(len(body)), SHA256: sha(body)}, Version: ver, WriterID: writer}
}

func TestSyncRejectsCorruptTransferAndKeepsOldVersion(t *testing.T) {
	p := newTestPKI(t, "node-a", "node-b")
	fake := newFakePeer(t, p, "node-b")
	rig := newSyncRig(t, p, fake, "node-b")
	old := rig.localWrite(t, "f.txt", []byte("old local"))
	claimed := []byte("the bytes the catalogue promises")
	fake.catalog = []syncstate.Versioned{rec("f.txt", claimed, 9, "node-b")}
	fake.files["f.txt"] = bytes.Repeat([]byte("X"), len(claimed)) // same size, wrong digest
	if err := rig.s.reconcilePeer(context.Background(), rig.peer); !errors.Is(err, storage.ErrIntegrity) {
		t.Fatalf("want integrity failure, got %v", err)
	}
	if got := rig.content(t, "f.txt"); got != "old local" {
		t.Fatalf("content replaced: %q", got)
	}
	if v, _ := rig.book.Get("f.txt"); v != old {
		t.Fatalf("version replaced before bytes existed: %+v", v)
	}
	fake.files["f.txt"] = claimed // the peer fixes its data: next round succeeds
	if err := rig.s.reconcilePeer(context.Background(), rig.peer); err != nil {
		t.Fatal(err)
	}
	if v, _ := rig.book.Get("f.txt"); v.Version != 9 || v.WriterID != "node-b" || rig.content(t, "f.txt") != string(claimed) {
		t.Fatalf("after repair: %+v %q", v, rig.content(t, "f.txt"))
	}
}

func TestSyncQuarantinesEquivocation(t *testing.T) {
	p := newTestPKI(t, "node-a", "node-b")
	fake := newFakePeer(t, p, "node-b")
	rig := newSyncRig(t, p, fake, "node-b")
	mine := rig.localWrite(t, "e.txt", []byte("version 1 by node-a"))
	other := []byte("node-b claims node-a wrote this")
	fake.catalog = []syncstate.Versioned{rec("e.txt", other, mine.Version, "node-a"), rec("ok.txt", []byte("fine"), 1, "node-b")}
	fake.files["e.txt"], fake.files["ok.txt"] = other, []byte("fine")
	_ = rig.s.reconcilePeer(context.Background(), rig.peer)
	if _, q := rig.book.Quarantined()["e.txt"]; !q {
		t.Fatal("equivocating name not quarantined")
	}
	if rig.content(t, "e.txt") != "version 1 by node-a" {
		t.Fatal("equivocating record changed content")
	}
	if rig.content(t, "ok.txt") != "fine" {
		t.Fatal("one bad name must not stall the others")
	}
}

// A local write that wins the per-name lock first makes the remote proposal
// stale; two remote proposals applied in reverse order keep the higher one.
func TestSyncRacesLocalWriteAndReverseOrder(t *testing.T) {
	p := newTestPKI(t, "node-a", "node-b")
	fake := newFakePeer(t, p, "node-b")
	rig := newSyncRig(t, p, fake, "node-b")
	remote := []byte("remote v1")
	fake.files["r.txt"] = remote
	// As in reconcilePeer, the remote record was observed when planned, so a
	// later local write gets a higher version (v2 by node-a beats v1 by node-b;
	// a local v1 would rightly LOSE to node-b's v1 under the writer tie-break).
	rig.book.observe(rec("r.txt", remote, 1, "node-b"))
	unlock, _ := rig.book.lock(context.Background(), "r.txt")
	done := make(chan error, 1)
	go func() { done <- rig.s.apply(context.Background(), rig.peer, rec("r.txt", remote, 1, "node-b")) }()
	time.Sleep(100 * time.Millisecond) // apply is now waiting for ownership
	// Local write while holding the same ownership (what versionedStore does).
	local := []byte("local write")
	if _, err := rig.store.Put(context.Background(), "r.txt", bytes.NewReader(local), int64(len(local)), sha(local)); err != nil {
		t.Fatal(err)
	}
	lv, _ := rig.book.nextLocal(storage.Metadata{Name: "r.txt", Size: int64(len(local)), SHA256: sha(local)})
	_ = rig.book.commit(lv)
	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if rig.content(t, "r.txt") != "local write" || rig.s.stats.Stale.Load() != 1 {
		t.Fatalf("stale remote proposal was applied: %q stale=%d", rig.content(t, "r.txt"), rig.s.stats.Stale.Load())
	}

	v3, v2 := []byte("v3"), []byte("v2!")
	fake.files["o.txt"] = v3
	if err := rig.s.apply(context.Background(), rig.peer, rec("o.txt", v3, 3, "node-b")); err != nil {
		t.Fatal(err)
	}
	fake.files["o.txt"] = v2
	_ = rig.s.apply(context.Background(), rig.peer, rec("o.txt", v2, 2, "node-b"))
	if v, _ := rig.book.Get("o.txt"); v.Version != 3 || rig.content(t, "o.txt") != "v3" {
		t.Fatalf("reverse-order completion regressed: %+v %q", v, rig.content(t, "o.txt"))
	}
}

// Cancelling (node shutdown) during a stalled transfer returns promptly and
// keeps the committed file and version.
func TestSyncCancelDuringTransferKeepsCommittedFile(t *testing.T) {
	p := newTestPKI(t, "node-a", "node-b")
	fake := newFakePeer(t, p, "node-b")
	fake.stall = make(chan struct{})
	defer close(fake.stall)
	rig := newSyncRig(t, p, fake, "node-b")
	old := rig.localWrite(t, "s.txt", []byte("committed"))
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(150*time.Millisecond, cancel)
	start := time.Now()
	err := rig.s.apply(ctx, rig.peer, rec("s.txt", bytes.Repeat([]byte("z"), 1000), 7, "node-b"))
	if err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("apply returned %v after %v", err, time.Since(start))
	}
	if v, _ := rig.book.Get("s.txt"); v != old || rig.content(t, "s.txt") != "committed" {
		t.Fatal("cancelled transfer changed committed state")
	}
}
