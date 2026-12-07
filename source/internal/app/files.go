package app

// Week 7: the node's single authoritative file store.
//
// One *storage.Store per node, created once in Wire with its own data
// directory. REST GET /v1/files, gRPC ListFiles and the upload/download routes
// all read this store; there is no second mutable catalogue to drift from the
// stored content. file.added is published only after Store.Put returned
// success (the commit), never for a rejected upload.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"

	"example.edu/6cc545/cw1/internal/config"
	"example.edu/6cc545/cw1/internal/model"
	"example.edu/6cc545/cw1/internal/storage"
)

// storeCatalog adapts the store to the CW1 rpcfiles.Catalog interface so gRPC
// ListFiles serves the same committed metadata as REST. ModifiedUnix is
// descriptive only and is not tracked by the store (always 0).
type storeCatalog struct{ s *storage.Store }

func (c storeCatalog) Snapshot() []model.FileMetadata {
	list, err := c.s.Snapshot()
	if err != nil {
		return []model.FileMetadata{}
	}
	out := make([]model.FileMetadata, 0, len(list))
	for _, m := range list {
		out = append(out, model.FileMetadata{Name: m.Name, Size: m.Size, SHA256: m.SHA256})
	}
	return out
}

// openStore creates the node's store. With no -data-dir (CW1-style local runs
// and tests) it uses a private temporary directory removed at shutdown.
func openStore(ctx context.Context, c config.Config) (*storage.Store, string, func(), error) {
	dir, cleanup := c.DataDir, func() {}
	if dir == "" {
		tmp, err := os.MkdirTemp("", "cw2-"+c.ID+"-")
		if err != nil {
			return nil, "", nil, err
		}
		dir, cleanup = tmp, func() { _ = os.RemoveAll(tmp) }
		log.Printf("node=%s storage: no -data-dir given, using ephemeral %s", c.ID, tmp)
	}
	s, err := storage.New(filepath.Join(dir, "files"), c.EffectiveMaxFileBytes())
	if err != nil {
		cleanup()
		return nil, "", nil, fmt.Errorf("storage: %w", err)
	}
	// Week 8 (Task 8.6): rebuild the catalogue from committed files BEFORE any
	// listener starts, so /healthz answering means recovery has finished.
	if err := s.Recover(ctx); err != nil {
		cleanup()
		return nil, "", nil, fmt.Errorf("storage recovery: %w", err)
	}
	rep := s.LastRecovery()
	log.Printf("node=%s storage recovered=%d temps_removed=%d skipped=%d", c.ID, rep.Recovered, rep.TempsRemoved, rep.Skipped)
	return s, dir, cleanup, nil
}

// importDir copies each regular file of dir into the store through the
// verified Put path (used for synthetic demo data, replacing the CW1
// metadata-only -seed). Files already present with the same digest are skipped.
// importTarget is the store, or the Week 10 versionedStore.
type importTarget interface {
	Put(ctx context.Context, name string, r io.Reader, size int64, sha string) (storage.Metadata, error)
	Stat(name string) (storage.Metadata, bool)
	MaxBytes() int64
}

func importDir(ctx context.Context, s importTarget, dir string, onCommitted func(storage.Metadata)) error {
	if dir == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("import dir: %w", err)
	}
	for _, de := range entries {
		if !de.Type().IsRegular() || storage.ValidateName(de.Name()) != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, de.Name()))
		if err != nil {
			return err
		}
		if int64(len(b)) > s.MaxBytes() {
			continue
		}
		sum := sha256.Sum256(b)
		h := hex.EncodeToString(sum[:])
		if m, ok := s.Stat(de.Name()); ok && m.SHA256 == h {
			continue
		}
		m, err := s.Put(ctx, de.Name(), bytes.NewReader(b), int64(len(b)), h)
		if err != nil {
			return fmt.Errorf("import %s: %w", de.Name(), err)
		}
		onCommitted(m)
	}
	return nil
}
