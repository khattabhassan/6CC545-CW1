package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func sum(b []byte) string { x := sha256.Sum256(b); return hex.EncodeToString(x[:]) }

func readAll(t *testing.T, s *Store, name string) ([]byte, Metadata) {
	t.Helper()
	r, m, err := s.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return b, m
}

// assertOnly checks the directory itself: exactly the named committed files,
// no temporary leftovers.
func assertOnly(t *testing.T, dir string, names ...string) {
	t.Helper()
	entries, _ := os.ReadDir(dir)
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if strings.Join(got, ",") != strings.Join(names, ",") {
		t.Fatalf("directory has %v, want %v", got, names)
	}
}

type failingReader struct{ after int }

func (f *failingReader) Read(p []byte) (int, error) {
	if f.after <= 0 {
		return 0, errors.New("simulated network reset")
	}
	n := copy(p, bytes.Repeat([]byte("z"), min(len(p), f.after)))
	f.after -= n
	return n, nil
}

// cancelAfterFirstRead cancels the context once some bytes have streamed.
type cancelAfterFirstRead struct {
	r      io.Reader
	cancel context.CancelFunc
}

func (c *cancelAfterFirstRead) Read(p []byte) (int, error) {
	n, err := c.r.Read(p[:min(len(p), 4)])
	c.cancel()
	return n, err
}

func TestFailedWritesKeepPreviousVersion(t *testing.T) {
	dir := t.TempDir()
	s, _ := New(dir, 64)
	ctx := context.Background()
	old := []byte("version-1")
	if _, err := s.Put(ctx, "doc.txt", bytes.NewReader(old), int64(len(old)), sum(old)); err != nil {
		t.Fatal(err)
	}
	newer := []byte("version-2!")
	cctx, cancel := context.WithCancel(ctx)
	cases := []struct {
		name string
		ctx  context.Context
		r    io.Reader
		size int64
		sha  string
		want error
	}{
		{"short body", ctx, bytes.NewReader(newer[:5]), int64(len(newer)), sum(newer), ErrIntegrity},
		{"extra byte", ctx, bytes.NewReader(append(newer, '!')), int64(len(newer)), sum(newer), ErrIntegrity},
		{"corrupted body", ctx, bytes.NewReader([]byte("version-X!")), int64(len(newer)), sum(newer), ErrIntegrity},
		{"reader error", ctx, &failingReader{after: 3}, 10, sum(newer), nil},
		{"cancelled mid-stream", cctx, &cancelAfterFirstRead{bytes.NewReader(newer), cancel}, int64(len(newer)), sum(newer), context.Canceled},
		{"oversize claim", ctx, bytes.NewReader(newer), 65, sum(newer), ErrTooLarge},
		{"negative size", ctx, bytes.NewReader(newer), -1, sum(newer), ErrInvalidClaim},
		{"short digest", ctx, bytes.NewReader(newer), int64(len(newer)), "abc", ErrInvalidClaim},
		{"non-hex digest", ctx, bytes.NewReader(newer), int64(len(newer)), strings.Repeat("g", 64), ErrInvalidClaim},
		{"traversal name", ctx, bytes.NewReader(newer), int64(len(newer)), sum(newer), ErrInvalidName},
	}
	for _, tc := range cases {
		name := "doc.txt"
		if tc.name == "traversal name" {
			name = "../doc.txt"
		}
		_, err := s.Put(tc.ctx, name, tc.r, tc.size, tc.sha)
		if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
			t.Errorf("%s: got %v, want %v", tc.name, err, tc.want)
		}
		b, m := readAll(t, s, "doc.txt")
		if !bytes.Equal(b, old) || m.SHA256 != sum(old) {
			t.Fatalf("%s replaced committed file: %q", tc.name, b)
		}
		assertOnly(t, dir, "doc.txt")
	}
}

func TestZeroByteFileHasRealDigest(t *testing.T) {
	s, _ := New(t.TempDir(), 8)
	empty := sum(nil) // e3b0c442... is the SHA-256 of zero bytes
	m, err := s.Put(context.Background(), "empty.bin", bytes.NewReader(nil), 0, empty)
	if err != nil || m.Size != 0 || m.SHA256 != empty {
		t.Fatalf("%+v %v", m, err)
	}
	if _, err := s.Put(context.Background(), "empty2.bin", bytes.NewReader(nil), 0, ""); err == nil {
		t.Fatal("empty digest string accepted")
	}
}

func TestUppercaseDigestIsNormalised(t *testing.T) {
	s, _ := New(t.TempDir(), 8)
	b := []byte("abc")
	m, err := s.Put(context.Background(), "a.txt", bytes.NewReader(b), 3, strings.ToUpper(sum(b)))
	if err != nil || m.SHA256 != sum(b) {
		t.Fatalf("%+v %v", m, err)
	}
}

func TestNameRules(t *testing.T) {
	good := []string{"a", "report-2026.pdf", "x_y.tar.gz", strings.Repeat("a", 128), "Console.txt"}
	bad := []string{"", ".", "..", "/etc/passwd", "C:\\x", "a b", "a/b", strings.Repeat("a", 129),
		"-dash", "_x", "Aux", "lpt9.txt", "com0", "conin$", "é.txt", "a\x00b", "name.", ".tmp-123"}
	for _, n := range good {
		if err := ValidateName(n); err != nil {
			t.Errorf("rejected %q: %v", n, err)
		}
	}
	for _, n := range bad {
		if ValidateName(n) == nil {
			t.Errorf("accepted %q", n)
		}
	}
}

// Every successful read must be ONE complete version: content, size and
// digest agree and the content is one of the versions actually written. A
// test that only counted nil errors would miss a mixed or truncated read.
func TestConcurrentReadersAndWritersSeeCompleteVersions(t *testing.T) {
	s, _ := New(t.TempDir(), 4096)
	ctx := context.Background()
	versions := map[string]bool{}
	var bodies [][]byte
	for i := 0; i < 8; i++ {
		b := bytes.Repeat([]byte(fmt.Sprintf("v%d-", i)), 100+i*37)
		bodies = append(bodies, b)
		versions[string(b)] = true
	}
	if _, err := s.Put(ctx, "shared.txt", bytes.NewReader(bodies[0]), int64(len(bodies[0])), sum(bodies[0])); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			<-start
			for i := 0; i < 25; i++ {
				b := bodies[(w+i)%len(bodies)]
				if _, err := s.Put(ctx, "shared.txt", bytes.NewReader(b), int64(len(b)), sum(b)); err != nil {
					t.Error(err)
				}
				own := []byte(fmt.Sprintf("own-%d-%d", w, i))
				if _, err := s.Put(ctx, fmt.Sprintf("w%d.txt", w), bytes.NewReader(own), int64(len(own)), sum(own)); err != nil {
					t.Error(err)
				}
			}
		}(w)
	}
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := 0; i < 50; i++ {
				rc, m, err := s.Open("shared.txt")
				if err != nil {
					t.Error(err)
					return
				}
				b, _ := io.ReadAll(rc)
				rc.Close()
				if !versions[string(b)] || int64(len(b)) != m.Size || sum(b) != m.SHA256 {
					t.Errorf("mixed/truncated read: %d bytes, meta %+v", len(b), m)
					return
				}
				if _, err := s.Snapshot(); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	close(start)
	wg.Wait()
	list, _ := s.Snapshot()
	if len(list) != 5 {
		t.Fatalf("want 5 files, got %v", list)
	}
}

// After a cancelled Put the lock must not be held: a later Put and Open succeed.
func TestCancellationDoesNotHoldLock(t *testing.T) {
	s, _ := New(t.TempDir(), 64)
	ctx, cancel := context.WithCancel(context.Background())
	b := []byte("payload")
	_, err := s.Put(ctx, "a.txt", &cancelAfterFirstRead{bytes.NewReader(b), cancel}, int64(len(b)), sum(b))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want Canceled, got %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.Put(context.Background(), "a.txt", bytes.NewReader(b), int64(len(b)), sum(b))
		done <- err
	}()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRecoverRemovesTempsAndSkipsUnsafeEntries(t *testing.T) {
	dir := t.TempDir()
	s, _ := New(dir, 16)
	b := []byte("kept")
	if _, err := s.Put(context.Background(), "kept.txt", bytes.NewReader(b), 4, sum(b)); err != nil {
		t.Fatal(err)
	}
	// Simulate a crash leftover, an unsafe name, a subdirectory and an oversize file.
	os.WriteFile(filepath.Join(dir, ".tmp-crashed"), []byte("partial"), 0600)
	os.WriteFile(filepath.Join(dir, "bad name.txt"), []byte("x"), 0600)
	os.Mkdir(filepath.Join(dir, "sub"), 0700)
	os.WriteFile(filepath.Join(dir, "big.bin"), bytes.Repeat([]byte("x"), 17), 0600)
	symlinked := os.Symlink(filepath.Join(dir, "kept.txt"), filepath.Join(dir, "link.txt")) == nil

	s2, _ := New(dir, 16)
	if err := s2.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	list, _ := s2.Snapshot()
	if len(list) != 1 || list[0].Name != "kept.txt" || list[0].SHA256 != sum(b) {
		t.Fatalf("recovered %v", list)
	}
	if _, err := os.Stat(filepath.Join(dir, ".tmp-crashed")); !os.IsNotExist(err) {
		t.Fatal("temp file not removed")
	}
	rep := s2.LastRecovery()
	wantSkipped := 3
	if symlinked {
		wantSkipped = 4
	}
	if rep.Recovered != 1 || rep.TempsRemoved != 1 || rep.Skipped != wantSkipped {
		t.Fatalf("report %+v (symlink created=%v)", rep, symlinked)
	}
}

func TestOpenDetectsOnDiskCorruption(t *testing.T) {
	dir := t.TempDir()
	s, _ := New(dir, 16)
	b := []byte("good")
	s.Put(context.Background(), "f.txt", bytes.NewReader(b), 4, sum(b))
	os.WriteFile(filepath.Join(dir, "f.txt"), []byte("evil"), 0600)
	if _, _, err := s.Open("f.txt"); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("want ErrIntegrity, got %v", err)
	}
}
