// Package security holds the Week 9 transport and token controls.
//
// Supplied scaffold: error values, function signatures, context key, Claims.
// Student implementation: ServerTLS, ClientTLS, PeerIdentity, TokenValidator,
// Require and the gRPC interceptors.
package security

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"strings"
)

var ErrNotImplemented = errors.New("TODO W09: security control not implemented")
var ErrUnauthenticated = errors.New("unauthenticated")
var ErrForbidden = errors.New("forbidden")

// PeerURIPrefix is the URI SAN namespace used by cmd/devcert for node identity.
const PeerURIPrefix = "spiffe://cw2.local/"

func loadPool(caFile string) (*x509.CertPool, error) {
	b, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("read CA bundle: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(b) {
		return nil, errors.New("CA bundle contains no PEM certificate")
	}
	return pool, nil
}

func loadPair(certFile, keyFile string) (tls.Certificate, error) {
	if certFile == "" || keyFile == "" {
		return tls.Certificate{}, errors.New("certificate and key files are required")
	}
	c, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("load key pair: %w", err)
	}
	return c, nil
}

// ServerTLS returns a TLS 1.2+ server config. With requireClient (peer
// listeners: gossip, file transfer, gRPC) every client must present a
// certificate chaining to caFile. Without it (client HTTPS API) TLS provides
// server authentication and confidentiality; callers authenticate with a JWT.
// Any missing or malformed file is an error: there is no cleartext fallback.
func ServerTLS(certFile, keyFile, caFile string, requireClient bool) (*tls.Config, error) {
	pair, err := loadPair(certFile, keyFile)
	if err != nil {
		return nil, err
	}
	pool, err := loadPool(caFile)
	if err != nil {
		return nil, err
	}
	c := &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}}
	if requireClient {
		c.ClientAuth = tls.RequireAndVerifyClientCert
		c.ClientCAs = pool
	}
	return c, nil
}

// ClientTLS returns a peer client config: explicit trusted CA, normal chain and
// hostname verification against serverName, and this node's certificate for
// mutual TLS. InsecureSkipVerify is never set.
func ClientTLS(certFile, keyFile, caFile, serverName string) (*tls.Config, error) {
	if serverName == "" {
		return nil, errors.New("expected server name is required")
	}
	pair, err := loadPair(certFile, keyFile)
	if err != nil {
		return nil, err
	}
	pool, err := loadPool(caFile)
	if err != nil {
		return nil, err
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool, ServerName: serverName, Certificates: []tls.Certificate{pair}}, nil
}

// ClientTLSForAPI trusts caFile for a client of the public HTTPS API without
// presenting a client certificate (used by cmd/probe and tests).
func ClientTLSForAPI(caFile, serverName string) (*tls.Config, error) {
	if serverName == "" {
		return nil, errors.New("expected server name is required")
	}
	pool, err := loadPool(caFile)
	if err != nil {
		return nil, err
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool, ServerName: serverName}, nil
}

// PeerIdentity maps a VERIFIED TLS connection state to a node ID via its URI
// SAN (spiffe://cw2.local/<node-id>). It must only be called on a connection
// whose chain the TLS stack already verified (RequireAndVerifyClientCert, or a
// client dial with normal verification). The CN is ignored.
func PeerIdentity(cs *tls.ConnectionState) (string, error) {
	if cs == nil || len(cs.VerifiedChains) == 0 || len(cs.VerifiedChains[0]) == 0 {
		return "", fmt.Errorf("%w: no verified peer certificate", ErrUnauthenticated)
	}
	leaf := cs.VerifiedChains[0][0]
	var id string
	for _, u := range leaf.URIs {
		s := u.String()
		if strings.HasPrefix(s, PeerURIPrefix) {
			if id != "" {
				return "", fmt.Errorf("%w: certificate has several node identities", ErrUnauthenticated)
			}
			id = strings.TrimPrefix(s, PeerURIPrefix)
		}
	}
	if id == "" || strings.ContainsAny(id, "/?#") {
		return "", fmt.Errorf("%w: certificate has no node URI identity", ErrUnauthenticated)
	}
	return id, nil
}
