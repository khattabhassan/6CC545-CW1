// Package storage is an assessed single-process local file store wireframe.
//
// Supplied scaffold: errors, Metadata, Store fields, New.
// Student implementation (Weeks 7-8): ValidateName, Put, Open, Snapshot, Recover.
//
// Invariant (docs/implementation-log.md, Task 7.1):
//  1. A successful Open returns the bytes and metadata of ONE committed version.
//  2. Incomplete or unverified writes are never visible under a final name and
//     never appear in Snapshot.
//  3. A failed Put (bad claim, short/extra/corrupt body, reader error,
//     cancellation) leaves the previous committed version unchanged and leaves
//     no temporary file behind.
//  4. Each root is owned by exactly one node process. The mutex below protects
//     only this process; it cannot protect a directory shared with another node.
//
// Ownership: the Store owns root, the files map, mu and temporary-file cleanup.
// The caller owns ctx, the source io.Reader (Put never closes it) and the
// io.ReadCloser returned by Open, which the caller must Close.
//
// Lock strategy: one coarse RWMutex. Streaming, hashing and fsync of the temp
// file happen WITHOUT the lock, so a slow upload does not block readers. Only
// the commit (rename + map update) takes the write lock; Open takes the read
// lock while it copies the committed bytes. Cancellation is checked during
// streaming; once the commit starts it completes (it is short and local).
//
// Open returns a bounded in-memory copy of the committed file (files are capped
// at maxBytes). This makes the returned reader independent of later writes and
// means no file handle stays open, so a later rename succeeds on Windows too.
// Atomic visibility relies on os.Rename within one directory on Linux (the
// Docker deployment); on Windows Go uses MoveFileEx with replace semantics.
// Rename is not proof of power-loss durability: we fsync the temp file before
// rename and best-effort fsync the directory after it.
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
	"regexp"
	"sort"
	"strings"
	"sync"
)

var ErrNotImplemented = errors.New("TODO W07: storage not implemented")
var ErrInvalidName = errors.New("invalid portable file name")
var ErrIntegrity = errors.New("size or SHA-256 mismatch")
var ErrTooLarge = errors.New("file exceeds configured limit")

// ErrInvalidClaim reports a malformed expected size or digest.
var ErrInvalidClaim = errors.New("invalid expected size or SHA-256")

// tempPrefix marks private in-progress files. It starts with '.', which
// ValidateName never accepts, so a temp file can never be served or listed.
const tempPrefix = ".tmp-"

type Metadata struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}
type Store struct {
	mu       sync.RWMutex
	root     string
	maxBytes int64
	files    map[string]Metadata
	recovery RecoveryReport
}

// RecoveryReport describes the last Recover run, for logs and /healthz.
type RecoveryReport struct {
	Recovered    int `json:"recovered"`
	TempsRemoved int `json:"temps_removed"`
	Skipped      int `json:"skipped"`
}

// New is supplied directory allocation, not a persistence/recovery implementation.
// The directory must be owned exclusively by this process and not attacker-writable.
// Task 8.6 adds recovery of committed files after a restart.
func New(root string, maxBytes int64) (*Store, error) {
	if root == "" || maxBytes < 1 {
		return nil, errors.New("root and positive maxBytes required")
	}
	abs, e := filepath.Abs(root)
	if e != nil {
		return nil, e
	}
	if e = os.MkdirAll(abs, 0700); e != nil {
		return nil, e
	}
	info, e := os.Lstat(abs)
	if e != nil {
		return nil, e
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("root must be a directory, not a symlink")
	}
	return &Store{root: abs, maxBytes: maxBytes, files: make(map[string]Metadata)}, nil
}

// MaxBytes returns the configured per-file limit.
func (s *Store) MaxBytes() int64 { return s.maxBytes }

var namePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

var reservedWindows = map[string]bool{"CON": true, "PRN": true, "AUX": true, "NUL": true, "CONIN$": true, "CONOUT$": true}

func init() {
	for i := 0; i <= 9; i++ {
		reservedWindows[fmt.Sprintf("COM%d", i)] = true
		reservedWindows[fmt.Sprintf("LPT%d", i)] = true
	}
}

// ValidateName accepts 1..128 ASCII letters/digits/'.'/'_'/'-', starting with a
// letter or digit. It rejects "..", separators, a trailing dot and Windows
// reserved basenames (CON, NUL, COM1, ... with any extension, any case). The
// same rule runs on every access path: Put, Open and Recover.
func ValidateName(name string) error {
	switch {
	case !namePattern.MatchString(name):
		return fmt.Errorf("%w %q: use 1-128 of A-Z a-z 0-9 . _ - starting with a letter or digit", ErrInvalidName, name)
	case strings.Contains(name, ".."):
		return fmt.Errorf("%w %q: '..' is not allowed", ErrInvalidName, name)
	case strings.HasSuffix(name, "."):
		return fmt.Errorf("%w %q: trailing dot is not allowed", ErrInvalidName, name)
	}
	base := strings.ToUpper(name)
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	if reservedWindows[base] {
		return fmt.Errorf("%w %q: reserved device name", ErrInvalidName, name)
	}
	return nil
}

// ValidateDigest checks a SHA-256 hex claim and returns it in lower case.
func ValidateDigest(sha string) (string, error) {
	if len(sha) != 64 {
		return "", fmt.Errorf("%w: sha256 needs exactly 64 hex characters", ErrInvalidClaim)
	}
	if _, err := hex.DecodeString(sha); err != nil {
		return "", fmt.Errorf("%w: sha256 is not hexadecimal", ErrInvalidClaim)
	}
	return strings.ToLower(sha), nil
}

// Put streams r into a private temp file, verifies the exact size and SHA-256
// against the caller's claims and only then atomically replaces name.
func (s *Store) Put(ctx context.Context, name string, r io.Reader, size int64, sha string) (Metadata, error) {
	if err := ValidateName(name); err != nil {
		return Metadata{}, err
	}
	if size < 0 {
		return Metadata{}, fmt.Errorf("%w: negative size", ErrInvalidClaim)
	}
	if size > s.maxBytes {
		return Metadata{}, fmt.Errorf("%w: %d > %d bytes", ErrTooLarge, size, s.maxBytes)
	}
	want, err := ValidateDigest(sha)
	if err != nil {
		return Metadata{}, err
	}
	if r == nil {
		return Metadata{}, errors.New("nil reader")
	}
	if err := ctx.Err(); err != nil {
		return Metadata{}, err
	}

	tmp, err := os.CreateTemp(s.root, tempPrefix+"*")
	if err != nil {
		return Metadata{}, fmt.Errorf("create temp: %w", err)
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = tmp.Close() // harmless if already closed
			_ = os.Remove(tmpName)
		}
	}()

	// Read at most size+1 bytes: one extra byte proves the body was too long
	// without reading an unbounded stream.
	h := sha256.New()
	n, err := copyCtx(ctx, io.MultiWriter(tmp, h), io.LimitReader(r, size+1))
	if err != nil {
		return Metadata{}, err
	}
	if n != size {
		return Metadata{}, fmt.Errorf("%w: received %d bytes, expected %d", ErrIntegrity, n, size)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got != want {
		return Metadata{}, fmt.Errorf("%w: digest of received bytes differs from claim", ErrIntegrity)
	}
	if err := tmp.Sync(); err != nil {
		return Metadata{}, fmt.Errorf("sync temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return Metadata{}, fmt.Errorf("close temp: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return Metadata{}, err
	}

	m := Metadata{Name: name, Size: size, SHA256: got}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.Rename(tmpName, filepath.Join(s.root, name)); err != nil {
		return Metadata{}, fmt.Errorf("commit: %w", err)
	}
	committed = true
	syncDir(s.root)
	s.files[name] = m
	return m, nil
}

// copyCtx copies in bounded chunks and checks ctx between reads. A Read that
// blocks forever cannot be interrupted from here: network adapters must give
// the reader a deadline or a cancellation-aware body (http.Request.Body is).
func copyCtx(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	buf := make([]byte, 32*1024)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		n, rerr := src.Read(buf)
		if n > 0 {
			w, werr := dst.Write(buf[:n])
			total += int64(w)
			if werr != nil {
				return total, fmt.Errorf("write temp: %w", werr)
			}
		}
		if rerr == io.EOF {
			return total, nil
		}
		if rerr != nil {
			if ctx.Err() != nil {
				return total, ctx.Err()
			}
			return total, fmt.Errorf("read body: %w", rerr)
		}
	}
}

// Open returns a detached copy of one committed version and its metadata. The
// bytes are re-verified against the metadata, so external corruption of the
// root is reported as ErrIntegrity instead of being served.
func (s *Store) Open(name string) (io.ReadCloser, Metadata, error) {
	if err := ValidateName(name); err != nil {
		return nil, Metadata{}, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	m, ok := s.files[name]
	if !ok {
		return nil, Metadata{}, fmt.Errorf("file %q: %w", name, os.ErrNotExist)
	}
	f, err := os.Open(filepath.Join(s.root, name))
	if err != nil {
		return nil, Metadata{}, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, s.maxBytes+1))
	if err != nil {
		return nil, Metadata{}, err
	}
	sum := sha256.Sum256(b)
	if int64(len(b)) != m.Size || hex.EncodeToString(sum[:]) != m.SHA256 {
		return nil, Metadata{}, fmt.Errorf("file %q: %w (on-disk bytes changed)", name, ErrIntegrity)
	}
	return io.NopCloser(bytes.NewReader(b)), m, nil
}

// Delete removes a committed file. Readers see the file or not-found, never a
// partial state (the same lock as the commit rename). A missing file is
// os.ErrNotExist.
func (s *Store) Delete(ctx context.Context, name string) error {
	if err := ValidateName(name); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.files[name]; !ok {
		return fmt.Errorf("file %q: %w", name, os.ErrNotExist)
	}
	if err := os.Remove(filepath.Join(s.root, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("delete: %w", err)
	}
	delete(s.files, name)
	syncDir(s.root)
	return nil
}

// Stat returns committed metadata without reading content.
func (s *Store) Stat(name string) (Metadata, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	m, ok := s.files[name]
	return m, ok
}

// Snapshot returns a detached, name-sorted copy of committed metadata only.
func (s *Store) Snapshot() ([]Metadata, error) {
	s.mu.RLock()
	out := make([]Metadata, 0, len(s.files))
	for _, m := range s.files {
		out = append(out, m)
	}
	s.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Recover rebuilds committed metadata after a restart. The files in root are
// the only source of truth: there is no separate content index that could
// disagree with them after a crash. It removes abandoned private temp files,
// re-hashes every regular file with a valid name, and skips (never follows)
// symlinks, directories, invalid names and oversize files. Call it before the
// node reports readiness.
func (s *Store) Recover(ctx context.Context) error {
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return err
	}
	files := make(map[string]Metadata)
	var rep RecoveryReport
	for _, de := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := de.Name()
		path := filepath.Join(s.root, name)
		info, err := os.Lstat(path)
		if err != nil {
			rep.Skipped++
			continue
		}
		if strings.HasPrefix(name, tempPrefix) && info.Mode().IsRegular() {
			if os.Remove(path) == nil {
				rep.TempsRemoved++
			}
			continue
		}
		if !info.Mode().IsRegular() || ValidateName(name) != nil || info.Size() > s.maxBytes {
			rep.Skipped++ // symlink, directory, device, unsafe name or too large
			continue
		}
		m, err := hashFile(ctx, path, name, s.maxBytes)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			rep.Skipped++
			continue
		}
		files[name] = m
		rep.Recovered++
	}
	s.mu.Lock()
	s.files = files
	s.recovery = rep
	s.mu.Unlock()
	return nil
}

// LastRecovery reports the result of the most recent Recover.
func (s *Store) LastRecovery() RecoveryReport {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.recovery
}

func hashFile(ctx context.Context, path, name string, max int64) (Metadata, error) {
	f, err := os.Open(path)
	if err != nil {
		return Metadata{}, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := copyCtx(ctx, h, io.LimitReader(f, max+1))
	if err != nil {
		return Metadata{}, err
	}
	if n > max {
		return Metadata{}, ErrTooLarge
	}
	return Metadata{Name: name, Size: n, SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}

// syncDir makes the rename durable on POSIX filesystems. Windows cannot fsync
// a directory handle; the error is ignored there by design.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}
