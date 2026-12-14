package vmm

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Omkar-Ugal/bunn-burrow/internal/observability"
)

// GuestTelemetrySnapshot mirrors the guest agent's telemetry_snapshot vsock
// response. Timestamp is guest wall-clock time in RFC3339Nano; counters are
// cumulative since the current agent process started, while the remaining
// resource and active-work fields are sampled gauges.
type GuestTelemetrySnapshot struct {
	Kind string `json:"kind"`

	Snapshot struct {
		Timestamp            string                       `json:"timestamp"`
		State                string                       `json:"state"`
		StartupCount         uint64                       `json:"startup_count"`
		ShutdownSuccess      uint64                       `json:"shutdown_success_total"`
		ShutdownFailures     uint64                       `json:"shutdown_failures_total"`
		UptimeSeconds        float64                      `json:"uptime_seconds"`
		ProcessStarted       uint64                       `json:"process_started_total"`
		ProcessCompleted     uint64                       `json:"process_completed_total"`
		ProcessFailed        uint64                       `json:"process_failed_total"`
		ProcessRunning       int64                        `json:"processes_running"`
		ProcessDuration      uint64                       `json:"process_duration_total_ns"`
		SessionStarted       uint64                       `json:"session_started_total"`
		SessionCompleted     uint64                       `json:"session_completed_total"`
		SessionTerminated    uint64                       `json:"session_terminated_total"`
		SessionActive        int64                        `json:"sessions_active"`
		SessionDuration      uint64                       `json:"session_duration_total_ns"`
		ConnectionsAccepted  uint64                       `json:"connections_accepted_total"`
		ConnectionsActive    int64                        `json:"connections_active"`
		Requests             map[string]GuestRequestStats `json:"requests"`
		ProtocolErrors       uint64                       `json:"protocol_errors_total"`
		RequestFailures      uint64                       `json:"request_failures_total"`
		MemoryTotalBytes     uint64                       `json:"memory_total_bytes"`
		MemoryAvailableBytes uint64                       `json:"memory_available_bytes"`
		MemoryUsedBytes      uint64                       `json:"memory_used_bytes"`
		ProcessCount         uint64                       `json:"process_count"`
		CPUUserJiffies       uint64                       `json:"cpu_user_jiffies"`
		CPUSystemJiffies     uint64                       `json:"cpu_system_jiffies"`
		CPUIdleJiffies       uint64                       `json:"cpu_idle_jiffies"`
	} `json:"snapshot"`
}

// GuestRequestStats mirrors a single operation's aggregated request stats.
type GuestRequestStats struct {
	Count         uint64 `json:"count"`
	Failed        uint64 `json:"failed"`
	TotalDuration uint64 `json:"total_duration_ns"`
}

// GuestTelemetryAggregator converts cumulative guest telemetry snapshots into
// host Prometheus metrics using safe delta aggregation. Counters are cumulative
// on the guest side; the aggregator tracks the last observed value per metric
// and adds only deltas, so repeated snapshots are not double-counted. Older
// timestamped snapshots are ignored to prevent concurrent callers from
// reordering deltas; counter decreases in a newer snapshot identify resets.
type GuestTelemetryAggregator struct {
	mu       sync.Mutex
	metrics  *observability.Metrics
	source   string
	last     *GuestTelemetrySnapshot
	lastTime time.Time
	removed  bool
}

var nextTelemetrySource atomic.Uint64

// NewGuestTelemetryAggregator creates an aggregator that records into the
// given host metrics registry. source is an internal identity, never a metric
// label. If omitted, a unique identity is generated. A nil metrics registry
// disables recording.
func NewGuestTelemetryAggregator(metrics *observability.Metrics, source ...string) *GuestTelemetryAggregator {
	id := ""
	if len(source) != 0 {
		id = source[0]
	}
	if id == "" {
		id = strconv.FormatUint(nextTelemetrySource.Add(1), 10)
	}
	return &GuestTelemetryAggregator{metrics: metrics, source: id}
}

// ApplySnapshot applies a guest telemetry snapshot, computing deltas against
// the previous snapshot and recording them to the host Prometheus metrics.
// It is safe for concurrent use.
func (a *GuestTelemetryAggregator) ApplySnapshot(snap GuestTelemetrySnapshot) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.removed {
		return
	}

	if a.metrics == nil {
		a.last = &snap
		return
	}

	cur := snap.Snapshot
	snapshotTime := parseSnapshotTime(cur.Timestamp)
	if !snapshotTime.IsZero() && !a.lastTime.IsZero() && snapshotTime.Before(a.lastTime) {
		return
	}

	delta := func(cur, prev uint64) uint64 {
		if cur >= prev {
			return cur - prev
		}
		return cur // counter reset (guest restarted)
	}

	var deltaProcStarted, deltaProcCompleted, deltaProcFailed uint64
	var deltaSessStarted, deltaSessCompleted, deltaSessTerminated uint64
	var deltaProtocolErrors, deltaConnAccepted uint64
	var deltaRequestFailures, deltaStartup, deltaShutdownSuccess, deltaShutdownFailures uint64
	var deltaProcessDuration, deltaSessionDuration uint64
	reqDeltas := make(map[string]uint64)
	reqDurationNs := make(map[string]uint64)
	reqFailureDeltas := make(map[string]uint64)

	if a.last != nil {
		prev := a.last.Snapshot
		deltaProcStarted = delta(cur.ProcessStarted, prev.ProcessStarted)
		deltaProcCompleted = delta(cur.ProcessCompleted, prev.ProcessCompleted)
		deltaProcFailed = delta(cur.ProcessFailed, prev.ProcessFailed)
		deltaProcessDuration = delta(cur.ProcessDuration, prev.ProcessDuration)
		deltaSessStarted = delta(cur.SessionStarted, prev.SessionStarted)
		deltaSessCompleted = delta(cur.SessionCompleted, prev.SessionCompleted)
		deltaSessTerminated = delta(cur.SessionTerminated, prev.SessionTerminated)
		deltaSessionDuration = delta(cur.SessionDuration, prev.SessionDuration)
		deltaProtocolErrors = delta(cur.ProtocolErrors, prev.ProtocolErrors)
		deltaConnAccepted = delta(cur.ConnectionsAccepted, prev.ConnectionsAccepted)
		deltaRequestFailures = delta(cur.RequestFailures, prev.RequestFailures)
		deltaStartup = delta(cur.StartupCount, prev.StartupCount)
		deltaShutdownSuccess = delta(cur.ShutdownSuccess, prev.ShutdownSuccess)
		deltaShutdownFailures = delta(cur.ShutdownFailures, prev.ShutdownFailures)

		for name, curStats := range cur.Requests {
			var prevStats GuestRequestStats
			if a.last != nil {
				if ps, ok := prev.Requests[name]; ok {
					prevStats = ps
				}
			}
			reqDeltas[name] = delta(curStats.Count, prevStats.Count)
			reqDurationNs[name] = delta(curStats.TotalDuration, prevStats.TotalDuration)
			reqFailureDeltas[name] = delta(curStats.Failed, prevStats.Failed)
		}
	} else {
		// First snapshot: record the full cumulative values.
		deltaProcStarted = cur.ProcessStarted
		deltaProcCompleted = cur.ProcessCompleted
		deltaProcFailed = cur.ProcessFailed
		deltaProcessDuration = cur.ProcessDuration
		deltaSessStarted = cur.SessionStarted
		deltaSessCompleted = cur.SessionCompleted
		deltaSessTerminated = cur.SessionTerminated
		deltaSessionDuration = cur.SessionDuration
		deltaProtocolErrors = cur.ProtocolErrors
		deltaConnAccepted = cur.ConnectionsAccepted
		deltaRequestFailures = cur.RequestFailures
		deltaStartup = cur.StartupCount
		deltaShutdownSuccess = cur.ShutdownSuccess
		deltaShutdownFailures = cur.ShutdownFailures
		for name, st := range cur.Requests {
			reqDeltas[name] = st.Count
			reqDurationNs[name] = st.TotalDuration
			reqFailureDeltas[name] = st.Failed
		}
	}

	// Record cumulative deltas as counter increments.
	a.metrics.RecordGuestProcessesStarted(deltaProcStarted)
	a.metrics.RecordGuestProcessesCompleted(deltaProcCompleted)
	a.metrics.RecordGuestProcessesFailed(deltaProcFailed)
	a.metrics.RecordGuestSessionsStarted(deltaSessStarted)
	a.metrics.RecordGuestSessionsCompleted(deltaSessCompleted)
	a.metrics.RecordGuestSessionsTerminated(deltaSessTerminated)
	a.metrics.RecordGuestConnectionsAccepted(deltaConnAccepted)
	a.metrics.RecordGuestProtocolErrors(deltaProtocolErrors)
	a.metrics.RecordGuestRequestFailures(deltaRequestFailures)
	a.metrics.RecordGuestRequestFailuresAgg(reqFailureDeltas)
	a.metrics.RecordGuestLifecycle(deltaStartup, deltaShutdownSuccess, deltaShutdownFailures)
	a.metrics.RecordGuestRequestsAgg(reqDeltas)
	for operation, duration := range reqDurationNs {
		a.metrics.RecordGuestRequestDuration(duration, operation)
	}
	a.metrics.RecordGuestProcessDuration(deltaProcessDuration)
	a.metrics.RecordGuestSessionDuration(deltaSessionDuration)
	a.metrics.UpdateGuestAgentGauges(a.source, observability.GuestAgentGauges{
		ProcessesRunning:     cur.ProcessRunning,
		SessionsActive:       cur.SessionActive,
		ConnectionsActive:    cur.ConnectionsActive,
		MemoryTotalBytes:     cur.MemoryTotalBytes,
		MemoryAvailableBytes: cur.MemoryAvailableBytes,
		MemoryUsedBytes:      cur.MemoryUsedBytes,
		ProcessCount:         cur.ProcessCount,
		CPUUserJiffies:       cur.CPUUserJiffies,
		CPUSystemJiffies:     cur.CPUSystemJiffies,
		CPUIdleJiffies:       cur.CPUIdleJiffies,
		State:                cur.State,
		UptimeSeconds:        cur.UptimeSeconds,
	})

	a.last = &snap
	if !snapshotTime.IsZero() {
		a.lastTime = snapshotTime
	}
}

// Remove removes this guest's gauges from the process-wide aggregates.
func (a *GuestTelemetryAggregator) Remove() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.removed {
		return
	}
	a.removed = true
	if a.metrics != nil {
		a.metrics.RemoveGuestAgentGauges(a.source)
	}
}

func (a *GuestTelemetryAggregator) recordPollFailure() {
	if a != nil && a.metrics != nil {
		a.metrics.RecordGuestTelemetryPollFailure()
	}
}

func parseSnapshotTime(timestamp string) time.Time {
	if timestamp == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, timestamp)
	if err != nil {
		return time.Time{}
	}
	return t
}

// GuestTelemetryPoller polls the guest agent's telemetry_snapshot endpoint
// over vsock at a fixed interval and applies each snapshot to an aggregator.
type GuestTelemetryPoller struct {
	transport  func() *Transport
	port       uint32
	aggregator *GuestTelemetryAggregator
	interval   time.Duration
	running    func() bool
	vmExit     <-chan struct{}

	mu       sync.Mutex
	cancel   context.CancelFunc
	doneCh   chan struct{}
	stopDone chan struct{}
	started  bool
	stopped  bool
	stopErr  error
}

// NewGuestTelemetryPoller creates a poller that fetches telemetry from the
// guest agent via the given transport factory and port. The factory is used
// to obtain the current vsock transport for each poll (it may be nil before
// the VM is running).
func NewGuestTelemetryPoller(transport func() *Transport, port uint32, aggregator *GuestTelemetryAggregator, running func() bool, vmExit <-chan struct{}) *GuestTelemetryPoller {
	return &GuestTelemetryPoller{
		transport:  transport,
		port:       port,
		aggregator: aggregator,
		interval:   10 * time.Second,
		doneCh:     make(chan struct{}),
		stopDone:   make(chan struct{}),
		running:    running,
		vmExit:     vmExit,
	}
}

// Start begins polling in the background until Stop is called or ctx is
// cancelled.
func (p *GuestTelemetryPoller) Start(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	p.mu.Lock()
	if p.started || p.stopped {
		p.mu.Unlock()
		return
	}
	pollCtx, cancel := context.WithCancel(ctx)
	p.cancel = cancel
	p.started = true
	p.mu.Unlock()
	go p.loop(pollCtx)
}

// Stop halts polling and attempts one final telemetry snapshot. It is
// idempotent.
func (p *GuestTelemetryPoller) Stop(ctx context.Context) error {
	p.mu.Lock()
	if p.stopped {
		stopDone := p.stopDone
		p.mu.Unlock()
		<-stopDone
		p.mu.Lock()
		err := p.stopErr
		p.mu.Unlock()
		return err
	}
	p.stopped = true
	started := p.started
	cancel := p.cancel
	if !started {
		close(p.doneCh)
	}
	p.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if started {
		<-p.doneCh
	}

	var err error
	if started && p.isRunning() {
		if ctx == nil {
			ctx = context.Background()
		}
		finalCtx, cancelFinal := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		err = p.pollOnce(finalCtx)
		cancelFinal()
		if err != nil {
			p.aggregator.recordPollFailure()
		}
	}
	if p.aggregator != nil {
		p.aggregator.Remove()
	}
	p.mu.Lock()
	p.stopErr = err
	close(p.stopDone)
	p.mu.Unlock()
	return err
}

func (p *GuestTelemetryPoller) loop(ctx context.Context) {
	defer func() {
		close(p.doneCh)
		p.mu.Lock()
		stopped := p.stopped
		p.mu.Unlock()
		if !stopped && p.aggregator != nil {
			p.aggregator.Remove()
		}
	}()
	ticker := time.NewTicker(p.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-p.vmExit:
			return
		case <-ticker.C:
			if !p.isRunning() {
				return
			}
			pollCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := p.pollOnce(pollCtx)
			cancel()
			if err != nil {
				p.aggregator.recordPollFailure()
				if !p.isRunning() {
					return
				}
			}
		}
	}
}

func (p *GuestTelemetryPoller) isRunning() bool {
	return p.running == nil || p.running()
}

func (p *GuestTelemetryPoller) pollOnce(ctx context.Context) error {
	if p.transport == nil {
		return fmt.Errorf("vsock transport unavailable")
	}
	tr := p.transport()
	if tr == nil || p.port == 0 {
		return fmt.Errorf("vsock transport unavailable")
	}

	resp, err := tr.sendRequestUseNumber(ctx, p.port, map[string]any{"kind": "telemetry_snapshot"})
	if err != nil {
		return fmt.Errorf("telemetry snapshot request: %w", err)
	}

	snap, err := decodeTelemetrySnapshot(resp)
	if err != nil {
		return fmt.Errorf("decode telemetry snapshot: %w", err)
	}

	if p.aggregator != nil {
		p.aggregator.ApplySnapshot(*snap)
	}
	return nil
}

// decodeTelemetrySnapshot decodes a telemetry_snapshot response map into a
// GuestTelemetrySnapshot.
func decodeTelemetrySnapshot(resp map[string]any) (*GuestTelemetrySnapshot, error) {
	if resp == nil {
		return nil, fmt.Errorf("nil response")
	}
	kind, ok := resp["kind"].(string)
	if !ok || kind != "telemetry_snapshot" {
		return nil, fmt.Errorf("unexpected telemetry response kind %q", kind)
	}
	snapshotRaw, ok := resp["snapshot"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("missing snapshot object in response")
	}
	required := []string{
		"timestamp", "state", "startup_count", "shutdown_success_total",
		"shutdown_failures_total", "uptime_seconds", "process_started_total",
		"process_completed_total", "process_failed_total", "processes_running",
		"process_duration_total_ns", "session_started_total", "session_completed_total",
		"session_terminated_total", "sessions_active", "session_duration_total_ns",
		"connections_accepted_total", "connections_active", "requests",
		"protocol_errors_total", "request_failures_total", "memory_total_bytes",
		"memory_available_bytes", "memory_used_bytes", "process_count",
		"cpu_user_jiffies", "cpu_system_jiffies", "cpu_idle_jiffies",
	}
	for _, field := range required {
		value, ok := snapshotRaw[field]
		if !ok || value == nil {
			return nil, fmt.Errorf("telemetry snapshot missing field %q", field)
		}
	}
	requests, ok := snapshotRaw["requests"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("telemetry snapshot requests must be an object")
	}
	for operation, rawStats := range requests {
		stats, ok := rawStats.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("telemetry snapshot request stats for %q must be an object", operation)
		}
		for _, field := range []string{"count", "failed", "total_duration_ns"} {
			if value, ok := stats[field]; !ok || value == nil {
				return nil, fmt.Errorf("telemetry snapshot request stats for %q missing field %q", operation, field)
			}
		}
	}

	b, err := json.Marshal(snapshotRaw)
	if err != nil {
		return nil, err
	}
	var snap GuestTelemetrySnapshot
	if err := json.Unmarshal(b, &snap.Snapshot); err != nil {
		return nil, err
	}
	if _, err := time.Parse(time.RFC3339Nano, snap.Snapshot.Timestamp); err != nil {
		return nil, fmt.Errorf("invalid telemetry snapshot timestamp: %w", err)
	}
	if snap.Snapshot.ProcessRunning < 0 || snap.Snapshot.SessionActive < 0 || snap.Snapshot.ConnectionsActive < 0 {
		return nil, fmt.Errorf("telemetry snapshot contains a negative active count")
	}
	if snap.Snapshot.UptimeSeconds < 0 {
		return nil, fmt.Errorf("telemetry snapshot contains negative uptime")
	}
	switch snap.Snapshot.State {
	case "starting", "ready", "stopping", "stopped":
	default:
		return nil, fmt.Errorf("invalid telemetry snapshot state %q", snap.Snapshot.State)
	}
	snap.Kind = kind
	return &snap, nil
}
