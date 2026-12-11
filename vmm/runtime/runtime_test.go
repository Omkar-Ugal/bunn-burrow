package runtime

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Omkar-Ugal/bunn-burrow/internal/observability"
	"github.com/Omkar-Ugal/bunn-burrow/vmm"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestRuntimeWithObservability(t *testing.T) {
	dir := t.TempDir()
	kernel := filepath.Join(dir, "vmlinux")
	rootfs := filepath.Join(dir, "rootfs.ext4")
	if err := os.WriteFile(kernel, []byte("k"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rootfs, []byte("r"), 0o644); err != nil {
		t.Fatal(err)
	}

	var logBuf bytes.Buffer
	logger, err := observability.NewLogger(observability.LoggingConfig{Level: "debug", Format: "json"}, &logBuf)
	if err != nil {
		t.Fatal(err)
	}
	metrics := observability.NewMetrics()
	exp := tracetest.NewInMemoryExporter()
	sdkTP := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp))
	tp := observability.NewTracingProviderFromSDK(sdkTP, "runtime-test")
	defer func() { _ = tp.Shutdown(context.Background()) }()

	tel := &observability.Telemetry{
		Logger:  logger,
		Metrics: metrics,
		Tracing: tp,
	}

	rt, err := NewRuntimeWithObservability(filepath.Join(dir, "rt"), tel)
	if err != nil {
		t.Fatalf("NewRuntimeWithObservability: %v", err)
	}

	cfg := vmm.DefaultConfig()
	cfg.ID = "rt-vm-1"
	cfg.KernelImage = kernel
	cfg.RootFS = rootfs
	vm, err := rt.NewVM(cfg)
	if err != nil {
		t.Fatalf("NewVM: %v", err)
	}
	if vm.ID() != "rt-vm-1" {
		t.Errorf("VM ID = %q, want rt-vm-1", vm.ID())
	}
	if rt.VMCount() != 1 {
		t.Errorf("VMCount = %d, want 1", rt.VMCount())
	}

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	rt.MetricsHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `bunn_vm_creations_total{result="success"} 1`) {
		t.Errorf("unexpected metrics handler response code=%d body=%q", rec.Code, rec.Body.String())
	}

	if err := rt.Shutdown(context.Background()); err != nil {
		t.Fatalf("Runtime.Shutdown: %v", err)
	}
	if rt.VMCount() != 0 {
		t.Errorf("VMCount after Shutdown = %d, want 0", rt.VMCount())
	}
	if !strings.Contains(logBuf.String(), "runtime initialized") || !strings.Contains(logBuf.String(), "runtime shut down") {
		t.Errorf("expected runtime lifecycle logs, got %q", logBuf.String())
	}

	var sawShutdown bool
	for _, sp := range exp.GetSpans() {
		if sp.Name == "runtime.shutdown" {
			sawShutdown = true
		}
	}
	if !sawShutdown {
		t.Error("expected runtime.shutdown span")
	}
}
