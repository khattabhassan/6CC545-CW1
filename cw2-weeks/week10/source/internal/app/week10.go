package app

import (
	"context"
	"log"
	"net/http"
	"sync"

	"example.edu/6cc545/cw1/internal/config"
	"example.edu/6cc545/cw1/internal/httpapi"
	"example.edu/6cc545/cw1/internal/state"
	"example.edu/6cc545/cw1/internal/storage"
)

// week10 owns the membership and synchronisation components of one node.
// Lifecycle: prepare (state + versions, before listeners) -> attach
// (incarnation bump, routes) -> start (loops, after listeners) -> stop
// (loops first, before the transports they use).
type week10 struct {
	k      *securityKit
	dir    string
	fresh  bool
	book   *versionBook
	store  *storage.Store
	hub    *eventHub
	gossip *gossiper
	sync   *syncer
}

func prepareWeek10(ctx context.Context, c config.Config, k *securityKit, baseDir string, store *storage.Store, hub *eventHub) (*week10, error) {
	dir, fresh, err := stateDir(baseDir)
	if err != nil {
		return nil, err
	}
	book, err := newVersionBook(c.ID, dir)
	if err != nil {
		return nil, err
	}
	if err := book.repair(ctx, store); err != nil {
		return nil, err
	}
	return &week10{k: k, dir: dir, fresh: fresh, book: book, store: store, hub: hub}, nil
}

// attach restores watermarks, durably bumps the incarnation and registers
// the diagnostic API routes (protected by the JWT policy like every route).
func (w *week10) attach(c config.Config, reg *state.Registry, client *http.Client, mux *http.ServeMux) error {
	g, err := newGossiper(c, w.dir, w.fresh, reg, client)
	if err != nil {
		return err
	}
	w.gossip = g
	w.sync = newSyncer(c, w.k, w.book, w.store, g.table, w.hub)
	get := func(view func() map[string]any) http.HandlerFunc {
		return func(rw http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				rw.Header().Set("Allow", http.MethodGet)
				httpapi.ErrorJSON(rw, 405, "method_not_allowed")
				return
			}
			httpapi.WriteJSON(rw, 200, view())
		}
	}
	mux.HandleFunc("/v1/membership", get(g.View))
	mux.HandleFunc("/v1/sync", get(w.sync.View))
	return nil
}

func (w *week10) start(ctx context.Context) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); w.gossip.run(ctx) }()
	go func() { defer wg.Done(); w.sync.run(ctx) }()
	return func() {
		cancel()
		wg.Wait() // every in-flight announce/fetch has a context deadline
		w.sync.closeClients()
		w.gossip.wmMu.Lock()
		if err := saveWatermarks(w.dir, w.gossip.table.Watermarks()); err != nil {
			log.Printf("node=%s final watermark save: %v", w.gossip.c.ID, err)
		}
		w.gossip.wmMu.Unlock()
	}
}
