package observability

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/sirupsen/logrus"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestNewLoggerAndTraceCorrelation(t *testing.T) {
	var buf bytes.Buffer
	logger, err := NewLogger(LoggingConfig{Level: "debug", Format: "json"}, &buf)
	if err != nil {
		t.Fatalf("NewLogger: %v", err)
	}

	exp := tracetest.NewInMemoryExporter()
	sdkTP := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp))
	tp := NewTracingProviderFromSDK(sdkTP, "test-service")
	defer func() { _ = tp.Shutdown(context.Background()) }()

	ctx, span := tp.StartSpan(context.Background(), "test.op")
	logger.DebugContext(ctx, "hello", "vm_id", "vm-1")
	span.End()

	var record map[string]any
	if err := json.Unmarshal(buf.Bytes(), &record); err != nil {
		t.Fatalf("unmarshal json log: %v (raw=%q)", err, buf.String())
	}
	if record["msg"] != "hello" {
		t.Errorf("msg = %v, want hello", record["msg"])
	}
	if record["vm_id"] != "vm-1" {
		t.Errorf("vm_id = %v, want vm-1", record["vm_id"])
	}
	if record["trace_id"] == "" || record["span_id"] == "" {
		t.Errorf("expected trace_id and span_id in log record, got %v", record)
	}
}

func TestLoggerConfigValidationAndLevels(t *testing.T) {
	if _, err := NewLogger(LoggingConfig{Level: "verbose"}, &bytes.Buffer{}); err == nil {
		t.Fatal("expected error for invalid log level")
	}
	if _, err := NewLogger(LoggingConfig{Format: "xml"}, &bytes.Buffer{}); err == nil {
		t.Fatal("expected error for invalid log format")
	}

	var buf bytes.Buffer
	logger, err := NewLogger(LoggingConfig{Level: "warn", Format: "text"}, &buf)
	if err != nil {
		t.Fatalf("NewLogger: %v", err)
	}
	logger.Info("filtered-out")
	logger.Warn("kept-warning", "key", "val")

	out := buf.String()
	if strings.Contains(out, "filtered-out") {
		t.Errorf("info log should be filtered at warn level: %q", out)
	}
	if !strings.Contains(out, "kept-warning") || !strings.Contains(out, "key=val") {
		t.Errorf("expected structured warn log, got %q", out)
	}
}

func TestLogrusBridgesAndStorageLogger(t *testing.T) {
	var buf bytes.Buffer
	slogger, err := NewLogger(LoggingConfig{Level: "debug", Format: "json"}, &buf)
	if err != nil {
		t.Fatalf("NewLogger: %v", err)
	}

	entry := NewLogrusBridge(slogger, "debug")
	entry.WithField("vm_id", "vm-bridge").Info("bridged-msg")
	if !strings.Contains(buf.String(), "bridged-msg") || !strings.Contains(buf.String(), "vm-bridge") {
		t.Errorf("expected bridged log in slog output, got %q", buf.String())
	}

	sl := StorageLogger{Logger: slogger}
	sl.Warn("storage-warn", map[string]any{"resource": "vol-1"})
	if !strings.Contains(buf.String(), "storage-warn") || !strings.Contains(buf.String(), "vol-1") {
		t.Errorf("expected storage warning in slog output, got %q", buf.String())
	}

	var lbuf bytes.Buffer
	lr := logrus.New()
	lr.SetOutput(&lbuf)
	lr.SetFormatter(&logrus.JSONFormatter{})
	adapted := NewSlogFromLogrus(logrus.NewEntry(lr))
	adapted.Info("from-slog", "component", "test")
	if !strings.Contains(lbuf.String(), "from-slog") || !strings.Contains(lbuf.String(), `"component":"test"`) {
		t.Errorf("expected structured logrus output from slog adapter, got %q", lbuf.String())
	}
}

func TestMetricsRecordingBoundedLabelsAndExposition(t *testing.T) {
	m := NewMetrics()

	m.RecordVMCreation(nil)
	m.RecordVMCreation(errors.New("boom"))
	m.RecordVMStartFailure("network")
	m.RecordVMStartFailure("arbitrary-unbounded-stage")
	m.IncVMActive()
	m.IncVMActive()
	m.DecVMActive()
	m.ObserveVMStartup(250*time.Millisecond, nil)
	m.ObserveVMShutdown(50*time.Millisecond, nil)
	m.ObserveImagePreparation(2*time.Second, nil)
	m.RecordImageCache("env", true)
	m.RecordImageCache("layer", false)
	m.RecordImageCache("weird-cache", false)
	m.RecordVolumeOp("attach", errors.New("nbd error"))
	m.RecordVolumeOp("secret-op", nil)
	m.RecordNetworkOp("allocate", nil)
	m.ObserveGuestAgentOp("execute", 100*time.Millisecond, nil)
	m.ObserveGuestAgentOp("arbitrary-rpc", 10*time.Millisecond, errors.New("fail"))

	mfs, err := m.Registry().Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}

	// Verify no high-cardinality label names exist on any metric.
	forbiddenLabels := map[string]bool{
		"vm_id": true, "user_id": true, "path": true, "volume_id": true, "image": true, "session_id": true,
	}
	found := make(map[string]*dto.MetricFamily)
	for _, mf := range mfs {
		found[mf.GetName()] = mf
		for _, metric := range mf.GetMetric() {
			for _, lp := range metric.GetLabel() {
				if forbiddenLabels[lp.GetName()] {
					t.Fatalf("metric %q contains forbidden high-cardinality label %q", mf.GetName(), lp.GetName())
				}
			}
		}
	}

	if got := counterValue(found["bunn_vm_creations_total"], map[string]string{"result": "success"}); got != 1 {
		t.Errorf("vm_creations_total{success} = %v, want 1", got)
	}
	if got := counterValue(found["bunn_vm_creations_total"], map[string]string{"result": "error"}); got != 1 {
		t.Errorf("vm_creations_total{error} = %v, want 1", got)
	}
	if got := counterValue(found["bunn_vm_start_failures_total"], map[string]string{"stage": "other"}); got != 1 {
		t.Errorf("vm_start_failures_total{other} = %v, want 1", got)
	}
	if got := found["bunn_vm_active"].GetMetric()[0].GetGauge().GetValue(); got != 1 {
		t.Errorf("vm_active = %v, want 1", got)
	}
	if got := counterValue(found["bunn_image_cache_requests_total"], map[string]string{"cache_type": "env", "result": "hit"}); got != 1 {
		t.Errorf("image_cache_requests_total{env,hit} = %v, want 1", got)
	}
	if got := counterValue(found["bunn_volume_operations_total"], map[string]string{"operation": "attach", "result": "error"}); got != 1 {
		t.Errorf("volume_operations_total{attach,error} = %v, want 1", got)
	}
	if got := counterValue(found["bunn_guest_agent_operations_total"], map[string]string{"operation": "other", "result": "error"}); got != 1 {
		t.Errorf("guest_agent_operations_total{other,error} = %v, want 1", got)
	}

	// Verify file exposition.
	metricsFile := filepath.Join(t.TempDir(), "sub", "metrics.prom")
	if err := m.FlushFile(metricsFile); err != nil {
		t.Fatalf("FlushFile: %v", err)
	}
	data, err := os.ReadFile(metricsFile)
	if err != nil {
		t.Fatalf("ReadFile metrics: %v", err)
	}
	if !strings.Contains(string(data), "bunn_vm_creations_total") || !strings.Contains(string(data), "bunn_vm_active 1") {
		t.Errorf("unexpected Prometheus text exposition:\n%s", string(data))
	}

	// Verify HTTP handler (embedder support).
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "bunn_vm_startup_duration_seconds") {
		t.Errorf("Handler status=%d body=%q", rec.Code, rec.Body.String())
	}

	// Verify nil *Metrics safety.
	var nilM *Metrics
	nilM.RecordVMCreation(nil)
	nilM.IncVMActive()
	nilM.ObserveGuestAgentOp("execute", time.Second, nil)
	if err := nilM.FlushFile(metricsFile); err != nil {
		t.Errorf("nil FlushFile should be noop: %v", err)
	}
	if nilM.Registry() != (*prometheus.Registry)(nil) {
		t.Error("expected nil registry")
	}
}

func TestTracingProvidersAndShutdown(t *testing.T) {
	// Disabled tracing uses noop provider and succeeds.
	tpNoop, err := NewTracingProvider(context.Background(), TracingConfig{Enabled: false, Exporter: "none"}, "", nil)
	if err != nil {
		t.Fatalf("NewTracingProvider disabled: %v", err)
	}
	_, s := tpNoop.StartSpan(context.Background(), "noop.span")
	if s.IsRecording() {
		t.Error("expected non-recording span when tracing disabled")
	}
	s.End()
	if err := tpNoop.Shutdown(context.Background()); err != nil {
		t.Fatalf("noop Shutdown: %v", err)
	}

	// File exporter writes valid span JSON and closes file on Shutdown.
	traceFile := filepath.Join(t.TempDir(), "traces", "spans.json")
	tpFile, err := NewTracingProvider(context.Background(), TracingConfig{
		Enabled:    true,
		Exporter:   "file",
		File:       traceFile,
		SampleRate: 1.0,
	}, "bunn-test", nil)
	if err != nil {
		t.Fatalf("NewTracingProvider file: %v", err)
	}
	_, span := tpFile.StartSpan(context.Background(), "vm.boot")
	span.SetAttributes(attribute.String("vm.id", "vm-123"))
	RecordError(span, errors.New("boot error"))
	span.End()
	if err := tpFile.Shutdown(context.Background()); err != nil {
		t.Fatalf("file Shutdown: %v", err)
	}
	traceBytes, err := os.ReadFile(traceFile)
	if err != nil {
		t.Fatalf("read trace file: %v", err)
	}
	if !strings.Contains(string(traceBytes), "vm.boot") || !strings.Contains(string(traceBytes), "boot error") {
		t.Errorf("expected span name and error in trace file, got %q", string(traceBytes))
	}

	// In-memory exporter verifies span status and error recording.
	memExp := tracetest.NewInMemoryExporter()
	sdkTP := sdktrace.NewTracerProvider(
		sdktrace.WithSyncer(memExp),
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
	)
	tpMem := NewTracingProviderFromSDK(sdkTP, "bunn-test")
	_, memSpan := tpMem.StartSpan(context.Background(), "test.err")
	RecordError(memSpan, errors.New("boom"))
	memSpan.End()
	spans := memExp.GetSpans()
	if len(spans) != 1 || spans[0].Status.Code != codes.Error || len(spans[0].Events) == 0 {
		t.Fatalf("expected recorded error span, got %+v", spans)
	}
	if err := tpMem.Shutdown(context.Background()); err != nil {
		t.Fatalf("mem Shutdown: %v", err)
	}

	// Unreachable OTLP endpoint must not prevent startup or block shutdown beyond timeout.
	tpOTLP, err := NewTracingProvider(context.Background(), TracingConfig{
		Enabled:    true,
		Exporter:   "otlp",
		Endpoint:   "http://127.0.0.1:1",
		SampleRate: 1.0,
	}, "bunn-test", nil)
	if err != nil {
		t.Fatalf("NewTracingProvider otlp: %v", err)
	}
	_, otlpSpan := tpOTLP.StartSpan(context.Background(), "otlp.span")
	otlpSpan.End()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	_ = tpOTLP.Shutdown(shutdownCtx)
}

func TestTelemetryLifecycle(t *testing.T) {
	dir := t.TempDir()
	metricsFile := filepath.Join(dir, "metrics.prom")
	traceFile := filepath.Join(dir, "traces.json")
	var errOut bytes.Buffer

	tel, err := New(context.Background(), Config{
		ServiceName: "bunn-test",
		Logging:     LoggingConfig{Level: "info", Format: "json"},
		Metrics:     MetricsConfig{Enabled: true, File: metricsFile},
		Tracing:     TracingConfig{Enabled: true, Exporter: "file", File: traceFile, SampleRate: 1.0},
	}, &errOut)
	if err != nil {
		t.Fatalf("Telemetry.New: %v", err)
	}

	ctx, span := tel.Tracing.StartSpan(context.Background(), "run")
	tel.Logger.InfoContext(ctx, "started")
	tel.Metrics.RecordVMCreation(nil)
	span.End()

	if err := tel.Shutdown(context.Background()); err != nil {
		t.Fatalf("Telemetry.Shutdown: %v", err)
	}
	if _, err := os.Stat(metricsFile); err != nil {
		t.Errorf("metrics file missing: %v", err)
	}
	if _, err := os.Stat(traceFile); err != nil {
		t.Errorf("trace file missing: %v", err)
	}
	if !strings.Contains(errOut.String(), "trace_id") {
		t.Errorf("expected trace_id in log output, got %q", errOut.String())
	}
}

func counterValue(mf *dto.MetricFamily, labels map[string]string) float64 {
	if mf == nil {
		return 0
	}
	for _, m := range mf.GetMetric() {
		matched := true
		for k, v := range labels {
			found := false
			for _, lp := range m.GetLabel() {
				if lp.GetName() == k && lp.GetValue() == v {
					found = true
					break
				}
			}
			if !found {
				matched = false
				break
			}
		}
		if matched {
			return m.GetCounter().GetValue()
		}
	}
	return 0
}
