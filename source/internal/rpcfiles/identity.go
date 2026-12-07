package rpcfiles

import (
	"context"
	"log"

	"example.edu/6cc545/cw1/internal/security"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

type peerIDKey struct{}

// identityOf returns the node ID from the VERIFIED certificate chain of a
// gRPC peer (URI SAN spiffe://cw2.local/<id>). A plaintext peer has no
// TLSInfo and therefore no identity.
func identityOf(p *peer.Peer) (string, error) {
	if p == nil {
		return "", security.ErrUnauthenticated
	}
	info, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok {
		return "", security.ErrUnauthenticated
	}
	return security.PeerIdentity(&info.State)
}

// RequirePeerIdentity is the gRPC server interceptor for SECURITY_MODE=required.
// The TLS layer (RequireAndVerifyClientCert) already rejected missing or
// untrusted certificates; this rejects a trusted certificate without a node
// identity and makes the identity available to handlers. Being enrolled is
// authentication only: handlers still check what the identity may do.
func RequirePeerIdentity(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
	p, _ := peer.FromContext(ctx)
	id, err := identityOf(p)
	if err != nil {
		log.Printf("grpc reject method=%s reason=%q", info.FullMethod, err.Error())
		return nil, status.Error(codes.Unauthenticated, "verified peer certificate with a node identity required")
	}
	return next(context.WithValue(ctx, peerIDKey{}, id), req)
}

// PeerIDFromContext returns the identity installed by RequirePeerIdentity.
func PeerIDFromContext(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(peerIDKey{}).(string)
	return id, ok && id != ""
}
