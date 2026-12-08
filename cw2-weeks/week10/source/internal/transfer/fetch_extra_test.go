package transfer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"example.edu/6cc545/cw1/internal/storage"
)

func hexsum(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// Each failing transfer must leave the old committed version intact and must
// not advertise a partial file.
func TestFailedTransfersPreserveOldVersion(t *testing.T) {
	good := []byte("new content!")
	handlers := map[string]http.HandlerFunc{
		"truncated": func(w http.ResponseWriter, r *http.Request) {
			// Declare the full length but send fewer bytes, then hang up.
			w.Header().Set("Content-Length", strconv.Itoa(len(good)))
			w.Write(good[:4])
			if hj, ok := w.(http.Hijacker); ok {
				c, _, _ := hj.Hijack()
				c.Close()
			}
		},
		"corrupted": func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("new c0ntent!")) },
		"extra":     func(w http.ResponseWriter, r *http.Request) { w.Write(append(good, '!')) },
		"status":    func(w http.ResponseWriter, r *http.Request) { http.Error(w, "nope", 503) },
		"slow": func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		},
	}
	for name, h := range handlers {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewTLSServer(h)
			defer srv.Close()
			u, _ := url.Parse(srv.URL)
			dir := t.TempDir()
			s, _ := storage.New(dir, 1024)
			old := []byte("old")
			s.Put(context.Background(), "f.txt", bytes.NewReader(old), 3, hexsum(old))
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			_, err := Fetch(ctx, srv.Client(), s, Request{URL: srv.URL + "/f", AllowedHost: u.Host, Name: "f.txt", Size: int64(len(good)), SHA256: hexsum(good)})
			if err == nil {
				t.Fatal("failed transfer reported success")
			}
			r, m, err := s.Open("f.txt")
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(r)
			r.Close()
			if !bytes.Equal(b, old) || m.SHA256 != hexsum(old) {
				t.Fatalf("old version replaced: %q", b)
			}
			list, _ := s.Snapshot()
			if len(list) != 1 {
				t.Fatalf("partial file advertised: %v", list)
			}
		})
	}
}

func TestFetchRejectsBadRequestsWithoutNetwork(t *testing.T) {
	s, _ := storage.New(t.TempDir(), 8)
	c := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("network contacted")
		return nil, nil
	})}
	h := hexsum([]byte("x"))
	for _, r := range []Request{
		{URL: "https://p:9444/x", AllowedHost: "p:9444", Name: "../x", Size: 1, SHA256: h},
		{URL: "https://p:9444/x", AllowedHost: "p:9444", Name: "x", Size: 1, SHA256: "zz"},
		{URL: "https://p:9444/x", AllowedHost: "p:9444", Name: "x", Size: 9, SHA256: h},
		{URL: "https://u:p@p:9444/x", AllowedHost: "p:9444", Name: "x", Size: 1, SHA256: h},
		{URL: "https://p:9444/x#f", AllowedHost: "p:9444", Name: "x", Size: 1, SHA256: h},
		{URL: "file:///etc/passwd", AllowedHost: "p:9444", Name: "x", Size: 1, SHA256: h},
		{URL: "https://p:9444/x", AllowedHost: "", Name: "x", Size: 1, SHA256: h},
	} {
		if _, err := Fetch(context.Background(), c, s, r); err == nil {
			t.Errorf("%+v accepted", r)
		}
	}
	_, err := Fetch(context.Background(), c, s, Request{URL: "https://evil:1/x", AllowedHost: "p:9444", Name: "x", Size: 1, SHA256: h})
	if !errors.Is(err, ErrDestination) {
		t.Fatal(err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
