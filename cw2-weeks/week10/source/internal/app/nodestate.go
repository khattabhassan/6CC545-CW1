package app

// Week 10 durable node state under <DATA_DIR>/state:
//
//   identity.json    {"node_id": "node-a", "incarnation": 7}
//   watermarks.json  {"node-b": [3, 41], ...}   last accepted (incarnation, sequence)
//   catalog.json     versioned catalogue (versions.go)
//
// Every write is temp file + fsync + rename + directory sync, so a crash
// leaves either the old or the new file. Loading fails closed: a missing
// identity file in an existing state directory, a corrupt file, or a
// different node ID stops startup instead of silently restarting at
// incarnation 1 (which would let old announcements look fresh).

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"

	"example.edu/6cc545/cw1/internal/config"
)

const maxStateFileBytes = 1 << 20

type identityFile struct {
	NodeID      string `json:"node_id"`
	Incarnation uint64 `json:"incarnation"`
}

// writeJSONAtomic replaces path with v's JSON.
func writeJSONAtomic(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".tmp-state-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	if _, err = f.Write(append(b, '\n')); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	if d, err := os.Open(dir); err == nil { // best effort; not supported on Windows
		_ = d.Sync()
		d.Close()
	}
	return nil
}

// readJSONStrict decodes a bounded file, rejecting unknown fields and
// trailing data.
func readJSONStrict(path string, v any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxStateFileBytes+1))
	if err != nil {
		return err
	}
	if len(b) > maxStateFileBytes {
		return fmt.Errorf("%s: larger than %d bytes", path, maxStateFileBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if dec.More() {
		return fmt.Errorf("%s: trailing data", path)
	}
	return nil
}

// stateDir creates <base>/state on first use. fresh reports whether it did.
func stateDir(base string) (dir string, fresh bool, err error) {
	dir = filepath.Join(base, "state")
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return dir, true, os.MkdirAll(dir, 0o700)
	} else if err != nil {
		return "", false, err
	}
	// Remove temp files left by a crash during writeJSONAtomic.
	if tmps, _ := filepath.Glob(filepath.Join(dir, ".tmp-state-*")); len(tmps) > 0 {
		for _, t := range tmps {
			_ = os.Remove(t)
		}
	}
	return dir, false, nil
}

// bumpIncarnation loads, increments and DURABLY stores this node's
// incarnation before any announcement can be sent.
func bumpIncarnation(dir string, fresh bool, nodeID string) (uint64, error) {
	path := filepath.Join(dir, "identity.json")
	var id identityFile
	err := readJSONStrict(path, &id)
	switch {
	case errors.Is(err, os.ErrNotExist) && fresh:
		id = identityFile{NodeID: nodeID}
	case errors.Is(err, os.ErrNotExist):
		return 0, fmt.Errorf("state: %s missing from an existing state directory; refusing to restart at incarnation 1", path)
	case err != nil:
		return 0, fmt.Errorf("state: corrupt identity: %w", err)
	case id.NodeID != nodeID || !config.ValidID(id.NodeID):
		return 0, fmt.Errorf("state: directory belongs to %q, not %q", id.NodeID, nodeID)
	case id.Incarnation == 0:
		return 0, fmt.Errorf("state: corrupt identity: incarnation 0")
	}
	if id.Incarnation == math.MaxUint64 {
		return 0, errors.New("state: incarnation overflow")
	}
	id.Incarnation++
	if err := writeJSONAtomic(path, id); err != nil {
		return 0, fmt.Errorf("state: persist incarnation: %w", err)
	}
	return id.Incarnation, nil
}

func loadWatermarks(dir string) (map[string][2]uint64, error) {
	var wm map[string][2]uint64
	err := readJSONStrict(filepath.Join(dir, "watermarks.json"), &wm)
	if errors.Is(err, os.ErrNotExist) {
		return map[string][2]uint64{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("state: corrupt watermarks: %w", err)
	}
	return wm, nil
}

func saveWatermarks(dir string, wm map[string][2]uint64) error {
	return writeJSONAtomic(filepath.Join(dir, "watermarks.json"), wm)
}
