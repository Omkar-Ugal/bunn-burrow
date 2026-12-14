package observability

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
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

	// Guest agent telemetry (exported from the guest over vsock and aggregated
	// by the host). All labels are bounded; no VM/process/session identifiers
	// are used as labels.
	guestAgentProcessesStartedTotal    prometheus.Counter
	guestAgentProcessesCompletedTotal  prometheus.Counter
	guestAgentProcessesFailedTotal     prometheus.Counter
	guestAgentProcessesRunning         prometheus.Gauge
	guestAgentSessionsStartedTotal     prometheus.Counter
	guestAgentSessionsCompletedTotal   prometheus.Counter
	guestAgentSessionsTerminatedTotal  prometheus.Counter
	guestAgentSessionsActive           prometheus.Gauge
	guestAgentRequestsTotal            *prometheus.CounterVec
	guestAgentRequestsFailedTotal      *prometheus.CounterVec
	guestAgentRequestDurationSeconds   *prometheus.CounterVec
	guestAgentConnectionsActive        prometheus.Gauge
	guestAgentConnectionsAcceptedTotal prometheus.Counter
	guestAgentProtocolErrorsTotal      prometheus.Counter
	guestAgentRequestFailuresTotal     prometheus.Counter
	guestAgentStartupTotal             prometheus.Counter
	guestAgentShutdownSuccessTotal     prometheus.Counter
	guestAgentShutdownFailuresTotal    prometheus.Counter
	guestAgentTelemetryPollFailures    prometheus.Counter
	guestAgentState                    *prometheus.GaugeVec
	guestAgentMemoryBytes              *prometheus.GaugeVec
	guestAgentProcessCount             prometheus.Gauge
	guestAgentCPUJiffies               *prometheus.GaugeVec
	guestAgentUptimeSeconds            prometheus.Gauge
	guestAgentProcessDurationSeconds   prometheus.Counter
	guestAgentSessionDurationSeconds   prometheus.Counter

	guestGaugeMu      sync.Mutex
	guestGaugeSources map[string]GuestAgentGauges
}

// GuestAgentGauges contains the per-guest point-in-time values used to
// maintain process-wide aggregate gauges. Source identifiers are internal and
// are never exported as Prometheus labels.
type GuestAgentGauges struct {
	ProcessesRunning     int64
	SessionsActive       int64
	ConnectionsActive    int64
	MemoryTotalBytes     uint64
	MemoryAvailableBytes uint64
	MemoryUsedBytes      uint64
	ProcessCount         uint64
	CPUUserJiffies       uint64
	CPUSystemJiffies     uint64
	CPUIdleJiffies       uint64
	State                string
	UptimeSeconds        float64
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
		guestAgentProcessesStartedTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "bunn",
			Name:      "guest_agent_processes_started_total",
			Help:      "Total guest agent processes started (cumulative, exported from the guest).",
		}),
		guestAgentProcessesCompletedTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "bunn",
			Name:      "guest_agent_processes_completed_total",
			Help:      "Total guest agent processes completed successfully (cumulative, exported from the guest).",
		}),
		guestAgentProcessesFailedTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "bunn",
			Name:      "guest_agent_processes_failed_total",
			Help:      "Total guest agent processes that failed (cumulative, exported from the guest).",
		}),
		guestAgentProcessesRunning: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "bunn",
			Name:      "guest_agent_processes_running",
			Help:      "Total number of processes running across active guests.",
		}),
		guestAgentSessionsStartedTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "bunn",
			Name:      "guest_agent_sessions_started_total",
			Help:      "Total guest agent interactive sessions started (cumulative, exported from the guest).",
		}),
		guestAgentSessionsCompletedTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "bunn",
			Name:      "guest_agent_sessions_completed_total",
			Help:      "Total guest agent interactive sessions completed (cumulative, exported from the guest).",
		}),
		guestAgentSessionsTerminatedTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "bunn",
			Name:      "guest_agent_sessions_terminated_total",
			Help:      "Total guest agent interactive sessions terminated (cumulative, exported from the guest).",
		}),
		guestAgentSessionsActive: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "bunn",
			Name:      "guest_agent_sessions_active",
			Help:      "Total number of active interactive sessions across active guests.",
		}),
		guestAgentRequestsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "bunn",
			Name:      "guest_agent_requests_total",
			Help:      "Total guest agent vsock requests by operation (cumulative, exported from the guest).",
		}, []string{"operation"}),
		guestAgentRequestsFailedTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "bunn",
			Name:      "guest_agent_requests_failed_total",
			Help:      "Total failed guest agent vsock requests by operation (cumulative, exported from the guest).",
		}, []string{"operation"}),
		guestAgentRequestDurationSeconds: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "bunn",
			Name:      "guest_agent_request_duration_seconds_total",
			Help:      "Cumulative duration of guest agent vsock requests in seconds, exported from the guest.",
		}, []string{"operation"}),
		guestAgentConnectionsActive: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "bunn",
			Name:      "guest_agent_connections_active",
			Help:      "Total number of active vsock connections across active guests.",
		}),
		guestAgentConnectionsAcceptedTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "bunn",
			Name:      "guest_agent_connections_accepted_total",
			Help:      "Total vsock connections accepted by the guest agent (cumulative, exported from the guest).",
		}),
		guestAgentProtocolErrorsTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "bunn",
			Name:      "guest_agent_protocol_errors_total",
			Help:      "Total guest agent protocol/framing errors (cumulative, exported from the guest).",
		}),
		guestAgentRequestFailuresTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "bunn",
			Name:      "guest_agent_request_failures_total",
			Help:      "Total guest agent rejected or failed requests (cumulative, exported from the guest).",
		}),
		guestAgentStartupTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "bunn",
			Name:      "guest_agent_startup_total",
			Help:      "Total guest agent startups (cumulative, exported from the guest).",
		}),
		guestAgentShutdownSuccessTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "bunn",
			Name:      "guest_agent_shutdown_success_total",
			Help:      "Total successful guest agent shutdowns (cumulative, exported from the guest).",
		}),
		guestAgentShutdownFailuresTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "bunn",
			Name:      "guest_agent_shutdown_failures_total",
			Help:      "Total failed guest agent shutdowns (cumulative, exported from the guest).",
		}),
		guestAgentTelemetryPollFailures: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "bunn",
			Name:      "guest_agent_telemetry_poll_failures_total",
			Help:      "Total failed host polls of guest-agent telemetry snapshots.",
		}),
		guestAgentState: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "bunn",
			Name:      "guest_agent_state",
			Help:      "Number of active guests in each guest-agent lifecycle state.",
		}, []string{"state"}),
		guestAgentMemoryBytes: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "bunn",
			Name:      "guest_agent_memory_bytes",
			Help:      "Aggregate guest memory in bytes (total/available/used) across active guests.",
		}, []string{"type"}),
		guestAgentProcessCount: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "bunn",
			Name:      "guest_agent_process_count",
			Help:      "Total number of processes visible across active guests.",
		}),
		guestAgentCPUJiffies: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "bunn",
			Name:      "guest_agent_cpu_jiffies",
			Help:      "Aggregate guest CPU time in /proc/stat jiffies across active guests.",
		}, []string{"type"}),
		guestAgentUptimeSeconds: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "bunn",
			Name:      "guest_agent_uptime_seconds",
			Help:      "Maximum uptime in seconds among active guest agents.",
		}),
		guestAgentProcessDurationSeconds: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "bunn",
			Name:      "guest_agent_process_duration_seconds_total",
			Help:      "Cumulative guest process execution duration in seconds, exported from the guest.",
		}),
		guestAgentSessionDurationSeconds: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "bunn",
			Name:      "guest_agent_session_duration_seconds_total",
			Help:      "Cumulative guest interactive session duration in seconds, exported from the guest.",
		}),
		guestGaugeSources: make(map[string]GuestAgentGauges),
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
		m.guestAgentProcessesStartedTotal,
		m.guestAgentProcessesCompletedTotal,
		m.guestAgentProcessesFailedTotal,
		m.guestAgentProcessesRunning,
		m.guestAgentSessionsStartedTotal,
		m.guestAgentSessionsCompletedTotal,
		m.guestAgentSessionsTerminatedTotal,
		m.guestAgentSessionsActive,
		m.guestAgentRequestsTotal,
		m.guestAgentRequestsFailedTotal,
		m.guestAgentRequestDurationSeconds,
		m.guestAgentConnectionsActive,
		m.guestAgentConnectionsAcceptedTotal,
		m.guestAgentProtocolErrorsTotal,
		m.guestAgentRequestFailuresTotal,
		m.guestAgentStartupTotal,
		m.guestAgentShutdownSuccessTotal,
		m.guestAgentShutdownFailuresTotal,
		m.guestAgentTelemetryPollFailures,
		m.guestAgentState,
		m.guestAgentMemoryBytes,
		m.guestAgentProcessCount,
		m.guestAgentCPUJiffies,
		m.guestAgentUptimeSeconds,
		m.guestAgentProcessDurationSeconds,
		m.guestAgentSessionDurationSeconds,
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

// RecordGuestProcessesStarted records delta guest agent process starts.
func (m *Metrics) RecordGuestProcessesStarted(delta uint64) {
	if m == nil || delta == 0 {
		return
	}
	m.guestAgentProcessesStartedTotal.Add(float64(delta))
}

// RecordGuestProcessesCompleted records delta successful guest process completions.
func (m *Metrics) RecordGuestProcessesCompleted(delta uint64) {
	if m == nil || delta == 0 {
		return
	}
	m.guestAgentProcessesCompletedTotal.Add(float64(delta))
}

// RecordGuestProcessesFailed records delta failed guest process completions.
func (m *Metrics) RecordGuestProcessesFailed(delta uint64) {
	if m == nil || delta == 0 {
		return
	}
	m.guestAgentProcessesFailedTotal.Add(float64(delta))
}

// RecordGuestSessionsStarted records delta guest agent session starts.
func (m *Metrics) RecordGuestSessionsStarted(delta uint64) {
	if m == nil || delta == 0 {
		return
	}
	m.guestAgentSessionsStartedTotal.Add(float64(delta))
}

// RecordGuestSessionsCompleted records delta guest session completions.
func (m *Metrics) RecordGuestSessionsCompleted(delta uint64) {
	if m == nil || delta == 0 {
		return
	}
	m.guestAgentSessionsCompletedTotal.Add(float64(delta))
}

// RecordGuestSessionsTerminated records delta guest session terminations.
func (m *Metrics) RecordGuestSessionsTerminated(delta uint64) {
	if m == nil || delta == 0 {
		return
	}
	m.guestAgentSessionsTerminatedTotal.Add(float64(delta))
}

// RecordGuestRequests records delta guest agent vsock requests for an operation.
func (m *Metrics) RecordGuestRequests(delta uint64, operation string) {
	if m == nil || delta == 0 {
		return
	}
	m.guestAgentRequestsTotal.WithLabelValues(normalizeGuestTelemetryOp(operation)).Add(float64(delta))
}

// RecordGuestRequestsAgg records per-operation request count deltas.
func (m *Metrics) RecordGuestRequestsAgg(deltas map[string]uint64) {
	if m == nil || len(deltas) == 0 {
		return
	}
	for op, delta := range deltas {
		m.RecordGuestRequests(delta, op)
	}
}

// RecordGuestRequestFailures records the guest-wide request failure delta.
func (m *Metrics) RecordGuestRequestFailures(delta uint64) {
	if m == nil || delta == 0 {
		return
	}
	m.guestAgentRequestFailuresTotal.Add(float64(delta))
}

// RecordGuestRequestFailuresAgg records per-operation request failure deltas.
func (m *Metrics) RecordGuestRequestFailuresAgg(deltas map[string]uint64) {
	if m == nil {
		return
	}
	for op, delta := range deltas {
		if delta == 0 {
			continue
		}
		m.guestAgentRequestsFailedTotal.WithLabelValues(normalizeGuestTelemetryOp(op)).Add(float64(delta))
	}
}

// RecordGuestRequestDuration records cumulative guest request duration deltas.
func (m *Metrics) RecordGuestRequestDuration(durationNs uint64, operation string) {
	if m == nil {
		return
	}
	if durationNs == 0 {
		return
	}
	m.guestAgentRequestDurationSeconds.WithLabelValues(normalizeGuestTelemetryOp(operation)).Add(float64(durationNs) / 1e9)
}

// RecordGuestConnectionsAccepted records delta guest agent connection accepts.
func (m *Metrics) RecordGuestConnectionsAccepted(delta uint64) {
	if m == nil || delta == 0 {
		return
	}
	m.guestAgentConnectionsAcceptedTotal.Add(float64(delta))
}

// RecordGuestProtocolErrors records delta guest agent protocol errors.
func (m *Metrics) RecordGuestProtocolErrors(delta uint64) {
	if m == nil || delta == 0 {
		return
	}
	m.guestAgentProtocolErrorsTotal.Add(float64(delta))
}

// RecordGuestProcessDuration records a cumulative guest process duration delta.
func (m *Metrics) RecordGuestProcessDuration(deltaNs uint64) {
	if m == nil || deltaNs == 0 {
		return
	}
	m.guestAgentProcessDurationSeconds.Add(float64(deltaNs) / 1e9)
}

// RecordGuestSessionDuration records a cumulative guest session duration delta.
func (m *Metrics) RecordGuestSessionDuration(deltaNs uint64) {
	if m == nil || deltaNs == 0 {
		return
	}
	m.guestAgentSessionDurationSeconds.Add(float64(deltaNs) / 1e9)
}

// RecordGuestLifecycle records guest agent lifecycle counter deltas.
func (m *Metrics) RecordGuestLifecycle(startup, shutdownSuccess, shutdownFailures uint64) {
	if m == nil {
		return
	}
	if startup != 0 {
		m.guestAgentStartupTotal.Add(float64(startup))
	}
	if shutdownSuccess != 0 {
		m.guestAgentShutdownSuccessTotal.Add(float64(shutdownSuccess))
	}
	if shutdownFailures != 0 {
		m.guestAgentShutdownFailuresTotal.Add(float64(shutdownFailures))
	}
}

// RecordGuestTelemetryPollFailure records a failed host request for a guest
// telemetry snapshot.
func (m *Metrics) RecordGuestTelemetryPollFailure() {
	if m != nil {
		m.guestAgentTelemetryPollFailures.Inc()
	}
}

// UpdateGuestAgentGauges replaces one guest's point-in-time values and
// recomputes the process-wide aggregate gauges. Counts, memory, and CPU
// jiffies are summed; uptime is the maximum among active guests.
func (m *Metrics) UpdateGuestAgentGauges(source string, gauges GuestAgentGauges) {
	if m == nil || source == "" {
		return
	}
	m.guestGaugeMu.Lock()
	defer m.guestGaugeMu.Unlock()
	m.guestGaugeSources[source] = gauges
	m.recomputeGuestAgentGaugesLocked()
}

// RemoveGuestAgentGauges removes a guest from all aggregate gauges.
func (m *Metrics) RemoveGuestAgentGauges(source string) {
	if m == nil || source == "" {
		return
	}
	m.guestGaugeMu.Lock()
	defer m.guestGaugeMu.Unlock()
	delete(m.guestGaugeSources, source)
	m.recomputeGuestAgentGaugesLocked()
}

func (m *Metrics) recomputeGuestAgentGaugesLocked() {
	var processes, sessions, connections, memoryTotal, memoryAvailable, memoryUsed float64
	var processCount, cpuUser, cpuSystem, cpuIdle float64
	var uptime float64
	states := map[string]float64{"starting": 0, "ready": 0, "stopping": 0, "stopped": 0, "unknown": 0}
	for _, g := range m.guestGaugeSources {
		processes += float64(g.ProcessesRunning)
		sessions += float64(g.SessionsActive)
		connections += float64(g.ConnectionsActive)
		memoryTotal += float64(g.MemoryTotalBytes)
		memoryAvailable += float64(g.MemoryAvailableBytes)
		memoryUsed += float64(g.MemoryUsedBytes)
		processCount += float64(g.ProcessCount)
		cpuUser += float64(g.CPUUserJiffies)
		cpuSystem += float64(g.CPUSystemJiffies)
		cpuIdle += float64(g.CPUIdleJiffies)
		if g.UptimeSeconds > uptime {
			uptime = g.UptimeSeconds
		}
		state := normalizeGuestAgentState(g.State)
		states[state]++
	}
	m.guestAgentProcessesRunning.Set(processes)
	m.guestAgentSessionsActive.Set(sessions)
	m.guestAgentConnectionsActive.Set(connections)
	m.guestAgentMemoryBytes.WithLabelValues("total").Set(memoryTotal)
	m.guestAgentMemoryBytes.WithLabelValues("available").Set(memoryAvailable)
	m.guestAgentMemoryBytes.WithLabelValues("used").Set(memoryUsed)
	m.guestAgentProcessCount.Set(processCount)
	m.guestAgentCPUJiffies.WithLabelValues("user").Set(cpuUser)
	m.guestAgentCPUJiffies.WithLabelValues("system").Set(cpuSystem)
	m.guestAgentCPUJiffies.WithLabelValues("idle").Set(cpuIdle)
	m.guestAgentUptimeSeconds.Set(uptime)
	for state, count := range states {
		m.guestAgentState.WithLabelValues(state).Set(count)
	}
}

func normalizeGuestAgentState(state string) string {
	switch state {
	case "starting", "ready", "stopping", "stopped":
		return state
	default:
		return "unknown"
	}
}

func normalizeGuestTelemetryOp(op string) string {
	switch op {
	case "protocol", "health", "shutdown", "execute", "cancel",
		"status", "upload_project", "upload_complete", "download_file",
		"session_start", "session_input", "session_resize",
		"session_status", "session_terminate", "session_detach",
		"prepare_snapshot", "sync_filesystems", "freeze_filesystems",
		"thaw_filesystems", "snapshot_ready", "telemetry_snapshot":
		return op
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
