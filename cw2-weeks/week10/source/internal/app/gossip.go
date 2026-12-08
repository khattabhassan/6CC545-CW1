package app

// Week 10 authenticated membership over the mTLS peer listener.
//
// POST /v1/peer/announce  body: {"announcement": {...}, "candidates": ["https://node-c:9444"]}
//   - at most 64 KiB, unknown fields rejected, at most 32 candidates;
//   - the sender's identity is its VERIFIED certificate URI, never the body:
//     announcement.id must equal it (membership.ErrIdentity -> 403);
//   - the identity must be on the allow-list (403);
//   - (incarnation, sequence) must be newer than the durable watermark
//     (membership.ErrReplay -> 409);
//   - the reply carries the receiver's own announcement, which the caller
//     accepts under the receiver's verified certificate identity.
// Candidates are third-party addresses: they are only remembered (bounded)
// and contacted directly later; they never become members by hearsay.
// Liveness uses the receiver's local clock (membership.Table).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"example.edu/6cc545/cw1/internal/config"
	"example.edu/6cc545/cw1/internal/httpapi"
	"example.edu/6cc545/cw1/internal/membership"
	"example.edu/6cc545/cw1/internal/model"
	"example.edu/6cc545/cw1/internal/security"
	"example.edu/6cc545/cw1/internal/state"
)

const (
	maxAnnounceBytes = 64 << 10
	maxCandidates    = 32
	maxMembers       = 128
)

type announceBody struct {
	Announcement membership.Announcement `json:"announcement"`
	Candidates   []string                `json:"candidates,omitempty"`
}

type gossipStats struct {
	Accepted         atomic.Int64
	ReplayRejected   atomic.Int64
	IdentityRejected atomic.Int64
	NotAllowed       atomic.Int64
	Invalid          atomic.Int64
	SendFailures     atomic.Int64
}

type gossiper struct {
	c           config.Config
	table       *membership.Table
	dir         string // durable state directory
	incarnation uint64
	seq         atomic.Uint64
	self        string // own advertised peer URL
	seeds       []string
	reg         *state.Registry
	client      *http.Client // unpinned: identity is read from the handshake
	now         func() time.Time

	wmMu sync.Mutex // serialises watermark persistence

	cmu        sync.Mutex
	candidates map[string]struct{}

	stats gossipStats
}

// newGossiper restores durable watermarks and bumps the incarnation BEFORE
// any announcement can be produced.
func newGossiper(c config.Config, dir string, fresh bool, reg *state.Registry, client *http.Client) (*gossiper, error) {
	_, ttl, _, _ := c.SyncTiming()
	t, err := membership.New(maxMembers, ttl)
	if err != nil {
		return nil, err
	}
	wm, err := loadWatermarks(dir)
	if err != nil {
		return nil, err
	}
	if err := t.Restore(wm); err != nil {
		return nil, fmt.Errorf("state: watermarks: %w", err)
	}
	inc, err := bumpIncarnation(dir, fresh, c.ID)
	if err != nil {
		return nil, err
	}
	self := c.PeerHTTPAdvertise
	if self == "" {
		self = "https://" + c.PeerHTTP // local runs: the listen address is reachable
	}
	g := &gossiper{c: c, table: t, dir: dir, incarnation: inc, self: self, reg: reg, client: client,
		now: time.Now, candidates: map[string]struct{}{}}
	for _, s := range c.PeerSeeds {
		if membership.ValidAddress(s) == nil && s != self {
			g.seeds = append(g.seeds, s)
		}
	}
	log.Printf("node=%s membership incarnation=%d restored_watermarks=%d seeds=%v", c.ID, inc, len(wm), g.seeds)
	return g, nil
}

// announcement produces the next own announcement (sequence strictly increasing).
func (g *gossiper) announcement() membership.Announcement {
	return membership.Announcement{ID: g.c.ID, Address: g.self, Incarnation: g.incarnation, Sequence: g.seq.Add(1)}
}

// accept admits a direct announcement from authenticated id and persists the
// new watermark before returning.
func (g *gossiper) accept(a membership.Announcement, id string) error {
	if !g.c.PeerAllowed(id) {
		g.stats.NotAllowed.Add(1)
		return fmt.Errorf("%w: %q is not an enrolled peer", membership.ErrIdentity, id)
	}
	if id == g.c.ID {
		return fmt.Errorf("%w: announcement from own identity", membership.ErrIdentity)
	}
	_, wasLive := g.table.Get(id)
	if err := g.table.Accept(a, id, g.now()); err != nil {
		switch {
		case errors.Is(err, membership.ErrReplay):
			g.stats.ReplayRejected.Add(1)
		case errors.Is(err, membership.ErrIdentity):
			g.stats.IdentityRejected.Add(1)
		default:
			g.stats.Invalid.Add(1)
		}
		return err
	}
	g.stats.Accepted.Add(1)
	g.wmMu.Lock()
	err := saveWatermarks(g.dir, g.table.Watermarks())
	g.wmMu.Unlock()
	if err != nil {
		log.Printf("node=%s watermark persist failed: %v", g.c.ID, err)
	}
	if !wasLive {
		log.Printf("node=%s membership join id=%s address=%s incarnation=%d sequence=%d", g.c.ID, a.ID, a.Address, a.Incarnation, a.Sequence)
		g.registerForRemoteFiles(a)
	}
	g.dropCandidate(a.Address)
	return nil
}

// registerForRemoteFiles makes an authenticated member usable by the CW1
// /v1/remote-files route (gRPC on the same host, this node's gRPC port).
func (g *gossiper) registerForRemoteFiles(a membership.Announcement) {
	_, grpcPort, err := net.SplitHostPort(g.c.GRPC)
	if err != nil || grpcPort == "" {
		return
	}
	u, err := url.Parse(a.Address)
	if err != nil {
		return
	}
	_, httpPort, _ := net.SplitHostPort(g.c.HTTP)
	host := u.Hostname()
	p := model.Peer{ID: a.ID, HTTPAddress: net.JoinHostPort(host, httpPort), GRPCAddress: net.JoinHostPort(host, grpcPort), Status: "online"}
	_ = g.reg.Add(p) // duplicate (already a seed) is fine
}

func (g *gossiper) addCandidates(list []string) {
	g.cmu.Lock()
	defer g.cmu.Unlock()
	for _, a := range list {
		if len(g.candidates) >= maxCandidates {
			return
		}
		if a == g.self || membership.ValidAddress(a) != nil {
			continue
		}
		g.candidates[a] = struct{}{}
	}
}

func (g *gossiper) dropCandidate(a string) {
	g.cmu.Lock()
	delete(g.candidates, a)
	g.cmu.Unlock()
}

func (g *gossiper) candidateList() []string {
	g.cmu.Lock()
	defer g.cmu.Unlock()
	out := make([]string, 0, len(g.candidates))
	for a := range g.candidates {
		out = append(out, a)
	}
	sort.Strings(out)
	return out
}

func (g *gossiper) memberAddresses() []string {
	var out []string
	for _, p := range g.table.Snapshot() {
		out = append(out, p.Address)
	}
	return out
}

// handleAnnounce is the peer-listener route (requirePeer already ran).
func (g *gossiper) handleAnnounce(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		httpapi.ErrorJSON(w, 405, "method_not_allowed")
		return
	}
	var body announceBody
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAnnounceBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || dec.More() {
		g.stats.Invalid.Add(1)
		httpapi.ErrorJSON(w, 400, "malformed_announcement")
		return
	}
	if len(body.Candidates) > maxCandidates {
		g.stats.Invalid.Add(1)
		httpapi.ErrorJSON(w, 400, "too_many_candidates")
		return
	}
	id := peerID(r)
	if err := g.accept(body.Announcement, id); err != nil {
		code, label := 400, "invalid_announcement"
		switch {
		case errors.Is(err, membership.ErrIdentity):
			code, label = 403, "identity_mismatch"
		case errors.Is(err, membership.ErrReplay):
			code, label = 409, "stale_announcement"
		case errors.Is(err, membership.ErrCapacity):
			code, label = 503, "membership_full"
		}
		log.Printf("node=%s announce rejected certificate=%s claimed=%s status=%d reason=%q", g.c.ID, id, body.Announcement.ID, code, err.Error())
		httpapi.ErrorJSON(w, code, label)
		return
	}
	g.addCandidates(body.Candidates)
	httpapi.WriteJSON(w, 200, announceBody{Announcement: g.announcement(), Candidates: g.memberAddresses()})
}

// announceTo sends one announcement and accepts the reply under the
// server's verified certificate identity.
func (g *gossiper) announceTo(ctx context.Context, target string) error {
	ctx, cancel := context.WithTimeout(ctx, g.c.Timeout)
	defer cancel()
	body, _ := json.Marshal(announceBody{Announcement: g.announcement(), Candidates: g.memberAddresses()})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target+"/v1/peer/announce", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := g.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	id, err := security.PeerIdentity(resp.TLS)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("peer %s (%s) answered %d", target, id, resp.StatusCode)
	}
	var reply announceBody
	dec := json.NewDecoder(io.LimitReader(resp.Body, maxAnnounceBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&reply); err != nil || len(reply.Candidates) > maxCandidates {
		return fmt.Errorf("peer %s: malformed reply", id)
	}
	if err := g.accept(reply.Announcement, id); err != nil && !errors.Is(err, membership.ErrReplay) {
		return err
	}
	g.addCandidates(reply.Candidates)
	return nil
}

// run is the gossip loop: expire by local time, then announce to seeds,
// candidates and live members. Seeds are bootstrap hints only; once members
// are known, losing a seed does not matter.
func (g *gossiper) run(ctx context.Context) {
	interval, _, _, _ := g.c.SyncTiming()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		for _, id := range g.table.Expire(g.now()) {
			log.Printf("node=%s membership expire id=%s (no announcement for %v, local clock)", g.c.ID, id, g.table.TTL())
		}
		targets := map[string]struct{}{}
		for _, list := range [][]string{g.seeds, g.candidateList(), g.memberAddresses()} {
			for _, a := range list {
				if a != g.self {
					targets[a] = struct{}{}
				}
			}
		}
		var wg sync.WaitGroup
		for a := range targets {
			wg.Add(1)
			go func(a string) {
				defer wg.Done()
				if err := g.announceTo(ctx, a); err != nil && ctx.Err() == nil {
					g.stats.SendFailures.Add(1)
				}
			}(a)
		}
		wg.Wait()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

type memberView struct {
	ID          string `json:"id"`
	Address     string `json:"address"`
	Incarnation uint64 `json:"incarnation"`
	Sequence    uint64 `json:"sequence"`
	LastSeenMS  int64  `json:"last_seen_ms_ago"`
}

// View is the /v1/membership diagnostic document.
func (g *gossiper) View() map[string]any {
	now := g.now()
	live := []memberView{}
	for _, p := range g.table.Snapshot() {
		live = append(live, memberView{p.ID, p.Address, p.Incarnation, p.Sequence, now.Sub(p.LastSeen).Milliseconds()})
	}
	return map[string]any{
		"node_id":    g.c.ID,
		"self":       map[string]any{"address": g.self, "incarnation": g.incarnation, "sequence": g.seq.Load()},
		"live":       live,
		"watermarks": g.table.Watermarks(),
		"candidates": g.candidateList(),
		"ttl":        g.table.TTL().String(),
		"stats": map[string]int64{
			"accepted": g.stats.Accepted.Load(), "replay_rejected": g.stats.ReplayRejected.Load(),
			"identity_rejected": g.stats.IdentityRejected.Load(), "not_allowed": g.stats.NotAllowed.Load(),
			"invalid": g.stats.Invalid.Load(), "send_failures": g.stats.SendFailures.Load(),
		},
	}
}
