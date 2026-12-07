// Package syncstate holds the Week 10 deterministic conflict rule and plan.
//
// Supplied scaffold: Versioned, Compare/Plan signatures, ErrEquivocation.
// Student implementation: Compare, Plan, NextVersion, Validate.
//
// Order: higher logical Version wins; for equal versions the lexicographically
// larger WriterID wins. The same (Version, WriterID) with different size or
// digest is an inconsistent record (ErrEquivocation): it is reported and
// quarantined, never silently broken by comparing hashes. Wall-clock time is
// never used for ordering.
package syncstate

import (
	"errors"
	"fmt"
	"math"
	"regexp"

	"example.edu/6cc545/cw1/internal/storage"
)

var ErrNotImplemented = errors.New("TODO W10: conflict ordering not implemented")
var ErrEquivocation = errors.New("same writer and version disagree")

// ErrInvalidRecord reports a malformed versioned record.
var ErrInvalidRecord = errors.New("invalid versioned record")

type Versioned struct {
	storage.Metadata
	Version  uint64 `json:"version"`
	WriterID string `json:"writer_id"`
	// Deleted marks a tombstone: the name was deleted at this version. It is
	// ordered like any other version, so a delete wins over older writes and
	// loses to newer ones, and it carries no content (size 0, EmptySHA256).
	Deleted bool `json:"deleted,omitempty"`
}

// EmptySHA256 is the digest of no bytes, the digest of every tombstone.
const EmptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

var writerPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

// Validate checks name, size, digest representation, version and writer.
func (v Versioned) Validate() error {
	if err := storage.ValidateName(v.Name); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidRecord, err)
	}
	if v.Size < 0 {
		return fmt.Errorf("%w: negative size", ErrInvalidRecord)
	}
	if d, err := storage.ValidateDigest(v.SHA256); err != nil || d != v.SHA256 {
		return fmt.Errorf("%w: sha256 must be 64 lower-case hex characters", ErrInvalidRecord)
	}
	if v.Version == 0 {
		return fmt.Errorf("%w: version must be positive", ErrInvalidRecord)
	}
	if !writerPattern.MatchString(v.WriterID) {
		return fmt.Errorf("%w: writer id", ErrInvalidRecord)
	}
	if v.Deleted && (v.Size != 0 || v.SHA256 != EmptySHA256) {
		return fmt.Errorf("%w: a tombstone carries no content", ErrInvalidRecord)
	}
	return nil
}

// Compare returns -1 if a loses, +1 if a wins, 0 for the same version and content.
func Compare(a, b Versioned) (int, error) {
	if err := a.Validate(); err != nil {
		return 0, err
	}
	if err := b.Validate(); err != nil {
		return 0, err
	}
	if a.Name != b.Name {
		return 0, fmt.Errorf("%w: comparing %q with %q", ErrInvalidRecord, a.Name, b.Name)
	}
	switch {
	case a.Version > b.Version:
		return 1, nil
	case a.Version < b.Version:
		return -1, nil
	case a.WriterID > b.WriterID:
		return 1, nil
	case a.WriterID < b.WriterID:
		return -1, nil
	}
	if a.Size != b.Size || a.SHA256 != b.SHA256 || a.Deleted != b.Deleted {
		return 0, fmt.Errorf("%w: %s v%d by %s", ErrEquivocation, a.Name, a.Version, a.WriterID)
	}
	return 0, nil
}

// NextVersion returns the version for a new LOCAL write: one above the highest
// version this node has observed for the name. It guards uint64 overflow.
func NextVersion(highestObserved uint64) (uint64, error) {
	if highestObserved == math.MaxUint64 {
		return 0, errors.New("logical version overflow")
	}
	return highestObserved + 1, nil
}
