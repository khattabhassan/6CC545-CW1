package app

import (
	"context"
	"crypto/tls"
	"errors"
	pb "example.edu/6cc545/cw1/api/files/v1"
	"example.edu/6cc545/cw1/internal/config"
	"example.edu/6cc545/cw1/internal/events"
	"example.edu/6cc545/cw1/internal/httpapi"
	"example.edu/6cc545/cw1/internal/ipc"
	"example.edu/6cc545/cw1/internal/model"
	"example.edu/6cc545/cw1/internal/rpcfiles"
	"example.edu/6cc545/cw1/internal/state"
	"example.edu/6cc545/cw1/internal/storage"
	"fmt"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

func base(c config.Config, mux *http.ServeMux, hub *eventHub, store *storage.Store, files httpapi.FileStore) *state.Registry {
	reg := state.NewRegistry()
	mux.HandleFunc("/v1/status", httpapi.StatusResource(state.NewStatus()))
	mux.HandleFunc("/v1/peers", httpapi.Peers(reg))
	// Week 7: one store serves the listing, uploads and downloads. The Week 6
	// metadata-only registration is gone: file.added now follows a verified
	// content commit (publishCommitted).
	mux.HandleFunc("/v1/files", httpapi.FileList(store))
	mux.HandleFunc("/v1/files/{name}", httpapi.FileContent(files, func(m storage.Metadata) any {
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

// Wire loads the security material (Week 9) and wires the node.
func Wire(ctx context.Context, c config.Config, mux *http.ServeMux) (func(), error) {
	k, err := loadSecurity(c)
	if err != nil {
		return nil, err
	}
	return wire(ctx, c, mux, k)
}

func wire(ctx context.Context, c config.Config, mux *http.ServeMux, k *securityKit) (func(), error) {
	// The ONE store and the ONE event bus of this node, created before any
	// handler can use them.
	store, baseDir, storeCleanup, e := openStore(ctx, c)
	if e != nil {
		return nil, e
	}
	// Events: plaintext CW1 TCP in the regression lab, mutual TLS in secure mode.
	send := sendEventTCP(c.ID, c.Timeout)
	var peerClient *http.Client
	if k != nil {
		peerClient = newPeerHTTPClient(k, c.Timeout)
		send = sendEventHTTPS(c.ID, peerClient)
	}
	hub, e := newEventHub(ctx, c.ID, c.EventPeers, send)
	if e != nil {
		storeCleanup()
		return nil, e
	}
	if e := hub.AddSlowConsumer(c.DemoSlowConsumer); e != nil {
		hub.Stop()
		storeCleanup()
		return nil, e
	}
	// Week 10 (secure mode with a peer listener): durable state, versions,
	// membership and sync, all prepared BEFORE any listener starts.
	var files httpapi.FileStore = store
	var importer importTarget = store
	var w10 *week10
	fail := func(e error) (func(), error) {
		hub.Stop()
		storeCleanup()
		return nil, e
	}
	if k != nil && c.PeerHTTP != "" {
		if w10, e = prepareWeek10(ctx, c, k, baseDir, store, hub); e != nil {
			return fail(e)
		}
		vs := versionedStore{Store: store, book: w10.book}
		files, importer = vs, vs
	}
	if e = importDir(ctx, importer, c.ImportDir, func(m storage.Metadata) { publishCommitted(hub, m) }); e != nil {
		return fail(e)
	}
	reg := base(c, mux, hub, store, files)
	registerSeedPeers(c, reg)
	if w10 != nil {
		if e = w10.attach(c, reg, peerClient, mux); e != nil {
			return fail(e)
		}
	}
	ipcStop, e := wireIPC(ctx, c, mux, hub)
	if e != nil {
		return fail(e)
	}
	peerStop, e := servePeerHTTP(c, k, hub, store, w10)
	if e != nil {
		ipcStop()
		return fail(e)
	}
	loopsStop := func() {}
	if w10 != nil {
		loopsStop = w10.start(ctx)
	}
	revStop := watchRevocations(ctx, c, k, func() {
		// Drop pooled connections so the next request re-handshakes and is
		// checked against the new list.
		if peerClient != nil {
			peerClient.CloseIdleConnections()
		}
		if w10 != nil {
			w10.sync.closeClients()
		}
	})
	// Shutdown order: transports first (no new inbound events), then the bus,
	// then outbound peer connections, then storage cleanup (only removes an
	// ephemeral directory).
	stopIPC := func() {
		revStop()
		loopsStop() // gossip and sync first: in-flight fetches are cancelled, old files kept
		ipcStop()
		peerStop()
		hub.Stop()
		if peerClient != nil {
			peerClient.CloseIdleConnections()
		}
		storeCleanup()
	}
	if k != nil {
		mux.HandleFunc("/v1/remote-files", httpapi.RemoteFilesWith(reg, c.ID, c.Timeout, secureFetch(k)))
	} else {
		mux.HandleFunc("/v1/remote-files", httpapi.RemoteFiles(reg, c.ID, c.Timeout))
	}
	if c.GRPC == "" {
		return stopIPC, nil
	}
	ln, e := net.Listen("tcp", c.GRPC)
	if e != nil {
		stopIPC()
		return nil, e
	}
	opts := []grpc.ServerOption{grpc.MaxRecvMsgSize(4096), grpc.MaxSendMsgSize(65536)}
	if k != nil {
		// Mutual TLS: no client certificate from the lab CA, no handshake.
		// The interceptor then requires a node identity in that certificate.
		opts = append(opts, grpc.Creds(credentials.NewTLS(k.peerServerTLS)),
			grpc.ChainUnaryInterceptor(rejectRevoked(k.revoked), rpcfiles.RequirePeerIdentity))
	}
	s := grpc.NewServer(opts...)
	pb.RegisterFileServiceServer(s, &rpcfiles.Service{NodeID: c.ID, Catalog: storeCatalog{store}, BindRequester: k != nil})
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

// servePeerHTTP starts the private mutual-TLS peer listener (secure mode
// only). tls.NewListener with RequireAndVerifyClientCert refuses a handshake
// without a trusted client certificate; requirePeer then demands a node
// identity. The listener is never started without TLS.
func servePeerHTTP(c config.Config, k *securityKit, hub *eventHub, store *storage.Store, w10 *week10) (func(), error) {
	if c.PeerHTTP == "" {
		return func() {}, nil
	}
	if k == nil {
		return nil, fmt.Errorf("peer listener requires SECURITY_MODE=required")
	}
	raw, err := net.Listen("tcp", c.PeerHTTP)
	if err != nil {
		return nil, err
	}
	srv := &http.Server{
		Handler:           requirePeer(c, k.revoked, peerMux(c, hub, store, w10)),
		ReadHeaderTimeout: c.Timeout,
		ReadTimeout:       2 * c.Timeout,
		WriteTimeout:      2 * c.Timeout,
		IdleTimeout:       30 * time.Second,
		ErrorLog:          log.New(log.Writer(), "peer-https ", log.LstdFlags),
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if e := srv.Serve(tls.NewListener(raw, k.peerServerTLS)); e != nil && !errors.Is(e, http.ErrServerClosed) {
			log.Printf("peer HTTPS stopped: %v", e)
		}
	}()
	log.Printf("node=%s peer-https=%s ready (mutual TLS required)", c.ID, raw.Addr())
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), c.Timeout)
		defer cancel()
		if srv.Shutdown(ctx) != nil {
			_ = srv.Close()
		}
		<-done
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
	_, grpcPort, _ := net.SplitHostPort(c.GRPC)
	for _, s := range c.PeerSeeds {
		if strings.HasPrefix(s, "https://") {
			// Secure seed (Week 9 Compose): https://node-b:9444 names the
			// peer listener. Same-port convention as above: the peer's gRPC
			// endpoint is the service name plus this node's gRPC port. The
			// ID is still only a candidate; the mTLS call verifies it.
			if grpcPort == "" {
				continue
			}
			u := strings.TrimPrefix(s, "https://")
			h, _, err := net.SplitHostPort(strings.TrimSuffix(u, "/"))
			if err != nil {
				continue
			}
			s = net.JoinHostPort(h, grpcPort)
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
