// Package membership is the Week 10 authenticated, replay-aware peer table.
//
// Supplied scaffold: errors, Announcement, Peer, Table fields, New.
// Student implementation: Accept, Expire, Snapshot, Watermarks, Restore, Get.
//
// Freshness: for one authenticated identity an announcement is newer when its
// Incarnation is larger, or the Incarnation is equal and the Sequence is
// larger. A node durably increments its incarnation before announcing after a
// restart. The last accepted (incarnation, sequence) watermark is KEPT after
// the peer expires, and is persisted by the caller, so a captured old
// announcement cannot make an expired peer look live again.
//
// Liveness uses the LOCAL receive time passed in as now; announcements carry
// no timestamp, so a sender cannot choose its own lifetime. Rejected messages
// never refresh LastSeen and never change a watermark.
package membership

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"sync"
	"time"
)

var ErrNotImplemented = errors.New("TODO W10: membership not implemented")
var ErrReplay = errors.New("stale incarnation or sequence")
var ErrIdentity = errors.New("advertised identity differs from authenticated transport")
var ErrCapacity = errors.New("peer watermark capacity reached")

// ErrInvalid reports a malformed announcement; nothing in the table changes.
var ErrInvalid = errors.New("invalid announcement")

type Announcement struct {
	ID          string `json:"id"`
	Address     string `json:"address"`
	Incarnation uint64 `json:"incarnation"`
	Sequence    uint64 `json:"sequence"`
}
type Peer struct {
	Announcement
	LastSeen time.Time `json:"-"`
}
type Table struct {
	mu         sync.RWMutex
	max        int
	ttl        time.Duration
	peers      map[string]Peer
	watermarks map[string][2]uint64
}

func New(max int, ttl time.Duration) (*Table, error) {
	if max < 1 || max > 128 || ttl <= 0 {
		return nil, errors.New("max 1..128 and positive TTL required")
	}
	return &Table{max: max, ttl: ttl, peers: make(map[string]Peer), watermarks: make(map[string][2]uint64)}, nil
}

var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)
var hostPattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)

// ValidID matches the CW1 node-ID rule.
func ValidID(id string) bool { return idPattern.MatchString(id) }

// ValidAddress accepts only https://host:port with no user info, path, query
// or fragment. It is syntax only: an address is never authorisation to contact
// a host; the dialler still verifies the peer certificate.
func ValidAddress(raw string) error {
	if len(raw) > 256 {
		return errors.New("address too long")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if u.Scheme != "https" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return errors.New("address must be https://host:port")
	}
	host, port, err := net.SplitHostPort(u.Host)
	if err != nil {
		return errors.New("address needs host:port")
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return errors.New("invalid port")
	}
	if net.ParseIP(host) == nil && !hostPattern.MatchString(host) {
		return errors.New("invalid host")
	}
	return nil
}

func validate(a Announcement) error {
	if !ValidID(a.ID) {
		return fmt.Errorf("%w: id", ErrInvalid)
	}
	if err := ValidAddress(a.Address); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if a.Incarnation == 0 || a.Sequence == 0 {
		return fmt.Errorf("%w: incarnation and sequence must be positive", ErrInvalid)
	}
	return nil
}

func newer(a Announcement, wm [2]uint64) bool {
	return a.Incarnation > wm[0] || (a.Incarnation == wm[0] && a.Sequence > wm[1])
}

// Accept admits a DIRECT announcement whose sender the transport has already
// authenticated as authenticatedID (from the verified certificate URI SAN,
// never from the JSON body). All checks run before any state changes.
func (t *Table) Accept(a Announcement, authenticatedID string, now time.Time) error {
	if authenticatedID == "" || a.ID != authenticatedID {
		return fmt.Errorf("%w: claimed %q, certificate %q", ErrIdentity, a.ID, authenticatedID)
	}
	if err := validate(a); err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	wm, known := t.watermarks[a.ID]
	if known && !newer(a, wm) {
		return fmt.Errorf("%w: have (%d,%d), got (%d,%d)", ErrReplay, wm[0], wm[1], a.Incarnation, a.Sequence)
	}
	if !known && len(t.watermarks) >= t.max {
		return ErrCapacity
	}
	t.watermarks[a.ID] = [2]uint64{a.Incarnation, a.Sequence}
	t.peers[a.ID] = Peer{Announcement: a, LastSeen: now}
	return nil
}

// Expire removes live entries not refreshed for at least ttl (local time) and
// returns their IDs sorted. Watermarks are retained.
func (t *Table) Expire(now time.Time) []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []string
	for id, p := range t.peers {
		if now.Sub(p.LastSeen) >= t.ttl {
			delete(t.peers, id)
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// Snapshot returns a detached, ID-sorted copy of the live peers.
func (t *Table) Snapshot() []Peer {
	t.mu.RLock()
	out := make([]Peer, 0, len(t.peers))
	for _, p := range t.peers {
		out = append(out, p)
	}
	t.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Get returns one live peer.
func (t *Table) Get(id string) (Peer, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	p, ok := t.peers[id]
	return p, ok
}

// Watermarks returns a detached copy for durable checkpointing.
func (t *Table) Watermarks() map[string][2]uint64 {
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make(map[string][2]uint64, len(t.watermarks))
	for k, v := range t.watermarks {
		out[k] = v
	}
	return out
}

// Restore validates saved watermarks and merges them (keeping the higher of
// two values) before networking starts. It never marks a peer live.
func (t *Table) Restore(saved map[string][2]uint64) error {
	if len(saved) > t.max {
		return fmt.Errorf("%w: %d saved identities > %d", ErrCapacity, len(saved), t.max)
	}
	for id, wm := range saved {
		if !ValidID(id) || wm[0] == 0 || wm[1] == 0 {
			return fmt.Errorf("%w: saved watermark for %q", ErrInvalid, id)
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	merged := make(map[string][2]uint64, len(t.watermarks)+len(saved))
	for k, v := range t.watermarks {
		merged[k] = v
	}
	for k, v := range saved {
		if cur, ok := merged[k]; !ok || v[0] > cur[0] || (v[0] == cur[0] && v[1] > cur[1]) {
			merged[k] = v
		}
	}
	if len(merged) > t.max {
		return fmt.Errorf("%w: merged watermarks exceed %d", ErrCapacity, t.max)
	}
	t.watermarks = merged
	return nil
}

// TTL returns the configured expiry interval.
func (t *Table) TTL() time.Duration { return t.ttl }
