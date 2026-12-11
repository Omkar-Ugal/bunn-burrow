package observability

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"
)

// MetricsHTTPServer serves a Metrics registry at /metrics.
type MetricsHTTPServer struct {
	server *http.Server
	addr   net.Addr
	done   chan error

	shutdownOnce sync.Once
	shutdownErr  error
}

// StartMetricsHTTPServer starts an HTTP listener for the supplied metrics
// registry. The listener is bound synchronously so startup failures are
// returned to the caller.
func StartMetricsHTTPServer(address string, metrics *Metrics) (*MetricsHTTPServer, error) {
	if metrics == nil || metrics.Registry() == nil {
		return nil, errors.New("metrics registry is required")
	}
	if address == "" {
		return nil, errors.New("metrics HTTP listen address is required")
	}

	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, fmt.Errorf("listen for metrics HTTP on %q: %w", address, err)
	}

	mux := http.NewServeMux()
	mux.Handle("/metrics", metrics.Handler())
	server := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	metricsServer := &MetricsHTTPServer{
		server: server,
		addr:   listener.Addr(),
		done:   make(chan error, 1),
	}

	go func() {
		err := server.Serve(listener)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		metricsServer.done <- err
	}()

	return metricsServer, nil
}

// Addr returns the actual listener address, including an assigned port when
// the server was started with port 0.
func (s *MetricsHTTPServer) Addr() net.Addr {
	if s == nil {
		return nil
	}
	return s.addr
}

// Shutdown gracefully stops the listener and waits for the serving goroutine.
// If the context expires, active connections are closed to ensure resources
// are released.
func (s *MetricsHTTPServer) Shutdown(ctx context.Context) error {
	if s == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	s.shutdownOnce.Do(func() {
		shutdownErr := s.server.Shutdown(ctx)
		if shutdownErr != nil {
			shutdownErr = errors.Join(shutdownErr, s.server.Close())
		}
		s.shutdownErr = errors.Join(shutdownErr, <-s.done)
	})
	return s.shutdownErr
}
