package httpserve

import (
	"context"
	"errors"
	"log"
	"net/http"
	"time"

	"gotorelay/mcp/internal/config"
)

// Serve builds an http.Server with explicit timeouts and runs it until ctx is
// cancelled, then shuts down gracefully. It returns only after shutdown.
func Serve(ctx context.Context, cfg *config.HTTPServerConfig, handler http.Handler) error {
	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           handler,
		ReadHeaderTimeout: cfg.ReadHeader,
		ReadTimeout:       cfg.ReadTimeout,
		WriteTimeout:      cfg.WriteTimeout,
		IdleTimeout:       cfg.IdleTimeout,
		MaxHeaderBytes:    int(cfg.MaxHeaderBytes),
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("MCP Streamable HTTP listening on %s (loopback, authenticated)", cfg.Listen)
		err := srv.ListenAndServe()
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			return err
		}
		return <-errCh
	}
}
