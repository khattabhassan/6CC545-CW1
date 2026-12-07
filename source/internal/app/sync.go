package app

// Week 10 reconciliation (anti-entropy).
//
// A round takes an immutable snapshot of live members and reconciles with at
// most SYNC_WORKERS of them at a time. For one peer:
//  1. GET https://<member>/v1/peer/catalog over mTLS pinned to the member's
//     certificate identity, with a finite deadline and a bounded body;
//  2. syncstate.Plan against a stable local snapshot (malformed list: whole
//     exchange rejected; equivocation: that name quarantined, others go on);
//  3. for each proposed winner: take the per-name lock, re-read the CURRENT
//     local version and drop the proposal if it no longer wins, then
//     transfer.Fetch (verified bytes committed through Store.Put), then
//     install the winner's version, then release; finally publish file.synced.
// Rounds run every SYNC_INTERVAL and immediately after an inbound peer
// notification, so a dropped notification is repaired by the next round.
// An unreachable peer is backed off exponentially (capped).

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"example.edu/6cc545/cw1/internal/config"
	"example.edu/6cc545/cw1/internal/membership"
	"example.edu/6cc545/cw1/internal/security"
	"example.edu/6cc545/cw1/internal/storage"
	"example.edu/6cc545/cw1/internal/syncstate"
	"example.edu/6cc545/cw1/internal/transfer"
)

// TopicFileSynced is published locally after a remote winner is committed.
// It is not forwarded to peers (they reconcile from catalogues).
const TopicFileSynced = "file.synced"

const (
	maxCatalogBytes = 4 << 20
	maxBackoff      = 30 * time.Second
)

type syncStats struct {
	Rounds, Fetched, FetchFailed, Stale, Equivocations, CatalogFailures atomic.Int64
	Deleted, ConflictCopies                                             atomic.Int64
}

type syncer struct {
	c     config.Config
	k     *securityKit
	book  *versionBook
	store *storage.Store
	table *membership.Table
	hub   *eventHub
	kick  chan struct{}
	stats syncStats

	cmu     sync.Mutex
	clients map[string]*http.Client // pinned per member identity

	bmu     sync.Mutex
	backoff map[string]backoffState
}

type backoffState struct {
	failures int
	until    time.Time
}

func newSyncer(c config.Config, k *securityKit, book *versionBook, store *storage.Store, table *membership.Table, hub *eventHub) *syncer {
	return &syncer{c: c, k: k, book: book, store: store, table: table, hub: hub, kick: make(chan struct{}, 1),
		clients: map[string]*http.Client{}, backoff: map[string]backoffState{}}
}

// Kick requests a round soon (non-blocking; coalesces).
func (s *syncer) Kick() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// clientFor returns an mTLS client that accepts ONLY a server whose verified
// certificate carries identity id (hostname verification still applies).
// Deadlines come from each request's context.
func (s *syncer) clientFor(id string) *http.Client {
	s.cmu.Lock()
	defer s.cmu.Unlock()
	if c, ok := s.clients[id]; ok {
		return c
	}
	cfg := s.k.peerClientTLS.Clone()
	revocationCheck := cfg.VerifyConnection // keep the revocation check
	cfg.VerifyConnection = func(cs tls.ConnectionState) error {
		if revocationCheck != nil {
			if err := revocationCheck(cs); err != nil {
				return err
			}
		}
		got, err := security.PeerIdentity(&cs)
		if err != nil {
			return err
		}
		if got != id {
			return fmt.Errorf("%w: server identity %q, expected %q", security.ErrUnauthenticated, got, id)
		}
		return nil
	}
	c := &http.Client{
		Transport:     &http.Transport{TLSClientConfig: cfg, TLSHandshakeTimeout: s.c.Timeout, MaxIdleConnsPerHost: 2, IdleConnTimeout: 30 * time.Second, ForceAttemptHTTP2: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	s.clients[id] = c
	return c
}

func (s *syncer) closeClients() {
	s.cmu.Lock()
	defer s.cmu.Unlock()
	for _, c := range s.clients {
		c.CloseIdleConnections()
	}
}

func (s *syncer) run(ctx context.Context) {
	_, _, interval, _ := s.c.SyncTiming()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.kick:
		case <-s.hub.Notices():
		}
		s.round(ctx)
	}
}

// round reconciles with every live, non-backed-off member, bounded by workers.
func (s *syncer) round(ctx context.Context) {
	s.stats.Rounds.Add(1)
	_, _, _, workers := s.c.SyncTiming()
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	for _, p := range s.table.Snapshot() {
		if !s.due(p.ID) {
			continue
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return
		}
		wg.Add(1)
		go func(p membership.Peer) {
			defer wg.Done()
			defer func() { <-sem }()
			s.result(p.ID, s.reconcilePeer(ctx, p))
		}(p)
	}
	wg.Wait()
}

func (s *syncer) due(id string) bool {
	s.bmu.Lock()
	defer s.bmu.Unlock()
	return time.Now().After(s.backoff[id].until)
}

func (s *syncer) result(id string, err error) {
	s.bmu.Lock()
	defer s.bmu.Unlock()
	if err == nil {
		delete(s.backoff, id)
		return
	}
	b := s.backoff[id]
	b.failures++
	_, _, interval, _ := s.c.SyncTiming()
	d := interval << min(b.failures, 6)
	if d > maxBackoff {
		d = maxBackoff
	}
	b.until = time.Now().Add(d)
	s.backoff[id] = b
	log.Printf("node=%s sync peer=%s failed (%d in a row, retry in %v): %v", s.c.ID, id, b.failures, d, err)
}

// fetchCatalog reads the member's versioned catalogue over pinned mTLS.
func (s *syncer) fetchCatalog(ctx context.Context, p membership.Peer) ([]syncstate.Versioned, error) {
	ctx, cancel := context.WithTimeout(ctx, s.c.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.Address+"/v1/peer/catalog", nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.clientFor(p.ID).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("catalog: %s", resp.Status)
	}
	var list []syncstate.Versioned
	dec := json.NewDecoder(io.LimitReader(resp.Body, maxCatalogBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&list); err != nil {
		return nil, fmt.Errorf("catalog: %w", err)
	}
	return list, nil
}

func (s *syncer) reconcilePeer(ctx context.Context, p membership.Peer) error {
	remote, err := s.fetchCatalog(ctx, p)
	if err != nil {
		s.stats.CatalogFailures.Add(1)
		return err
	}
	plan, perr := syncstate.Plan(s.book.Snapshot(), remote)
	if plan == nil && perr != nil {
		s.stats.CatalogFailures.Add(1)
		return fmt.Errorf("catalog rejected: %w", perr)
	}
	for _, rv := range remote {
		s.book.observe(rv)
		if cur, ok := s.book.Get(rv.Name); ok {
			if _, err := syncstate.Compare(rv, cur); errors.Is(err, syncstate.ErrEquivocation) {
				s.stats.Equivocations.Add(1)
				if s.book.quarantine(rv.Name, fmt.Sprintf("peer %s: %v", p.ID, err)) {
					log.Printf("node=%s sync QUARANTINE name=%s peer=%s: %v", s.c.ID, rv.Name, p.ID, err)
				}
			}
		}
	}
	var firstErr error
	for _, w := range plan {
		if err := s.apply(ctx, p, w); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// transferTimeout bounds one file's lock + fetch + commit.
func (s *syncer) transferTimeout() time.Duration { return 4 * s.c.Timeout }

// apply commits one remote winner under the per-name ownership protocol. If
// the winner beat a CONCURRENT local version (same version number, so neither
// writer had seen the other) with different content, the losing bytes are kept
// as <name>.conflict-<loser>, a normal new file that syncs everywhere.
func (s *syncer) apply(ctx context.Context, p membership.Peer, w syncstate.Versioned) error {
	if s.book.isQuarantined(w.Name) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, s.transferTimeout())
	defer cancel()
	loser, loserBytes, err := s.applyLocked(ctx, p, w)
	if err != nil || loserBytes == nil {
		return err
	}
	// The name lock is released: the copy is an ordinary local write of
	// another name, so it takes that name's lock itself.
	name, ok := conflictName(w.Name, loser.WriterID)
	if !ok {
		log.Printf("node=%s sync %s: conflict copy name too long; losing version %d by %s not kept", s.c.ID, w.Name, loser.Version, loser.WriterID)
		return nil
	}
	if cur, ok := s.book.Get(name); ok && !cur.Deleted && cur.SHA256 == loser.SHA256 {
		return nil // already kept (by this node or synced from another)
	}
	m, err := versionedStore{Store: s.store, book: s.book}.Put(ctx, name, bytes.NewReader(loserBytes), int64(len(loserBytes)), loser.SHA256)
	if err != nil {
		return fmt.Errorf("conflict copy %s: %w", name, err)
	}
	s.stats.ConflictCopies.Add(1)
	log.Printf("node=%s sync CONFLICT name=%s winner=v%d/%s loser=v%d/%s kept_as=%s", s.c.ID, w.Name, w.Version, w.WriterID, loser.Version, loser.WriterID, name)
	publishCommitted(s.hub, m)
	return nil
}

// applyLocked does the part of apply that holds the name lock. It returns the
// losing local record and its bytes when a concurrent version was replaced.
func (s *syncer) applyLocked(ctx context.Context, p membership.Peer, w syncstate.Versioned) (syncstate.Versioned, []byte, error) {
	unlock, err := s.book.lock(ctx, w.Name)
	if err != nil {
		return syncstate.Versioned{}, nil, fmt.Errorf("%s: waiting for ownership: %w", w.Name, err)
	}
	defer unlock()
	// Re-check while holding ownership: a local write or another peer's
	// commit may have happened since the plan was made.
	cur, had := s.book.Get(w.Name)
	if had {
		if c, err := syncstate.Compare(w, cur); err != nil || c <= 0 {
			s.stats.Stale.Add(1)
			return syncstate.Versioned{}, nil, nil
		}
	}
	if w.Deleted {
		// A tombstone: no content to fetch. Record it, then remove the bytes
		// (the same order as a local delete).
		if err := s.book.commit(w); err != nil {
			return syncstate.Versioned{}, nil, err
		}
		if err := s.store.Delete(ctx, w.Name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return syncstate.Versioned{}, nil, err
		}
		s.stats.Deleted.Add(1)
		log.Printf("node=%s sync deleted name=%s version=%d writer=%s from=%s", s.c.ID, w.Name, w.Version, w.WriterID, p.ID)
		return syncstate.Versioned{}, nil, nil
	}
	var loserBytes []byte
	if had && !cur.Deleted && cur.Version == w.Version && cur.SHA256 != w.SHA256 {
		if rc, _, err := s.store.Open(w.Name); err == nil {
			loserBytes, _ = io.ReadAll(rc)
			rc.Close()
		}
	}
	u, err := url.Parse(p.Address)
	if err != nil {
		return syncstate.Versioned{}, nil, err
	}
	_, err = transfer.Fetch(ctx, s.clientFor(p.ID), s.store, transfer.Request{
		URL: p.Address + "/v1/peer/files/" + url.PathEscape(w.Name), AllowedHost: u.Host,
		Name: w.Name, Size: w.Size, SHA256: w.SHA256,
	})
	if err != nil {
		s.stats.FetchFailed.Add(1)
		return syncstate.Versioned{}, nil, fmt.Errorf("fetch %s v%d/%s: %w", w.Name, w.Version, w.WriterID, err)
	}
	// Bytes are committed: only now install the winner's version.
	if err := s.book.commit(w); err != nil {
		log.Printf("node=%s sync %s: %v", s.c.ID, w.Name, err)
	}
	s.stats.Fetched.Add(1)
	log.Printf("node=%s sync committed name=%s version=%d writer=%s from=%s sha256=%s", s.c.ID, w.Name, w.Version, w.WriterID, p.ID, w.SHA256)
	_, _, _ = s.hub.Publish(TopicFileSynced, w.Name)
	return cur, loserBytes, nil
}

// View is the /v1/sync diagnostic document.
func (s *syncer) View() map[string]any {
	s.bmu.Lock()
	back := map[string]string{}
	for id, b := range s.backoff {
		if d := time.Until(b.until); d > 0 {
			back[id] = d.Round(time.Millisecond).String()
		}
	}
	s.bmu.Unlock()
	_, _, interval, workers := s.c.SyncTiming()
	return map[string]any{
		"node_id":     s.c.ID,
		"catalog":     s.book.Snapshot(),
		"quarantined": s.book.Quarantined(),
		"backoff":     back,
		"policy":      fmt.Sprintf("interval %v, %d workers, per-file deadline %v, order (version, writer_id); concurrent losers kept as <name>.conflict-<writer>; deletes are tombstones", interval, workers, s.transferTimeout()),
		"stats": map[string]int64{
			"rounds": s.stats.Rounds.Load(), "fetched": s.stats.Fetched.Load(), "fetch_failed": s.stats.FetchFailed.Load(),
			"stale_proposals": s.stats.Stale.Load(), "equivocations": s.stats.Equivocations.Load(), "catalog_failures": s.stats.CatalogFailures.Load(), "deleted": s.stats.Deleted.Load(), "conflict_copies": s.stats.ConflictCopies.Load(),
		},
	}
}
