package state

import (
	"errors"
	"example.edu/6cc545/cw1/internal/model"
	"fmt"
	"sort"
	"sync"
)

// Catalog contains metadata, not mutable file contents. File I/O belongs in CW2.
type Catalog struct {
	mu    sync.RWMutex
	files []model.FileMetadata
}

func NewCatalog() *Catalog { return &Catalog{files: []model.FileMetadata{}} }

// Replace is all-or-nothing: validate a private copy first, commit only if everything is valid.
func (c *Catalog) Replace(input []model.FileMetadata) error {
	candidate := make([]model.FileMetadata, len(input))
	copy(candidate, input)
	seen := make(map[string]struct{}, len(candidate))
	for i, f := range candidate {
		if err := f.Validate(); err != nil {
			return fmt.Errorf("file %d (%q): %w", i, f.Name, err)
		}
		if _, dup := seen[f.Name]; dup {
			return fmt.Errorf("duplicate file name %q", f.Name)
		}
		seen[f.Name] = struct{}{}
	}
	sort.Slice(candidate, func(i, j int) bool { return candidate[i].Name < candidate[j].Name })
	c.mu.Lock()
	c.files = candidate
	c.mu.Unlock()
	return nil
}

// Snapshot returns an independent copy, already sorted by name.
func (c *Catalog) Snapshot() []model.FileMetadata {
	c.mu.RLock()
	out := make([]model.FileMetadata, len(c.files))
	copy(out, c.files)
	c.mu.RUnlock()
	return out
}
// ErrExists reports a metadata registration for a name already in the catalogue.
var ErrExists = errors.New("file already registered")

// Add registers one validated record (Week 6 metadata registration). The
// duplicate check and insert happen under one write lock.
func (c *Catalog) Add(f model.FileMetadata) error {
	if err := f.Validate(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, x := range c.files {
		if x.Name == f.Name {
			return ErrExists
		}
	}
	next := make([]model.FileMetadata, 0, len(c.files)+1)
	next = append(next, c.files...)
	next = append(next, f)
	sort.Slice(next, func(i, j int) bool { return next[i].Name < next[j].Name })
	c.files = next
	return nil
}
