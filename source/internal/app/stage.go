package app

import (
	"context"
	pb "example.edu/6cc545/cw1/api/files/v1"
	"example.edu/6cc545/cw1/internal/config"
	"example.edu/6cc545/cw1/internal/events"
	"example.edu/6cc545/cw1/internal/httpapi"
	"example.edu/6cc545/cw1/internal/ipc"
	"example.edu/6cc545/cw1/internal/model"
	"example.edu/6cc545/cw1/internal/rpcfiles"
	"example.edu/6cc545/cw1/internal/state"
	"example.edu/6cc545/cw1/internal/storage"
	"google.golang.org/grpc"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

func base(c config.Config, mux *http.ServeMux, hub *eventHub, store *storage.Store) *state.Registry {
	reg := state.NewRegistry()
	mux.HandleFunc("/v1/status", httpapi.StatusResource(state.NewStatus()))
	mux.HandleFunc("/v1/peers", httpapi.Peers(reg))
	// Week 7: one store serves the listing, uploads and downloads. The Week 6
	// metadata-only registration is gone: file.added now follows a verified
	// content commit (publishCommitted).
	mux.HandleFunc("/v1/files", httpapi.FileList(store))
	mux.HandleFunc("/v1/files/{name}", httpapi.FileContent(store, func(m storage.Metadata) any {
		return publishCommitted(hub, m)
	}))
	mux.HandleFunc("/v1/events", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			httpapi.ErrorJSON(w, 405, "method_not_allowed")
			return
		}
		httpapi.WriteJSON(w, 200, hub.Stats())
	})
	return reg
}

// publishCommitted runs AFTER Store.Put succeeded. A dropped or failed
// notification is reported, but the committed file is kept: reconciliation
// repairs missed notifications.
func publishCommitted(hub *eventHub, m storage.Metadata) map[string]any {
	e, d, err := hub.Publish(TopicFileAdded, m.Name)
	out := map[string]any{"id": e.ID, "kind": e.Kind, "delivered": d.Delivered, "dropped": d.Dropped}
	if err != nil {
		out["error"] = err.Error()
	}
	return out
}

// sendEventTCP adapts the CW1 TCP request/ack transport to events.Forward.
// It is plaintext and limited to the closed loopback lab until Week 9.
func sendEventTCP(nodeID string, timeout time.Duration) SendEventFunc {
	return func(ctx context.Context, peer string, e events.Event) error {
		m, err := encodeForIPC(nodeID, e)
		if err != nil {
			return err
		}
		_, err = ipc.SendTCP(ctx, peer, m, timeout)
		return err
	}
}

// Socket setup/ownership is supplied; core protocol functions are student work.
func wireIPC(ctx context.Context, c config.Config, mux *http.ServeMux, hub *eventHub) (func(), error) {
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	var closers []io.Closer
	inbox := state.NewInbox()
	// Event notifications from peers go to the hub; other messages to the inbox.
	record := func(m ipc.Message) {
		if !hub.HandleInbound(m) {
			inbox.Record(m)
		}
	}
	mux.HandleFunc("/v1/messages", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			httpapi.ErrorJSON(w, 405, "method_not_allowed")
			return
		}
		httpapi.WriteJSON(w, 200, inbox.Snapshot())
	})
	cleanup := func() {
		cancel()
		for _, x := range closers {
			_ = x.Close()
		}
		wg.Wait()
	}
	if c.TCP != "" {
		ln, e := net.Listen("tcp", c.TCP)
		if e != nil {
			cleanup()
			return nil, e
		}
		closers = append(closers, ln)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if e := ipc.ServeTCP(ctx, ln, c.ID, c.Timeout, record); e != nil && ctx.Err() == nil {
				log.Printf("TCP service stopped: %v", e)
			}
		}()
	}
	if c.UDP != "" {
		a, e := net.ResolveUDPAddr("udp", c.UDP)
		if e != nil {
			cleanup()
			return nil, e
		}
		s, e := net.ListenUDP("udp", a)
		if e != nil {
			cleanup()
			return nil, e
		}
		closers = append(closers, s)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if e := ipc.ServeUDP(ctx, s, c.ID, c.Timeout, record); e != nil && ctx.Err() == nil {
				log.Printf("UDP service stopped: %v", e)
			}
		}()
	}
	return cleanup, nil
}

func CheckStage(c config.Config) error { return nil }
func Wire(ctx context.Context, c config.Config, mux *http.ServeMux) (func(), error) {
	// The ONE store and the ONE event bus of this node, created before any
	// handler can use them.
	store, storeCleanup, e := openStore(ctx, c)
	if e != nil {
		return nil, e
	}
	hub, e := newEventHub(ctx, c.ID, c.EventPeers, sendEventTCP(c.ID, c.Timeout))
	if e != nil {
		storeCleanup()
		return nil, e
	}
	if e = importDir(ctx, store, c.ImportDir, func(m storage.Metadata) { publishCommitted(hub, m) }); e != nil {
		hub.Stop()
		storeCleanup()
		return nil, e
	}
	reg := base(c, mux, hub, store)
	registerSeedPeers(c, reg)
	ipcStop, e := wireIPC(ctx, c, mux, hub)
	if e != nil {
		hub.Stop()
		storeCleanup()
		return nil, e
	}
	// Shutdown order: transports first (no new inbound events), then the bus,
	// then storage cleanup (only removes an ephemeral directory).
	stopIPC := func() { ipcStop(); hub.Stop(); storeCleanup() }
	mux.HandleFunc("/v1/remote-files", httpapi.RemoteFiles(reg, c.ID, c.Timeout))
	if c.GRPC == "" {
		return stopIPC, nil
	}
	ln, e := net.Listen("tcp", c.GRPC)
	if e != nil {
		stopIPC()
		return nil, e
	}
	s := grpc.NewServer(grpc.MaxRecvMsgSize(4096), grpc.MaxSendMsgSize(65536))
	pb.RegisterFileServiceServer(s, &rpcfiles.Service{NodeID: c.ID, Catalog: storeCatalog{store}})
	done := make(chan struct{})
	go func() {
		defer close(done)
		if e := s.Serve(ln); e != nil && ctx.Err() == nil {
			log.Printf("gRPC stopped: %v", e)
		}
	}()
	return func() {
		stopped := make(chan struct{})
		go func() { s.GracefulStop(); close(stopped) }()
		select {
		case <-stopped:
		case <-time.After(c.Timeout):
			s.Stop()
			<-stopped
		}
		_ = ln.Close()
		<-done
		stopIPC()
	}, nil
}

// registerSeedPeers adds Week 8 gRPC seeds ("node-b:9090") to the CW1 registry
// so /v1/remote-files?peer_id=node-b works across containers. The ID is taken
// from the service name and is only a candidate: the RPC reply carries the
// peer's own node_id, which the caller can compare. All nodes use the same
// internal HTTP port, so the HTTP address is the service name plus this node's
// HTTP port. Week 10 replaces this with authenticated membership.
func registerSeedPeers(c config.Config, reg *state.Registry) {
	_, httpPort, _ := net.SplitHostPort(c.HTTP)
	for _, s := range c.PeerSeeds {
		if strings.HasPrefix(s, "https://") {
			continue // Week 10 peer-HTTPS seeds are handled by gossip
		}
		host, _, err := net.SplitHostPort(s)
		if err != nil || !config.ValidID(host) || host == c.ID {
			continue
		}
		p := model.Peer{ID: host, HTTPAddress: net.JoinHostPort(host, httpPort), GRPCAddress: s, Status: "unknown"}
		if err := reg.Add(p); err != nil {
			log.Printf("node=%s seed %s not registered: %v", c.ID, s, err)
		}
	}
}
