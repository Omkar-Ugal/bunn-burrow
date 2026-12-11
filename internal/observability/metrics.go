package observability

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/prometheus/common/expfmt"
)

// Metrics holds Prometheus-compatible runtime collectors registered on a
// dedicated, non-global *prometheus.Registry. All labels are strictly bounded;
// high-cardinality identifiers (VM IDs, paths, image refs) are never used.
type Metrics struct {
	registry *prometheus.Registry

	vmCreationsTotal          *prometheus.CounterVec
	vmStartFailuresTotal      *prometheus.CounterVec
	vmActive                  prometheus.Gauge
	vmStartupDuration         *prometheus.HistogramVec
	vmShutdownDuration        *prometheus.HistogramVec
	imagePreparationDuration  *prometheus.HistogramVec
	imageCacheRequestsTotal   *prometheus.CounterVec
	volumeOperationsTotal     *prometheus.CounterVec
	networkOperationsTotal    *prometheus.CounterVec
	guestAgentOperationsTotal *prometheus.CounterVec
	guestAgentDuration        *prometheus.HistogramVec
}

// NewMetrics creates a Metrics instance with all collectors registered on a
// dedicated Prometheus registry.
func NewMetrics() *Metrics {
	reg := prometheus.NewRegistry()
	durationBuckets := []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120}

	m := &Metrics{
		registry: reg,
		vmCreationsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "bunn",
			Name:      "vm_creations_total",
			Help:      "Total number of Firecracker VM creation attempts.",
		}, []string{"result"}),
		vmStartFailuresTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "bunn",
			Name:      "vm_start_failures_total",
			Help:      "Total number of VM startup failures by lifecycle stage.",
		}, []string{"stage"}),
		vmActive: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "bunn",
			Name:      "vm_active",
			Help:      "Current number of running Firecracker VMs in this process.",
		}),
		vmStartupDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: "bunn",
			Name:      "vm_startup_duration_seconds",
			Help:      "Duration of VM startup in seconds.",
			Buckets:   durationBuckets,
		}, []string{"result"}),
		vmShutdownDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: "bunn",
			Name:      "vm_shutdown_duration_seconds",
			Help:      "Duration of VM stop/destroy in seconds.",
			Buckets:   durationBuckets,
		}, []string{"result"}),
		imagePreparationDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: "bunn",
			Name:      "image_preparation_duration_seconds",
			Help:      "Duration of OCI image preparation in seconds.",
			Buckets:   durationBuckets,
		}, []string{"result"}),
		imageCacheRequestsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "bunn",
			Name:      "image_cache_requests_total",
			Help:      "Total image and layer cache lookups by cache type and outcome.",
		}, []string{"cache_type", "result"}),
		volumeOperationsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "bunn",
			Name:      "volume_operations_total",
			Help:      "Total persistent volume operations by operation and outcome.",
		}, []string{"operation", "result"}),
		networkOperationsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "bunn",
			Name:      "network_operations_total",
			Help:      "Total VM network operations by operation and outcome.",
		}, []string{"operation", "result"}),
		guestAgentOperationsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "bunn",
			Name:      "guest_agent_operations_total",
			Help:      "Total guest-agent vsock operations by operation and outcome.",
		}, []string{"operation", "result"}),
		guestAgentDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: "bunn",
			Name:      "guest_agent_operation_duration_seconds",
			Help:      "Duration of guest-agent vsock operations in seconds.",
			Buckets:   durationBuckets,
		}, []string{"operation", "result"}),
	}

	reg.MustRegister(
		m.vmCreationsTotal,
		m.vmStartFailuresTotal,
		m.vmActive,
		m.vmStartupDuration,
		m.vmShutdownDuration,
		m.imagePreparationDuration,
		m.imageCacheRequestsTotal,
		m.volumeOperationsTotal,
		m.networkOperationsTotal,
		m.guestAgentOperationsTotal,
		m.guestAgentDuration,
	)

	return m
}

// Registry returns the dedicated Prometheus registry.
func (m *Metrics) Registry() *prometheus.Registry {
	if m == nil {
		return nil
	}
	return m.registry
}

// Handler returns an HTTP handler exposing the registry for embedders that
// already run an HTTP server. The runtime itself does not start an HTTP server.
func (m *Metrics) Handler() http.Handler {
	if m == nil || m.registry == nil {
		return http.NotFoundHandler()
	}
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}

// WriteText writes all gathered metrics in Prometheus text exposition format.
func (m *Metrics) WriteText(w io.Writer) error {
	if m == nil || m.registry == nil {
		return nil
	}
	mfs, err := m.registry.Gather()
	if err != nil {
		return fmt.Errorf("gather metrics: %w", err)
	}
	enc := expfmt.NewEncoder(w, expfmt.FmtText)
	for _, mf := range mfs {
		if err := enc.Encode(mf); err != nil {
			return fmt.Errorf("encode metric family %q: %w", mf.GetName(), err)
		}
	}
	return nil
}

// FlushFile atomically writes Prometheus text exposition metrics to path.
func (m *Metrics) FlushFile(path string) error {
	if m == nil || m.registry == nil || path == "" {
		return nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("create metrics dir %q: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".bunn-metrics-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp metrics file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := m.WriteText(tmp); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod metrics file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp metrics file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("publish metrics file %q: %w", path, err)
	}
	cleanup = false
	return nil
}

// RecordVMCreation records a VM creation attempt.
func (m *Metrics) RecordVMCreation(err error) {
	if m == nil {
		return
	}
	m.vmCreationsTotal.WithLabelValues(resultLabel(err)).Inc()
}

// RecordVMStartFailure records a VM startup failure at a bounded stage.
func (m *Metrics) RecordVMStartFailure(stage string) {
	if m == nil {
		return
	}
	m.vmStartFailuresTotal.WithLabelValues(normalizeStage(stage)).Inc()
}

// IncVMActive increments the active VM gauge.
func (m *Metrics) IncVMActive() {
	if m == nil {
		return
	}
	m.vmActive.Inc()
}

// DecVMActive decrements the active VM gauge.
func (m *Metrics) DecVMActive() {
	if m == nil {
		return
	}
	m.vmActive.Dec()
}

// ObserveVMStartup records VM startup duration and outcome.
func (m *Metrics) ObserveVMStartup(d time.Duration, err error) {
	if m == nil {
		return
	}
	m.vmStartupDuration.WithLabelValues(resultLabel(err)).Observe(d.Seconds())
}

// ObserveVMShutdown records VM shutdown/destroy duration and outcome.
func (m *Metrics) ObserveVMShutdown(d time.Duration, err error) {
	if m == nil {
		return
	}
	m.vmShutdownDuration.WithLabelValues(resultLabel(err)).Observe(d.Seconds())
}

// ObserveImagePreparation records OCI image preparation duration and outcome.
func (m *Metrics) ObserveImagePreparation(d time.Duration, err error) {
	if m == nil {
		return
	}
	m.imagePreparationDuration.WithLabelValues(resultLabel(err)).Observe(d.Seconds())
}

// RecordImageCache records an image/layer/profile cache hit or miss.
func (m *Metrics) RecordImageCache(cacheType string, hit bool) {
	if m == nil {
		return
	}
	outcome := "miss"
	if hit {
		outcome = "hit"
	}
	m.imageCacheRequestsTotal.WithLabelValues(normalizeCacheType(cacheType), outcome).Inc()
}

// RecordVolumeOp records a persistent volume operation outcome.
func (m *Metrics) RecordVolumeOp(op string, err error) {
	if m == nil {
		return
	}
	m.volumeOperationsTotal.WithLabelValues(normalizeVolumeOp(op), resultLabel(err)).Inc()
}

// RecordNetworkOp records a network setup/teardown operation outcome.
func (m *Metrics) RecordNetworkOp(op string, err error) {
	if m == nil {
		return
	}
	m.networkOperationsTotal.WithLabelValues(normalizeNetworkOp(op), resultLabel(err)).Inc()
}

// ObserveGuestAgentOp records a guest-agent vsock operation count and duration.
func (m *Metrics) ObserveGuestAgentOp(op string, d time.Duration, err error) {
	if m == nil {
		return
	}
	normOp := normalizeGuestOp(op)
	res := resultLabel(err)
	m.guestAgentOperationsTotal.WithLabelValues(normOp, res).Inc()
	m.guestAgentDuration.WithLabelValues(normOp, res).Observe(d.Seconds())
}

func resultLabel(err error) string {
	if err != nil {
		return "error"
	}
	return "success"
}

func normalizeStage(stage string) string {
	switch stage {
	case "transition", "image", "template", "network", "process", "volumes", "devices", "vsock", "instance":
		return stage
	default:
		return "other"
	}
}

func normalizeCacheType(cacheType string) string {
	switch cacheType {
	case "env", "layer", "profile":
		return cacheType
	default:
		return "other"
	}
}

func normalizeVolumeOp(op string) string {
	switch op {
	case "create", "attach", "detach", "delete", "recover":
		return op
	default:
		return "other"
	}
}

func normalizeNetworkOp(op string) string {
	switch op {
	case "initialize", "allocate", "release", "shutdown", "reconcile":
		return op
	default:
		return "other"
	}
}

func normalizeGuestOp(op string) string {
	switch op {
	case "ready", "execute", "cancel", "upload_project", "download_file",
		"session_start", "session_terminate", "session_detach", "session_status":
		return op
	default:
		return "other"
	}
}
