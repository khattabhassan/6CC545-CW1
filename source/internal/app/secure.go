package app

// Week 9 security wiring. Everything here is used only with
// SECURITY_MODE=required; with "off" the CW1 plaintext lab is unchanged.
//
// Three listeners, three policies (docs/threat-model.md):
//   - client HTTPS API (HTTP_ADDR, 8443): server TLS; JWT reader for
//     GET/HEAD and writer for every other method. Only /healthz is open.
//   - gRPC (GRPC_ADDR, 9443): mutual TLS; the certificate URI identity must
//     equal requester_id.
//   - peer HTTPS (PEER_HTTP_ADDR, 9444): mutual TLS; peer-only routes for
//     event notifications and verified file content (Week 10 transfer).

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	pb "example.edu/6cc545/cw1/api/files/v1"
	"example.edu/6cc545/cw1/internal/config"
	"example.edu/6cc545/cw1/internal/events"
	"example.edu/6cc545/cw1/internal/httpapi"
	"example.edu/6cc545/cw1/internal/ipc"
	"example.edu/6cc545/cw1/internal/model"
	"example.edu/6cc545/cw1/internal/rpcfiles"
	"example.edu/6cc545/cw1/internal/security"
	"example.edu/6cc545/cw1/internal/storage"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

// securityKit holds the loaded, validated security material of one node.
type securityKit struct {
	validator     security.TokenValidator
	apiTLS        *tls.Config // server auth only; callers use JWTs
	peerServerTLS *tls.Config // RequireAndVerifyClientCert
	peerClientTLS *tls.Config // this node's certificate + lab CA
	selfID        string      // URI identity in this node's own certificate
	revoked       *security.RevocationList
}

// maxJWTKeyBytes bounds the key file read; a real key is 32-64 bytes.
const maxJWTKeyBytes = 4096

// loadSecurity reads every file BEFORE any listener opens. Any missing,
// malformed or inconsistent material stops startup (fail closed). Nothing
// secret is logged.
func loadSecurity(c config.Config) (*securityKit, error) {
	if !c.Secure() {
		return nil, nil
	}
	k := &securityKit{validator: security.TokenValidator{Issuer: c.JWTIssuer, Audience: c.JWTAudience}}
	if c.JWTPublicKeyFile != "" {
		// ES256: this node can verify tokens but holds no key that creates them.
		b, err := readBounded(c.JWTPublicKeyFile, maxJWTKeyBytes)
		if err != nil {
			return nil, fmt.Errorf("JWT public key: %w", err)
		}
		if k.validator.PublicKey, err = security.ParseES256PublicKey(b); err != nil {
			return nil, fmt.Errorf("JWT public key: %w", err)
		}
	} else {
		key, err := readBounded(c.JWTKeyFile, maxJWTKeyBytes)
		if err != nil {
			return nil, fmt.Errorf("JWT key: %w", err)
		}
		if len(key) < security.MinKeyBytes {
			return nil, fmt.Errorf("JWT key: %d bytes, need at least %d", len(key), security.MinKeyBytes)
		}
		k.validator.Key = key
	}
	var err error
	if k.revoked, err = security.LoadRevocationList(c.RevocationFile); err != nil {
		return nil, err
	}
	if k.apiTLS, err = security.ServerTLS(c.TLSCertFile, c.TLSKeyFile, c.CAFile, false); err != nil {
		return nil, fmt.Errorf("API TLS: %w", err)
	}
	if k.peerServerTLS, err = security.ServerTLS(c.TLSCertFile, c.TLSKeyFile, c.CAFile, true); err != nil {
		return nil, fmt.Errorf("peer TLS: %w", err)
	}
	// ServerName is a placeholder for ClientTLS's check; every use sets the
	// real dialled host (Clone + ServerName, or http.Transport from the URL).
	if k.peerClientTLS, err = security.ClientTLS(c.TLSCertFile, c.TLSKeyFile, c.CAFile, c.ID); err != nil {
		return nil, fmt.Errorf("peer client TLS: %w", err)
	}
	k.peerClientTLS.ServerName = ""
	// Revoked certificates are refused in every peer handshake, both ways.
	k.revoked.Apply(k.peerServerTLS)
	k.revoked.Apply(k.peerClientTLS)
	// The node must hold the certificate of the identity it claims; otherwise
	// every peer would reject it, or worse, it would act under another name.
	id, err := ownIdentity(k.peerServerTLS)
	if err != nil {
		return nil, err
	}
	if id != c.ID {
		return nil, fmt.Errorf("certificate identity %q does not match NODE_ID %q", id, c.ID)
	}
	if err := k.revoked.Check(k.peerServerTLS.Certificates[0].Leaf); err != nil {
		return nil, fmt.Errorf("this node's own certificate: %w", err)
	}
	k.selfID = id
	return k, nil
}

func readBounded(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("file larger than %d bytes", max)
	}
	return b, nil
}

func ownIdentity(cfg *tls.Config) (string, error) {
	if len(cfg.Certificates) == 0 || len(cfg.Certificates[0].Certificate) == 0 {
		return "", errors.New("no certificate loaded")
	}
	leaf := cfg.Certificates[0].Leaf
	if leaf == nil {
		return "", errors.New("certificate leaf not parsed")
	}
	// Verify our own chain against the CA we trust for peers, so a node never
	// starts with a certificate its peers would refuse.
	chains, err := leaf.Verify(x509.VerifyOptions{Roots: cfg.ClientCAs, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}})
	if err != nil {
		return "", fmt.Errorf("own certificate does not chain to CA_FILE: %w", err)
	}
	return security.PeerIdentity(&tls.ConnectionState{VerifiedChains: chains})
}

// protectAPI is the client API policy. Unknown routes are protected too
// (fail closed): only the exact /healthz path is public.
func protectAPI(v security.TokenValidator, next http.Handler) http.Handler {
	read := security.Require(v, security.RoleReader, next)
	write := security.Require(v, security.RoleWriter, next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/healthz" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
			next.ServeHTTP(w, r)
		case r.Method == http.MethodGet || r.Method == http.MethodHead:
			read.ServeHTTP(w, r)
		default:
			write.ServeHTTP(w, r)
		}
	})
}

type peerCtxKey struct{}

// requirePeer runs next only for a verified mTLS client certificate that
// carries a node identity. The TLS listener already refused connections
// without a trusted certificate; this is the second, per-request check.
func requirePeer(c config.Config, revoked *security.RevocationList, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Checked per request too: a keep-alive connection opened before the
		// revocation must not keep working after it.
		if err := revoked.CheckState(r.TLS); err != nil {
			log.Printf("peer reject path=%s reason=%q", r.URL.Path, err.Error())
			httpapi.ErrorJSON(w, http.StatusForbidden, "certificate_revoked")
			return
		}
		id, err := security.PeerIdentity(r.TLS)
		if err != nil {
			log.Printf("peer reject path=%s reason=%q", r.URL.Path, err.Error())
			httpapi.ErrorJSON(w, http.StatusUnauthorized, "peer_certificate_required")
			return
		}
		// Week 10: enrolled-identity allow-list (ALLOWED_PEERS).
		if !c.PeerAllowed(id) {
			log.Printf("peer reject path=%s identity=%s reason=%q", r.URL.Path, id, "not an enrolled peer")
			httpapi.ErrorJSON(w, http.StatusForbidden, "peer_not_allowed")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), peerCtxKey{}, id)))
	})
}

func peerID(r *http.Request) string { id, _ := r.Context().Value(peerCtxKey{}).(string); return id }

// maxPeerEventBytes bounds one inbound notification body.
const maxPeerEventBytes = 16 << 10

// peerMux holds the routes served only on the mTLS peer listener.
func peerMux(c config.Config, hub *eventHub, store *storage.Store, w10 *week10) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { httpapi.ErrorJSON(w, 404, "not_found") })
	// Event notifications (Week 6) arrive here instead of plaintext TCP. The
	// sender identity is the certificate, so a peer cannot inject events that
	// claim another origin.
	mux.HandleFunc("/v1/peer/events", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			httpapi.ErrorJSON(w, 405, "method_not_allowed")
			return
		}
		var m ipc.Message
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxPeerEventBytes))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&m); err != nil {
			httpapi.ErrorJSON(w, 400, "malformed_message")
			return
		}
		var e events.Event
		if !strings.HasPrefix(m.Text, ipcEventPrefix) || json.Unmarshal([]byte(strings.TrimPrefix(m.Text, ipcEventPrefix)), &e) != nil {
			httpapi.ErrorJSON(w, 400, "not_an_event")
			return
		}
		if id := peerID(r); m.NodeID != id || e.Origin != id {
			log.Printf("peer event rejected: certificate=%s claimed node=%s origin=%s", id, m.NodeID, e.Origin)
			httpapi.ErrorJSON(w, 403, "origin_mismatch")
			return
		}
		hub.HandleInbound(m)
		httpapi.WriteJSON(w, 202, map[string]any{"accepted": true})
	})
	// Verified file content for peers (Week 10 transfer.Fetch). Read-only and
	// served from the same store as the client API, with the digest header so
	// the receiver can check what it commits.
	content := httpapi.FileContent(store, nil)
	mux.HandleFunc("/v1/peer/files/{name}", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			httpapi.ErrorJSON(w, 405, "method_not_allowed")
			return
		}
		content.ServeHTTP(w, r)
	})
	if w10 != nil {
		mux.HandleFunc("/v1/peer/announce", w10.gossip.handleAnnounce)
		mux.HandleFunc("/v1/peer/catalog", func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				w.Header().Set("Allow", http.MethodGet)
				httpapi.ErrorJSON(w, 405, "method_not_allowed")
				return
			}
			httpapi.WriteJSON(w, 200, w10.book.Snapshot())
		})
	}
	return mux
}

// newPeerHTTPClient returns a client that presents this node's certificate,
// verifies the server chain and hostname (the transport sets ServerName from
// the URL), never follows redirects and is bounded by timeout.
func newPeerHTTPClient(k *securityKit, timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			TLSClientConfig:     k.peerClientTLS.Clone(),
			TLSHandshakeTimeout: timeout,
			MaxIdleConnsPerHost: 2,
			IdleConnTimeout:     30 * time.Second,
			ForceAttemptHTTP2:   true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// expectPeer checks, after the TLS handshake, that the server certificate's
// URI identity is the node we meant to reach (hostname verification alone
// would accept any certificate listing that DNS name).
func expectPeer(resp *http.Response, want string) error {
	id, err := security.PeerIdentity(resp.TLS)
	if err != nil {
		return err
	}
	if id != want {
		return fmt.Errorf("%w: server identity %q, expected %q", security.ErrUnauthenticated, id, want)
	}
	return nil
}

// sendEventHTTPS is the secure SendEventFunc: POST over mutual TLS to the
// peer's /v1/peer/events. peer is "host:port" of its PEER_HTTP listener; the
// host is also the expected certificate identity.
func sendEventHTTPS(nodeID string, client *http.Client) SendEventFunc {
	return func(ctx context.Context, peer string, e events.Event) error {
		host, _, err := net.SplitHostPort(peer)
		if err != nil {
			return err
		}
		m, err := encodeForIPC(nodeID, e)
		if err != nil {
			return err
		}
		body, err := json.Marshal(m)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+peer+"/v1/peer/events", bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		if err := expectPeer(resp, host); err != nil {
			return err
		}
		if resp.StatusCode != http.StatusAccepted {
			return fmt.Errorf("peer %s answered %d", peer, resp.StatusCode)
		}
		return nil
	}
}

// secureFetch is the mTLS gRPC metadata call bound to the registered peer ID.
func secureFetch(k *securityKit) func(ctx context.Context, p model.Peer, requester string, t time.Duration) (*pb.ListFilesResponse, error) {
	return func(ctx context.Context, p model.Peer, requester string, t time.Duration) (*pb.ListFilesResponse, error) {
		return rpcfiles.FetchSecure(ctx, p.GRPCAddress, p.ID, requester, t, k.peerClientTLS)
	}
}

// rejectRevoked is the gRPC counterpart of the per-request check in requirePeer.
func rejectRevoked(r *security.RevocationList) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		if p, ok := peer.FromContext(ctx); ok {
			if ti, ok := p.AuthInfo.(credentials.TLSInfo); ok {
				if err := r.CheckState(&ti.State); err != nil {
					log.Printf("grpc reject method=%s reason=%q", info.FullMethod, err.Error())
					return nil, status.Error(codes.PermissionDenied, "certificate revoked")
				}
			}
		}
		return next(ctx, req)
	}
}

// watchRevocations re-reads REVOKED_FILE every 2 s while the node runs. After a
// change it logs the new size and calls dropConns. The returned stop waits.
func watchRevocations(ctx context.Context, c config.Config, k *securityKit, dropConns func()) func() {
	if k == nil || c.RevocationFile == "" {
		return func() {}
	}
	log.Printf("node=%s revocation file=%s revoked=%d", c.ID, c.RevocationFile, k.revoked.Len())
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		k.revoked.Watch(ctx, 2*time.Second, func(n int) {
			log.Printf("node=%s revocation list reloaded revoked=%d", c.ID, n)
			if err := k.revoked.Check(k.peerServerTLS.Certificates[0].Leaf); err != nil {
				// Keep serving local clients; peers now refuse this node.
				log.Printf("node=%s own certificate is revoked: peers will refuse this node until it is re-issued", c.ID)
			}
			dropConns()
		})
	}()
	return func() { cancel(); <-done }
}
