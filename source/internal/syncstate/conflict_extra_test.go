package syncstate

import (
	"errors"
	"math"
	"strings"
	"testing"

	"example.edu/6cc545/cw1/internal/storage"
)

func rec(name string, n uint64, w, h string) Versioned {
	return Versioned{Metadata: storage.Metadata{Name: name, Size: 3, SHA256: strings.Repeat(h, 64)}, Version: n, WriterID: w}
}

// The workbook exercise: A(4,node-a,X) B(4,node-b,Y) C(5,node-a,Z); D(5,node-a,W) equivocates with C.
func TestWorkbookConflictExercise(t *testing.T) {
	A, B, C, D := rec("f.txt", 4, "node-a", "a"), rec("f.txt", 4, "node-b", "b"), rec("f.txt", 5, "node-a", "c"), rec("f.txt", 5, "node-a", "d")
	if c, _ := Compare(B, A); c != 1 {
		t.Fatal("B should beat A (node-b > node-a)")
	}
	if c, _ := Compare(C, B); c != 1 {
		t.Fatal("C should beat B (version 5 > 4)")
	}
	if _, err := Compare(C, D); !errors.Is(err, ErrEquivocation) {
		t.Fatalf("C vs D: %v", err)
	}
	// Every arrival order selects the same winner.
	orders := [][]Versioned{{A, B, C}, {C, B, A}, {B, C, A}, {A, C, B}, {C, A, B}, {B, A, C}}
	for _, o := range orders {
		win := o[0]
		for _, x := range o[1:] {
			if c, err := Compare(x, win); err != nil {
				t.Fatal(err)
			} else if c > 0 {
				win = x
			}
		}
		if win != C {
			t.Fatalf("order %v chose %v", o, win)
		}
	}
}

func TestPlanBothDirectionsConverge(t *testing.T) {
	a := []Versioned{rec("x.txt", 2, "node-a", "a"), rec("y.txt", 1, "node-a", "b")}
	b := []Versioned{rec("x.txt", 2, "node-b", "c"), rec("z.txt", 1, "node-b", "d")}
	pa, err := Plan(a, b) // what A downloads from B
	if err != nil || len(pa) != 2 || pa[0].Name != "x.txt" || pa[1].Name != "z.txt" {
		t.Fatalf("A plan %v %v", pa, err)
	}
	pb, err := Plan(b, a) // what B downloads from A
	if err != nil || len(pb) != 1 || pb[0].Name != "y.txt" {
		t.Fatalf("B plan %v %v", pb, err)
	}
	// After applying both plans the catalogues are equal: x from node-b, y, z.
}

func TestPlanReplayAndEquivocation(t *testing.T) {
	local := []Versioned{rec("a.txt", 3, "node-a", "a"), rec("b.txt", 1, "node-a", "b")}
	same := append([]Versioned(nil), local...)
	if p, err := Plan(local, same); err != nil || len(p) != 0 {
		t.Fatalf("replayed identical records planned: %v %v", p, err)
	}
	remote := []Versioned{rec("a.txt", 3, "node-a", "f"), rec("b.txt", 2, "node-c", "c")}
	p, err := Plan(local, remote)
	if !errors.Is(err, ErrEquivocation) {
		t.Fatalf("want equivocation, got %v", err)
	}
	if len(p) != 1 || p[0].Name != "b.txt" {
		t.Fatalf("other names should still be planned: %v", p)
	}
}

func TestPlanRejectsMalformedRecords(t *testing.T) {
	bad := []Versioned{
		rec("../x", 1, "node-a", "a"),
		rec("x.txt", 0, "node-a", "a"),
		rec("x.txt", 1, "bad writer", "a"),
		rec("x.txt", 1, "node-a", "A"), // upper-case digest not canonical
		{Metadata: storage.Metadata{Name: "x.txt", Size: -1, SHA256: strings.Repeat("a", 64)}, Version: 1, WriterID: "node-a"},
	}
	for i, b := range bad {
		if _, err := Plan(nil, []Versioned{b}); err == nil {
			t.Errorf("bad %d accepted", i)
		}
	}
}

func TestNextVersionOverflow(t *testing.T) {
	if v, err := NextVersion(7); err != nil || v != 8 {
		t.Fatal(v, err)
	}
	if _, err := NextVersion(math.MaxUint64); err == nil {
		t.Fatal("overflow accepted")
	}
}
