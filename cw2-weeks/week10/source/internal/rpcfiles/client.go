package rpcfiles

import (
	"context"
	"crypto/tls"
	pb "example.edu/6cc545/cw1/api/files/v1"
	"example.edu/6cc545/cw1/internal/config"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"net"
	"time"
)

// Fetch asks the node at address for its file metadata over the CW1
// plaintext channel (SECURITY_MODE=off, regression scope only). The RPC does
// the real network I/O; creating the client connection object does NOT prove
// the server is reachable.
func Fetch(ctx context.Context, address, requester string, timeout time.Duration) (*pb.ListFilesResponse, error) {
	// Unencrypted ONLY because CW1 is a closed loopback teaching setup.
	return fetch(ctx, address, requester, timeout, insecure.NewCredentials(), "")
}

// FetchSecure is the Week 9 peer call: mutual TLS with this node's
// certificate (tlsCfg from security.ClientTLS), normal chain and hostname
// verification against the address host, and afterwards a check that the
// server's certificate URI identity is expectedPeer. A reply from any other
// enrolled node, or one whose node_id differs, is rejected.
func FetchSecure(ctx context.Context, address, expectedPeer, requester string, timeout time.Duration, tlsCfg *tls.Config) (*pb.ListFilesResponse, error) {
	if tlsCfg == nil || len(tlsCfg.Certificates) == 0 || tlsCfg.RootCAs == nil || tlsCfg.InsecureSkipVerify {
		return nil, status.Error(codes.Internal, "secure fetch needs a verified client TLS configuration")
	}
	if !config.ValidID(expectedPeer) {
		return nil, status.Error(codes.InvalidArgument, "expected peer ID is invalid")
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid gRPC address")
	}
	cfg := tlsCfg.Clone()
	cfg.ServerName = host // verify the certificate's DNS SAN against the dialled name
	return fetch(ctx, address, requester, timeout, credentials.NewTLS(cfg), expectedPeer)
}

func fetch(ctx context.Context, address, requester string, timeout time.Duration, creds credentials.TransportCredentials, expectedPeer string) (*pb.ListFilesResponse, error) {
	if !config.ValidPeerAddress(address) {
		return nil, status.Error(codes.InvalidArgument, "invalid gRPC address: need loopback or a lab service host:port")
	}
	if timeout <= 0 {
		return nil, status.Error(codes.InvalidArgument, "timeout must be positive")
	}
	opCtx, cancel := context.WithTimeout(ctx, timeout) // bound the call; also honours caller cancellation
	defer cancel()

	// passthrough: hand "host:port" straight to the dialer (OS/Docker DNS A
	// lookup only). The default dns resolver also queries the TXT record
	// _grpc_config.<host> and waits for it; in the Compose lab that query is
	// forwarded upstream and never answers, so every call hit its deadline.
	conn, err := grpc.NewClient(
		"passthrough:///"+address,
		grpc.WithDisableServiceConfig(),
		grpc.WithTransportCredentials(creds),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallSendMsgSize(4096),
			grpc.MaxCallRecvMsgSize(65536),
		),
	)
	if err != nil {
		return nil, status.Error(codes.Internal, "create gRPC client: "+err.Error())
	}
	defer conn.Close()

	var p peer.Peer
	resp, err := pb.NewFileServiceClient(conn).ListFiles(opCtx, &pb.ListFilesRequest{RequesterId: requester}, grpc.Peer(&p))
	if err != nil {
		return nil, err // keep the structured status; never turn a failure into an empty list
	}
	if expectedPeer != "" {
		id, err := identityOf(&p)
		if err != nil || id != expectedPeer {
			return nil, status.Errorf(codes.Unauthenticated, "server certificate identity %q is not the expected peer %q", id, expectedPeer)
		}
		if resp.GetNodeId() != expectedPeer {
			return nil, status.Errorf(codes.Unauthenticated, "reply node_id %q does not match the certificate identity", resp.GetNodeId())
		}
	}
	return resp, nil
}
