// Package transfer is the Week 10 verified peer file fetch.
//
// Supplied scaffold: Request, Fetch signature. Student implementation: Fetch.
package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"example.edu/6cc545/cw1/internal/storage"
)

var ErrNotImplemented = errors.New("TODO W10: verified transfer not implemented")

// ErrDestination reports a URL that is not the authenticated peer's HTTPS endpoint.
var ErrDestination = errors.New("transfer destination not allowed")

// DefaultTimeout bounds a fetch whose context has no deadline.
const DefaultTimeout = 30 * time.Second

type Request struct {
	URL, AllowedHost, Name string
	Size                   int64
	SHA256                 string
}

func checkURL(raw, allowedHost string) (*url.URL, error) {
	if allowedHost == "" {
		return nil, fmt.Errorf("%w: no allowed host", ErrDestination)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrDestination, err)
	}
	switch {
	case u.Scheme != "https":
		return nil, fmt.Errorf("%w: scheme %q is not https", ErrDestination, u.Scheme)
	case u.User != nil:
		return nil, fmt.Errorf("%w: user info", ErrDestination)
	case u.Fragment != "" || u.Opaque != "":
		return nil, fmt.Errorf("%w: fragment or opaque URL", ErrDestination)
	case u.Host != allowedHost:
		return nil, fmt.Errorf("%w: host %q is not the authenticated peer %q", ErrDestination, u.Host, allowedHost)
	}
	return u, nil
}

// Fetch receives a client whose Transport has verified mTLS configuration.
// AllowedHost is host:port resolved from an authenticated active membership entry.
//
// Every check that needs no network runs first, so a wrong scheme or host is
// never contacted. Redirects are not followed. The body is streamed straight
// into Store.Put with the trusted size and digest, so short, extra or
// corrupted bytes fail before anything is committed and the previous version
// stays intact. Completion is reported only after the atomic commit.
func Fetch(ctx context.Context, client *http.Client, store *storage.Store, r Request) (storage.Metadata, error) {
	if client == nil || store == nil {
		return storage.Metadata{}, errors.New("transfer: nil client or store")
	}
	if err := storage.ValidateName(r.Name); err != nil {
		return storage.Metadata{}, err
	}
	if _, err := storage.ValidateDigest(r.SHA256); err != nil {
		return storage.Metadata{}, err
	}
	if r.Size < 0 || r.Size > store.MaxBytes() {
		return storage.Metadata{}, fmt.Errorf("%w: size %d", storage.ErrTooLarge, r.Size)
	}
	u, err := checkURL(r.URL, r.AllowedHost)
	if err != nil {
		return storage.Metadata{}, err
	}
	if _, has := ctx.Deadline(); !has {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultTimeout)
		defer cancel()
	}
	c := *client // shallow copy: never mutate the shared client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return storage.Metadata{}, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return storage.Metadata{}, fmt.Errorf("transfer request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return storage.Metadata{}, fmt.Errorf("transfer: peer returned %s", resp.Status)
	}
	if resp.ContentLength >= 0 && resp.ContentLength != r.Size {
		return storage.Metadata{}, fmt.Errorf("%w: Content-Length %d, expected %d", storage.ErrIntegrity, resp.ContentLength, r.Size)
	}
	// Put bounds the read to Size+1 bytes, so a missing or lying
	// Content-Length cannot make us read an unbounded body.
	return store.Put(ctx, r.Name, resp.Body, r.Size, r.SHA256)
}
