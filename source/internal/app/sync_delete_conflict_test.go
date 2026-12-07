package app

// Deletions as versioned tombstones, and conflict copies for the losing side
// of a concurrent write.

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"example.edu/6cc545/cw1/internal/config"
	"example.edu/6cc545/cw1/internal/storage"
	"example.edu/6cc545/cw1/internal/syncstate"
)

func tombstone(name string, ver uint64, writer string) syncstate.Versioned {
	return syncstate.Versioned{Metadata: storage.Metadata{Name: name, SHA256: syncstate.EmptySHA256}, Version: ver, WriterID: writer, Deleted: true}
}

// Same version number on both sides means neither writer saw the other: the
// winner (larger writer ID) replaces the file and the loser is kept as a copy.
func TestSyncConcurrentLoserKeptAsConflictCopy(t *testing.T) {
	p := newTestPKI(t, "node-a", "node-b")
	fake := newFakePeer(t, p, "node-b")
	rig := newSyncRig(t, p, fake, "node-b")
	mine := rig.localWrite(t, "plan.txt", []byte("plan written on node-a"))
	theirs := []byte("plan written on node-b")
	fake.catalog = []syncstate.Versioned{rec("plan.txt", theirs, mine.Version, "node-b")}
	fake.files["plan.txt"] = theirs
	if err := rig.s.reconcilePeer(context.Background(), rig.peer); err != nil {
		t.Fatal(err)
	}
	if got := rig.content(t, "plan.txt"); got != string(theirs) {
		t.Fatalf("winner not installed: %q", got)
	}
	if got := rig.content(t, "plan.txt.conflict-node-a"); got != "plan written on node-a" {
		t.Fatalf("losing write not kept: %q", got)
	}
	copyV, _ := rig.book.Get("plan.txt.conflict-node-a")
	// Repeating the round must not create the copy again.
	_ = rig.s.reconcilePeer(context.Background(), rig.peer)
	if again, _ := rig.book.Get("plan.txt.conflict-node-a"); again.Version != copyV.Version {
		t.Fatalf("conflict copy rewritten: v%d -> v%d", copyV.Version, again.Version)
	}

	// A strictly newer version is a later write, not a concurrent one: no copy.
	newer := []byte("node-b edited after seeing it")
	fake.catalog = []syncstate.Versioned{rec("plan.txt", newer, mine.Version+1, "node-b")}
	fake.files["plan.txt"] = newer
	_ = rig.s.reconcilePeer(context.Background(), rig.peer)
	if rig.content(t, "plan.txt") != string(newer) {
		t.Fatal("newer version not installed")
	}
	if _, ok := rig.book.Get("plan.txt.conflict-node-b"); ok {
		t.Fatal("a sequential update produced a conflict copy")
	}
}

func TestSyncTombstoneDeletesAndBlocksOlderVersions(t *testing.T) {
	p := newTestPKI(t, "node-a", "node-b")
	fake := newFakePeer(t, p, "node-b")
	rig := newSyncRig(t, p, fake, "node-b")
	body := []byte("to be deleted")
	v1 := rig.localWrite(t, "d.txt", body)
	fake.catalog = []syncstate.Versioned{tombstone("d.txt", v1.Version+1, "node-b")}
	if err := rig.s.reconcilePeer(context.Background(), rig.peer); err != nil {
		t.Fatal(err)
	}
	if _, ok := rig.store.Stat("d.txt"); ok {
		t.Fatal("tombstone did not remove the bytes")
	}
	if cur, _ := rig.book.Get("d.txt"); !cur.Deleted || cur.Version != v1.Version+1 {
		t.Fatalf("tombstone not recorded: %+v", cur)
	}
	// A peer still offering the old version cannot resurrect the file.
	fake.catalog = []syncstate.Versioned{rec("d.txt", body, v1.Version, "node-a")}
	fake.files["d.txt"] = body
	_ = rig.s.reconcilePeer(context.Background(), rig.peer)
	if _, ok := rig.store.Stat("d.txt"); ok {
		t.Fatal("older version resurrected a deleted file")
	}
	// A NEW local write after the delete wins (version above the tombstone).
	again := rig.localWrite(t, "d.txt", []byte("written again"))
	if again.Version <= v1.Version+1 || again.Deleted || rig.content(t, "d.txt") != "written again" {
		t.Fatalf("write after delete: %+v", again)
	}
}

func TestLocalDeleteAndInterruptedDeleteRepair(t *testing.T) {
	p := newTestPKI(t, "node-a", "node-b")
	rig := newSyncRig(t, p, newFakePeer(t, p, "node-b"), "node-b")
	vs := versionedStore{Store: rig.store, book: rig.book}
	v1 := rig.localWrite(t, "x.txt", []byte("x"))
	if err := vs.Delete(context.Background(), "x.txt"); err != nil {
		t.Fatal(err)
	}
	if cur, _ := rig.book.Get("x.txt"); !cur.Deleted || cur.Version != v1.Version+1 || cur.WriterID != "node-a" {
		t.Fatalf("local tombstone: %+v", cur)
	}
	if err := vs.Delete(context.Background(), "x.txt"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("second delete: %v", err)
	}
	if err := vs.Delete(context.Background(), "never.txt"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("delete of unknown name: %v", err)
	}
	// Crash between the tombstone and the removal: repair finishes the delete.
	rig.localWrite(t, "y.txt", []byte("y"))
	cur, _ := rig.book.Get("y.txt")
	if err := rig.book.commit(tombstone("y.txt", cur.Version+1, "node-a")); err != nil {
		t.Fatal(err)
	}
	if err := rig.book.repair(context.Background(), rig.store); err != nil {
		t.Fatal(err)
	}
	if _, ok := rig.store.Stat("y.txt"); ok {
		t.Fatal("repair left the bytes of a deleted file")
	}
	if cur, _ := rig.book.Get("y.txt"); !cur.Deleted {
		t.Fatal("repair dropped the tombstone")
	}
}

// End to end on three real nodes: a writer's DELETE on one node removes the
// file everywhere; a reader may not delete.
func TestThreeNodesDeletePropagates(t *testing.T) {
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
	body := []byte("short-lived")
	if code, _, _ := do(t, api, "PUT", "https://"+a.HTTP+"/v1/files/tmp.txt", w, body, map[string]string{"X-Content-SHA256": sha(body)}); code != 201 {
		t.Fatal("upload failed")
	}
	for _, n := range nodes {
		n := n
		waitUntil(t, n.ID+" has tmp.txt", 10*time.Second, func() bool {
			code, _, _ := do(t, api, "GET", "https://"+n.HTTP+"/v1/files/tmp.txt", r, nil, nil)
			return code == 200
		})
	}
	if code, _, _ := do(t, api, "DELETE", "https://"+b.HTTP+"/v1/files/tmp.txt", r, nil, nil); code != 403 {
		t.Fatalf("reader DELETE: %d", code)
	}
	if code, _, _ := do(t, api, "DELETE", "https://"+b.HTTP+"/v1/files/tmp.txt", w, nil, nil); code != 204 {
		t.Fatalf("writer DELETE: %d", code)
	}
	for _, n := range nodes {
		n := n
		waitUntil(t, n.ID+" deleted tmp.txt", 10*time.Second, func() bool {
			code, _, _ := do(t, api, "GET", "https://"+n.HTTP+"/v1/files/tmp.txt", r, nil, nil)
			v, ok := entry(t, api, n, r, "tmp.txt")
			return code == 404 && ok && v.Deleted && v.WriterID == "node-b"
		})
	}
	if code, _, _ := do(t, api, "DELETE", "https://"+b.HTTP+"/v1/files/tmp.txt", w, nil, nil); code != 404 {
		t.Fatalf("second DELETE: %d", code)
	}
}
