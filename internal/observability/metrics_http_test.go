package observability

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestMetricsHTTPServerServesLiveRegistryAndShutsDown(t *testing.T) {
	metrics := NewMetrics()
	metrics.IncVMActive()

	server, err := StartMetricsHTTPServer("127.0.0.1:0", metrics)
	if err != nil {
		t.Fatalf("StartMetricsHTTPServer: %v", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := server.Shutdown(ctx); err != nil {
			t.Errorf("Shutdown: %v", err)
		}
	}()

	endpoint := "http://" + server.Addr().String() + "/metrics"
	fetch := func() string {
		t.Helper()
		resp, err := http.Get(endpoint)
		if err != nil {
			t.Fatalf("GET /metrics: %v", err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read /metrics response: %v", err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /metrics status = %d, want %d; body=%q", resp.StatusCode, http.StatusOK, body)
		}
		if !strings.Contains(resp.Header.Get("Content-Type"), "text/plain") {
			t.Errorf("Content-Type = %q, want Prometheus text exposition", resp.Header.Get("Content-Type"))
		}
		return string(body)
	}

	body := fetch()
	if !strings.Contains(body, "bunn_vm_active 1") {
		t.Fatalf("live active VM gauge missing from exposition: %q", body)
	}

	// A later update through the instrumentation API is visible through this
	// same HTTP handler and registry, as it would be during VM execution.
	metrics.RecordVMCreation(nil)
	body = fetch()
	if !strings.Contains(body, `bunn_vm_creations_total{result="success"} 1`) {
		t.Fatalf("updated runtime metric missing from exposition: %q", body)
	}

	requestStarted := make(chan struct{})
	releaseRequest := make(chan struct{})
	server.server.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(requestStarted)
		<-releaseRequest
	})
	requestDone := make(chan error, 1)
	go func() {
		resp, err := http.Get(endpoint)
		if err == nil {
			_ = resp.Body.Close()
		}
		requestDone <- err
	}()
	select {
	case <-requestStarted:
	case <-time.After(time.Second):
		t.Fatal("request did not reach the server")
	}

	shutdownDone := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		shutdownDone <- server.Shutdown(ctx)
	}()
	select {
	case err := <-shutdownDone:
		t.Fatalf("Shutdown returned before active request completed: %v", err)
	case <-time.After(25 * time.Millisecond):
	}
	close(releaseRequest)
	if err := <-requestDone; err != nil {
		t.Fatalf("active HTTP request: %v", err)
	}
	if err := <-shutdownDone; err != nil {
		t.Fatalf("graceful Shutdown: %v", err)
	}
	if err := server.Shutdown(context.Background()); err != nil {
		t.Fatalf("second Shutdown: %v", err)
	}
	client := &http.Client{Timeout: time.Second}
	if _, err := client.Get(endpoint); err == nil {
		t.Fatal("expected listener to be closed after Shutdown")
	}
}

func TestStartMetricsHTTPServerListenerFailure(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve listener: %v", err)
	}
	defer listener.Close()

	_, err = StartMetricsHTTPServer(listener.Addr().String(), NewMetrics())
	if err == nil {
		t.Fatal("expected listener startup failure")
	}
	if !strings.Contains(err.Error(), "listen for metrics HTTP") {
		t.Fatalf("unexpected startup error: %v", err)
	}
}

func TestStartMetricsHTTPServerRequiresRegistry(t *testing.T) {
	if _, err := StartMetricsHTTPServer("127.0.0.1:0", nil); err == nil {
		t.Fatal("expected error for missing metrics registry")
	}
	var nilMetrics *Metrics
	if _, err := StartMetricsHTTPServer("127.0.0.1:0", nilMetrics); err == nil {
		t.Fatalf("expected registry error, got %v", err)
	}
}
