package app

import (
	"context"
	"crypto/tls"
	"errors"
	"example.edu/6cc545/cw1/internal/config"
	"example.edu/6cc545/cw1/internal/httpapi"
	"fmt"
	"log"
	"net"
	"net/http"
	"time"
)

// Run is a supplied lifecycle example. Explain its ownership and cleanup decisions.
func Run(ctx context.Context, c config.Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	if err := CheckStage(c); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { httpapi.ErrorJSON(w, 404, "not_found") })
	mux.HandleFunc("/healthz", httpapi.Health(c.ID))
	// Week 9: all security material is loaded and checked before anything
	// listens; an incomplete secure configuration never starts.
	k, err := loadSecurity(c)
	if err != nil {
		return fmt.Errorf("security: %w", err)
	}
	stop, err := wire(ctx, c, mux, k)
	if err != nil {
		return err
	}
	defer stop()
	ln, err := net.Listen("tcp", c.HTTP)
	if err != nil {
		return fmt.Errorf("listen HTTP %s: %w", c.HTTP, err)
	}
	defer ln.Close()
	var handler http.Handler = mux
	banner := "http=%s ready (loopback teaching service; no authentication)"
	if k != nil {
		// HTTPS only: the plaintext Serve path is not reachable in secure mode.
		ln = tls.NewListener(ln, k.apiTLS)
		handler = protectAPI(k.validator, mux)
		banner = "https=%s ready (TLS; JWT reader/writer required except /healthz)"
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: c.Timeout, ReadTimeout: 2 * c.Timeout, WriteTimeout: 2 * c.Timeout, IdleTimeout: 30 * time.Second}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	log.Printf("node=%s "+banner, c.ID, ln.Addr())
	select {
	case err = <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		// Use a fresh context: the application context is already cancelled.
		shutdownCtx, closeCtx := context.WithTimeout(context.Background(), c.Timeout)
		defer closeCtx()
		shutdownErr := srv.Shutdown(shutdownCtx)
		if shutdownErr != nil {
			_ = srv.Close()
		}
		<-done
		if shutdownErr != nil {
			return fmt.Errorf("HTTP shutdown: %w", shutdownErr)
		}
		return nil
	}
}
