package security

// Certificate revocation for the closed lab (removes residual risk R2).
//
// The lab CA publishes no CRL or OCSP responder, so each node reads a small
// revocation file: one certificate serial number per line, in hex, as printed
// by `openssl x509 -noout -serial` ("serial=1A2B..." is accepted). Lines
// starting with '#' are comments. A revoked certificate is refused in every
// mutual-TLS handshake, in both directions, and on every peer request (so an
// already open keep-alive connection is cut off too). The file is re-read
// while the node runs, so a revocation takes effect within seconds.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"os"
	"strings"
	"sync"
	"time"
)

// ErrRevoked marks a certificate listed in the revocation file.
var ErrRevoked = errors.New("certificate revoked")

// MaxRevocationBytes bounds the revocation file.
const MaxRevocationBytes = 64 << 10

// RevocationList is safe for concurrent use. The zero value revokes nothing.
type RevocationList struct {
	mu      sync.RWMutex
	path    string
	digest  [32]byte
	serials map[string]struct{} // lower-case hex without leading zeros
}

// LoadRevocationList reads path. An empty path means revocation is not used.
// A missing, oversize or malformed file is an error (fail closed at startup).
func LoadRevocationList(path string) (*RevocationList, error) {
	r := &RevocationList{path: path, serials: map[string]struct{}{}}
	if path == "" {
		return r, nil
	}
	if _, err := r.reload(); err != nil {
		return nil, err
	}
	return r, nil
}

func parseRevocations(b []byte) (map[string]struct{}, error) {
	out := map[string]struct{}{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(strings.TrimPrefix(line, "serial="), "SERIAL=")
		v, ok := new(big.Int).SetString(strings.ReplaceAll(line, ":", ""), 16)
		if !ok || v.Sign() <= 0 {
			return nil, fmt.Errorf("revocation file line %d: not a hex serial number", n)
		}
		out[v.Text(16)] = struct{}{}
	}
	return out, sc.Err()
}

// reload re-reads the file and reports whether the list changed.
func (r *RevocationList) reload() (bool, error) {
	f, err := os.Open(r.path)
	if err != nil {
		return false, fmt.Errorf("revocation file: %w", err)
	}
	defer f.Close()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(io.LimitReader(f, MaxRevocationBytes+1)); err != nil {
		return false, fmt.Errorf("revocation file: %w", err)
	}
	if buf.Len() > MaxRevocationBytes {
		return false, fmt.Errorf("revocation file larger than %d bytes", MaxRevocationBytes)
	}
	sum := sha256.Sum256(buf.Bytes())
	r.mu.RLock()
	same := sum == r.digest && r.serials != nil
	r.mu.RUnlock()
	if same {
		return false, nil
	}
	set, err := parseRevocations(buf.Bytes())
	if err != nil {
		return false, err
	}
	r.mu.Lock()
	r.digest, r.serials = sum, set
	r.mu.Unlock()
	return true, nil
}

// Len reports how many serials are revoked.
func (r *RevocationList) Len() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.serials)
}

// Check returns ErrRevoked when c's serial number is listed.
func (r *RevocationList) Check(c *x509.Certificate) error {
	if r == nil || c == nil {
		return nil
	}
	r.mu.RLock()
	_, bad := r.serials[c.SerialNumber.Text(16)]
	r.mu.RUnlock()
	if bad {
		return fmt.Errorf("%w: serial %s (%s)", ErrRevoked, strings.ToUpper(c.SerialNumber.Text(16)), c.Subject.CommonName)
	}
	return nil
}

// CheckState checks the verified leaf of a TLS connection.
func (r *RevocationList) CheckState(cs *tls.ConnectionState) error {
	if cs == nil || len(cs.PeerCertificates) == 0 {
		return nil
	}
	return r.Check(cs.PeerCertificates[0])
}

// Apply makes cfg refuse a revoked peer certificate in every handshake,
// including resumed sessions, keeping any VerifyConnection already set.
func (r *RevocationList) Apply(cfg *tls.Config) {
	prev := cfg.VerifyConnection
	cfg.VerifyConnection = func(cs tls.ConnectionState) error {
		if err := r.CheckState(&cs); err != nil {
			return err
		}
		if prev != nil {
			return prev(cs)
		}
		return nil
	}
}

// Watch re-reads the file every interval until ctx ends and calls onChange
// after each change. A file that becomes unreadable or malformed keeps the
// last good list (and is logged), so a typo cannot silently un-revoke.
func (r *RevocationList) Watch(ctx context.Context, interval time.Duration, onChange func(n int)) {
	if r == nil || r.path == "" {
		return
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			changed, err := r.reload()
			if err != nil {
				log.Printf("revocation reload failed, keeping the previous list: %v", err)
				continue
			}
			if changed && onChange != nil {
				onChange(r.Len())
			}
		}
	}
}
