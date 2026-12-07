package app

// Week 10 versioned catalogue. It sits beside the Week 7 store: the store owns
// bytes and their digest, the book owns the logical (Version, WriterID) of
// each committed name.
//
// Per-name ownership protocol (docs/api-and-protocols.md, Week 10): every
// path that changes a name's bytes or version takes that name's lock first
// and holds it through Store.Put AND the version update:
//   - local writes (API PUT, import) through versionedStore.Put;
//   - remote winners in syncer.apply, which re-reads the current version
//     while holding the lock, so a proposal that stopped winning (because a
//     local write or another peer's commit got there first) is discarded
//     before any bytes change.
// The lock is a 1-slot channel so a waiter gives up when its context ends:
// the finite network deadline bounds every wait. No global lock is held
// during network I/O.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"example.edu/6cc545/cw1/internal/storage"
	"example.edu/6cc545/cw1/internal/syncstate"
)

type catalogFile struct {
	Entries  []syncstate.Versioned `json:"entries"`
	Observed map[string]uint64     `json:"observed"`
}

type versionBook struct {
	nodeID string
	path   string // catalog.json

	mu          sync.Mutex // guards the maps below; held only for memory work and the small local write
	entries     map[string]syncstate.Versioned
	observed    map[string]uint64 // highest version seen anywhere, for NextVersion
	quarantined map[string]string // name -> reason (equivocation)

	lmu   sync.Mutex
	locks map[string]chan struct{}
}

func newVersionBook(nodeID, dir string) (*versionBook, error) {
	b := &versionBook{nodeID: nodeID, path: filepath.Join(dir, "catalog.json"),
		entries: map[string]syncstate.Versioned{}, observed: map[string]uint64{},
		quarantined: map[string]string{}, locks: map[string]chan struct{}{}}
	var f catalogFile
	err := readJSONStrict(b.path, &f)
	if errors.Is(err, os.ErrNotExist) {
		return b, nil
	}
	if err != nil {
		return nil, fmt.Errorf("state: corrupt catalogue: %w", err)
	}
	for _, v := range f.Entries {
		if err := v.Validate(); err != nil {
			return nil, fmt.Errorf("state: catalogue entry: %w", err)
		}
		if _, dup := b.entries[v.Name]; dup {
			return nil, fmt.Errorf("state: catalogue has %q twice", v.Name)
		}
		b.entries[v.Name] = v
	}
	for n, ver := range f.Observed {
		if storage.ValidateName(n) == nil {
			b.observed[n] = ver
		}
	}
	return b, nil
}

// lock acquires name's ownership or returns ctx.Err().
func (b *versionBook) lock(ctx context.Context, name string) (func(), error) {
	b.lmu.Lock()
	ch, ok := b.locks[name]
	if !ok {
		ch = make(chan struct{}, 1)
		b.locks[name] = ch
	}
	b.lmu.Unlock()
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (b *versionBook) Get(name string) (syncstate.Versioned, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	v, ok := b.entries[name]
	return v, ok
}

// Snapshot is a detached, name-sorted copy (stable input for Plan).
func (b *versionBook) Snapshot() []syncstate.Versioned {
	b.mu.Lock()
	out := make([]syncstate.Versioned, 0, len(b.entries))
	for _, v := range b.entries {
		out = append(out, v)
	}
	b.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// observe records a version seen in a valid remote record.
func (b *versionBook) observe(v syncstate.Versioned) {
	b.mu.Lock()
	if v.Version > b.observed[v.Name] {
		b.observed[v.Name] = v.Version
	}
	b.mu.Unlock()
}

func (b *versionBook) quarantine(name, reason string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, had := b.quarantined[name]
	b.quarantined[name] = reason
	return !had
}

func (b *versionBook) isQuarantined(name string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, q := b.quarantined[name]
	return q
}

func (b *versionBook) Quarantined() map[string]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make(map[string]string, len(b.quarantined))
	for k, v := range b.quarantined {
		out[k] = v
	}
	return out
}

// nextLocal is the version of a new local write of m: one above everything
// observed for that name. Caller holds the name lock.
func (b *versionBook) nextLocal(m storage.Metadata) (syncstate.Versioned, error) {
	b.mu.Lock()
	high := b.observed[m.Name]
	if cur, ok := b.entries[m.Name]; ok && cur.Version > high {
		high = cur.Version
	}
	b.mu.Unlock()
	next, err := syncstate.NextVersion(high)
	if err != nil {
		return syncstate.Versioned{}, err
	}
	return syncstate.Versioned{Metadata: m, Version: next, WriterID: b.nodeID}, nil
}

// commit installs v AFTER its bytes are committed in the store, then persists.
// Caller holds the name lock. A persist failure is returned; the in-memory
// state already matches the store, and startup repair re-derives versions.
func (b *versionBook) commit(v syncstate.Versioned) error {
	if err := v.Validate(); err != nil {
		return err
	}
	b.mu.Lock()
	b.entries[v.Name] = v
	if v.Version > b.observed[v.Name] {
		b.observed[v.Name] = v.Version
	}
	f := catalogFile{Observed: make(map[string]uint64, len(b.observed))}
	for _, e := range b.entries {
		f.Entries = append(f.Entries, e)
	}
	for k, o := range b.observed {
		f.Observed[k] = o
	}
	err := writeJSONAtomic(b.path, f) // small local file; done under mu so writes stay ordered
	b.mu.Unlock()
	if err != nil {
		return fmt.Errorf("persist catalogue: %w", err)
	}
	return nil
}

// repair aligns the book with the recovered store before networking:
//   - a stored file without a version (Week 7/8 data, import) is adopted as
//     a local write;
//   - a stored file whose digest differs from its version entry (a crash
//     between Store.Put and the catalogue write) becomes a new local version
//     of the bytes actually on disk, so peers never fetch bytes that do not
//     match the advertised digest;
//   - a version entry without a stored file is dropped;
//   - a tombstone whose file is still stored (a crash between the tombstone
//     and the file removal) finishes the delete.
func (b *versionBook) repair(ctx context.Context, s *storage.Store) error {
	files, err := s.Snapshot()
	if err != nil {
		return err
	}
	present := map[string]bool{}
	for _, m := range files {
		cur, ok := b.Get(m.Name)
		if ok && cur.Deleted {
			if err := s.Delete(ctx, m.Name); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			log.Printf("node=%s versions repair name=%s: finished interrupted delete (tombstone v%d)", b.nodeID, m.Name, cur.Version)
			continue
		}
		present[m.Name] = true
		if ok && cur.SHA256 == m.SHA256 && cur.Size == m.Size {
			continue
		}
		v, err := b.nextLocal(m)
		if err != nil {
			return err
		}
		if err := b.commit(v); err != nil {
			return err
		}
		log.Printf("node=%s versions repair name=%s version=%d writer=%s (had_entry=%v)", b.nodeID, m.Name, v.Version, v.WriterID, ok)
	}
	b.mu.Lock()
	var gone []string
	for n, e := range b.entries {
		if !present[n] && !e.Deleted { // tombstones never have content
			gone = append(gone, n)
			delete(b.entries, n)
		}
	}
	b.mu.Unlock()
	if len(gone) > 0 {
		log.Printf("node=%s versions dropped entries without content: %v", b.nodeID, gone)
	}
	return ctx.Err()
}

// versionedStore is the store as seen by local writers once Week 10 sync is
// on: every Put holds the name lock through the commit and the new version.
type versionedStore struct {
	*storage.Store
	book *versionBook
}

func (v versionedStore) Put(ctx context.Context, name string, r io.Reader, size int64, sha string) (storage.Metadata, error) {
	if err := storage.ValidateName(name); err != nil {
		return storage.Metadata{}, err
	}
	unlock, err := v.book.lock(ctx, name)
	if err != nil {
		return storage.Metadata{}, err
	}
	defer unlock()
	m, err := v.Store.Put(ctx, name, r, size, sha)
	if err != nil {
		return m, err // old bytes AND old version stay
	}
	ver, err := v.book.nextLocal(m)
	if err == nil {
		err = v.book.commit(ver)
	}
	if err != nil {
		log.Printf("node=%s version update for %s failed after commit: %v", v.book.nodeID, name, err)
	}
	return m, nil
}

// Delete records a tombstone for name and removes its bytes, holding the name
// lock through both. The tombstone is committed FIRST: if the node stops in
// between, startup repair finishes the removal; the reverse order could
// resurrect the file from a peer. A missing or already deleted name is
// os.ErrNotExist.
func (v versionedStore) Delete(ctx context.Context, name string) error {
	if err := storage.ValidateName(name); err != nil {
		return err
	}
	unlock, err := v.book.lock(ctx, name)
	if err != nil {
		return err
	}
	defer unlock()
	if cur, ok := v.book.Get(name); !ok || cur.Deleted {
		return fmt.Errorf("file %q: %w", name, os.ErrNotExist)
	}
	t, err := v.book.nextLocal(storage.Metadata{Name: name, SHA256: syncstate.EmptySHA256})
	if err != nil {
		return err
	}
	t.Deleted = true
	if err := v.book.commit(t); err != nil {
		return err
	}
	if err := v.Store.Delete(ctx, name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	log.Printf("node=%s delete name=%s tombstone version=%d", v.book.nodeID, name, t.Version)
	return nil
}

// conflictName is where the losing side of an equal-version conflict is kept,
// e.g. plan.txt -> plan.txt.conflict-node-b. ok is false if the name would
// not be valid (too long).
func conflictName(name, loser string) (string, bool) {
	n := name + ".conflict-" + loser
	return n, storage.ValidateName(n) == nil
}
