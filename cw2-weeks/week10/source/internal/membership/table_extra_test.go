package membership

import (
	"errors"
	"testing"
	"time"
)

var t0 = time.Unix(1800000000, 0)

func ann(id string, inc, seq uint64) Announcement {
	return Announcement{ID: id, Address: "https://" + id + ":9444", Incarnation: inc, Sequence: seq}
}

func TestFreshnessOrder(t *testing.T) {
	x, _ := New(8, 4*time.Second)
	steps := []struct {
		a    Announcement
		want error
	}{
		{ann("node-b", 1, 1), nil},       // first announcement
		{ann("node-b", 1, 2), nil},       // newer sequence
		{ann("node-b", 1, 2), ErrReplay}, // identical replay
		{ann("node-b", 1, 1), ErrReplay}, // older sequence
		{ann("node-b", 2, 1), nil},       // restart: larger incarnation, sequence resets
		{ann("node-b", 1, 99), ErrReplay}, // old incarnation with big sequence
	}
	for i, s := range steps {
		if err := x.Accept(s.a, "node-b", t0); !errors.Is(err, s.want) && !(err == nil && s.want == nil) {
			t.Fatalf("step %d: got %v want %v", i, err, s.want)
		}
	}
	if wm := x.Watermarks()["node-b"]; wm != [2]uint64{2, 1} {
		t.Fatalf("watermark %v", wm)
	}
}

func TestRejectedReplayDoesNotRefreshLiveness(t *testing.T) {
	x, _ := New(8, 4*time.Second)
	x.Accept(ann("node-b", 1, 1), "node-b", t0)
	x.Accept(ann("node-b", 1, 1), "node-b", t0.Add(3*time.Second)) // replay, rejected
	if exp := x.Expire(t0.Add(4 * time.Second)); len(exp) != 1 {
		t.Fatalf("replay extended liveness: %v", exp)
	}
}

func TestInvalidInputDoesNotPoisonState(t *testing.T) {
	x, _ := New(2, 4*time.Second)
	x.Accept(ann("node-b", 1, 1), "node-b", t0)
	bad := []struct {
		a  Announcement
		id string
	}{
		{Announcement{ID: "node-b", Address: "http://node-b:9444", Incarnation: 9, Sequence: 9}, "node-b"},
		{Announcement{ID: "node-b", Address: "https://user@node-b:9444", Incarnation: 9, Sequence: 9}, "node-b"},
		{Announcement{ID: "node-b", Address: "https://node-b:9444/evil", Incarnation: 9, Sequence: 9}, "node-b"},
		{Announcement{ID: "node-b", Address: "https://node-b", Incarnation: 9, Sequence: 9}, "node-b"},
		{Announcement{ID: "node-b", Address: "https://node-b:9444", Incarnation: 0, Sequence: 9}, "node-b"},
		{ann("node-b", 9, 9), "node-c"},  // identity mismatch
		{ann("bad id!", 9, 9), "bad id!"}, // invalid id
	}
	for i, b := range bad {
		if err := x.Accept(b.a, b.id, t0); err == nil {
			t.Fatalf("bad %d accepted", i)
		}
	}
	if wm := x.Watermarks()["node-b"]; wm != [2]uint64{1, 1} {
		t.Fatalf("rejected input changed watermark: %v", wm)
	}
	// A valid next sequence is still accepted after the rejections.
	if err := x.Accept(ann("node-b", 1, 2), "node-b", t0); err != nil {
		t.Fatal(err)
	}
	// Capacity rejection does not evict the existing member.
	x.Accept(ann("node-c", 1, 1), "node-c", t0)
	if err := x.Accept(ann("node-d", 1, 1), "node-d", t0); !errors.Is(err, ErrCapacity) {
		t.Fatalf("capacity: %v", err)
	}
	if len(x.Snapshot()) != 2 {
		t.Fatal("capacity rejection evicted a member")
	}
}

func TestExpiryIsSortedAndUsesLocalTime(t *testing.T) {
	x, _ := New(8, 4*time.Second)
	x.Accept(ann("node-c", 1, 1), "node-c", t0)
	x.Accept(ann("node-b", 1, 1), "node-b", t0)
	x.Accept(ann("node-d", 1, 1), "node-d", t0.Add(2*time.Second))
	if exp := x.Expire(t0.Add(3999 * time.Millisecond)); len(exp) != 0 {
		t.Fatalf("expired early: %v", exp)
	}
	exp := x.Expire(t0.Add(4 * time.Second))
	if len(exp) != 2 || exp[0] != "node-b" || exp[1] != "node-c" {
		t.Fatalf("expired %v", exp)
	}
	snap := x.Snapshot()
	if len(snap) != 1 || snap[0].ID != "node-d" {
		t.Fatalf("snapshot %v", snap)
	}
}

func TestRestoreValidatesAndNeverRevives(t *testing.T) {
	x, _ := New(2, time.Second)
	if err := x.Restore(map[string][2]uint64{"a": {1, 1}, "b": {1, 1}, "c": {1, 1}}); err == nil {
		t.Fatal("over-capacity restore accepted")
	}
	if err := x.Restore(map[string][2]uint64{"node-b": {0, 1}}); err == nil {
		t.Fatal("zero incarnation restored")
	}
	if err := x.Restore(map[string][2]uint64{"node-b": {3, 7}}); err != nil {
		t.Fatal(err)
	}
	if len(x.Snapshot()) != 0 {
		t.Fatal("restore made a peer live")
	}
	if err := x.Accept(ann("node-b", 3, 7), "node-b", t0); !errors.Is(err, ErrReplay) {
		t.Fatalf("restored watermark ignored: %v", err)
	}
	// Watermarks() is a detached copy.
	w := x.Watermarks()
	w["node-b"] = [2]uint64{100, 100}
	if x.Watermarks()["node-b"] != [2]uint64{3, 7} {
		t.Fatal("Watermarks aliases internal map")
	}
}
