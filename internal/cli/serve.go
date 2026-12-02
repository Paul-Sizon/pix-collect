package cli

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/signal"
	"time"
)

// Serve runs h on addr until Ctrl-C, then shuts down gracefully. Header
// and idle timeouts guard against slow clients; there is no write timeout
// because the dashboard keeps a server-sent-events stream open.
func Serve(addr string, h http.Handler) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	srv := &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err := srv.Shutdown(shutdown)
	if errors.Is(err, context.DeadlineExceeded) {
		return srv.Close() // open event streams never finish on their own
	}
	return err
}
