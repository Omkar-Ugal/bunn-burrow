package guestagent

import (
	"bufio"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// operationStats tracks the count and cumulative duration of a single
// request operation. Label values are bounded by normalizeTelemetryOperation
// so there is no unbounded label cardinality.
type operationStats struct {
	Count         uint64 `json:"count"`
	Failed        uint64 `json:"failed"`
	TotalDuration uint64 `json:"total_duration_ns"`
}

// TelemetrySnapshot is a point-in-time export of all guest-agent telemetry.
// It is produced by Telemetry.Snapshot and sent to the host over vsock in
// response to a telemetry_snapshot request. All fields are cumulative
// counters (since agent start) or current gauges; no sensitive guest data
// (process arguments, environment variables, filesystem contents) is included.
type TelemetrySnapshot struct {
	// Timestamp is the snapshot wall-clock time in RFC3339Nano UTC.
	Timestamp string `json:"timestamp"`

	// Agent lifecycle.
	State            string  `json:"state"`
	StartupCount     uint64  `json:"startup_count"`
	ShutdownSuccess  uint64  `json:"shutdown_success_total"`
	ShutdownFailures uint64  `json:"shutdown_failures_total"`
	UptimeSeconds    float64 `json:"uptime_seconds"`

	// Process execution.
	ProcessStarted   uint64 `json:"process_started_total"`
	ProcessCompleted uint64 `json:"process_completed_total"`
	ProcessFailed    uint64 `json:"process_failed_total"`
	ProcessRunning   int64  `json:"processes_running"`
	ProcessDuration  uint64 `json:"process_duration_total_ns"`

	// Interactive sessions.
	SessionStarted    uint64 `json:"session_started_total"`
	SessionCompleted  uint64 `json:"session_completed_total"`
	SessionTerminated uint64 `json:"session_terminated_total"`
	SessionActive     int64  `json:"sessions_active"`
	SessionDuration   uint64 `json:"session_duration_total_ns"`

	// Vsock server.
	ConnectionsAccepted uint64 `json:"connections_accepted_total"`
	ConnectionsActive   int64  `json:"connections_active"`

	// Requests by normalized operation.
	Requests map[string]operationStats `json:"requests"`

	// Errors.
	ProtocolErrors  uint64 `json:"protocol_errors_total"`
	RequestFailures uint64 `json:"request_failures_total"`

	// Resource information (collected on demand, cheaply, inside the guest).
	MemoryTotalBytes     uint64 `json:"memory_total_bytes"`
	MemoryAvailableBytes uint64 `json:"memory_available_bytes"`
	MemoryUsedBytes      uint64 `json:"memory_used_bytes"`
	ProcessCount         uint64 `json:"process_count"`
	CPUUserJiffies       uint64 `json:"cpu_user_jiffies"`
	CPUSystemJiffies     uint64 `json:"cpu_system_jiffies"`
	CPUIdleJiffies       uint64 `json:"cpu_idle_jiffies"`
}

// Telemetry is a concurrency-safe, lightweight telemetry collector for the
// guest agent. It uses only the Go standard library and tracks cumulative
// counters and current gauges. A zero Telemetry is not usable; use NewTelemetry.
type Telemetry struct {
	// requests guards the per-operation stats map.
	mu       sync.Mutex
	requests map[string]*operationStats

	// Agent lifecycle (lock-free).
	startupCount     atomic.Uint64
	shutdownSuccess  atomic.Uint64
	shutdownFailures atomic.Uint64
	state            atomic.Value
	startTime        time.Time

	// Process execution (lock-free).
	processStarted   atomic.Uint64
	processCompleted atomic.Uint64
	processFailed    atomic.Uint64
	processRunning   atomic.Int64
	processDuration  atomic.Uint64

	// Interactive sessions (lock-free).
	sessionStarted    atomic.Uint64
	sessionCompleted  atomic.Uint64
	sessionTerminated atomic.Uint64
	sessionActive     atomic.Int64
	sessionDuration   atomic.Uint64

	// Vsock server (lock-free).
	connectionsAccepted atomic.Uint64
	connectionsActive   atomic.Int64

	// Errors (lock-free).
	protocolErrors  atomic.Uint64
	requestFailures atomic.Uint64

	// Resource information (refreshed on each Snapshot, lock-free).
	memoryTotal      atomic.Uint64
	memoryAvailable  atomic.Uint64
	memoryUsed       atomic.Uint64
	processCount     atomic.Uint64
	cpuUserJiffies   atomic.Uint64
	cpuSystemJiffies atomic.Uint64
	cpuIdleJiffies   atomic.Uint64
}

// NewTelemetry creates a telemetry collector. The agent's start time is
// recorded at construction so uptime can be reported.
func NewTelemetry() *Telemetry {
	t := &Telemetry{
		requests:  make(map[string]*operationStats),
		startTime: time.Now(),
	}
	t.state.Store(string(StateStarting))
	return t
}

// normalizeTelemetryOperation maps an arbitrary request kind to a bounded set
// of operation labels so the telemetry snapshot never exposes unbounded
// cardinality.
func normalizeTelemetryOperation(operation string) string {
	switch operation {
	case "protocol", "health", "shutdown", "execute", "cancel",
		"status", "upload_project", "upload_complete", "download_file",
		"session_start", "session_input", "session_resize",
		"session_status", "session_terminate", "session_detach",
		"prepare_snapshot", "sync_filesystems", "freeze_filesystems",
		"thaw_filesystems", "snapshot_ready", "telemetry_snapshot":
		return operation
	default:
		return "other"
	}
}

// AgentStarted records a successful agent startup transition to the ready state.
func (t *Telemetry) AgentStarted() {
	if t == nil {
		return
	}
	t.startupCount.Add(1)
	t.state.Store(string(StateReady))
}

// AgentState records the current lifecycle state.
func (t *Telemetry) AgentState(state State) {
	if t == nil {
		return
	}
	t.state.Store(string(state))
}

// AgentShutdown records a shutdown outcome. success indicates whether the
// shutdown completed cleanly.
func (t *Telemetry) AgentShutdown(success bool) {
	if t == nil {
		return
	}
	if success {
		t.shutdownSuccess.Add(1)
	} else {
		t.shutdownFailures.Add(1)
	}
	t.state.Store(string(StateStopped))
}

// ProcessStarted records that a new process has been launched.
func (t *Telemetry) ProcessStarted() {
	if t == nil {
		return
	}
	t.processStarted.Add(1)
	t.processRunning.Add(1)
}

// ProcessCompleted records a successful process completion.
func (t *Telemetry) ProcessCompleted(duration time.Duration) {
	if t == nil {
		return
	}
	t.processCompleted.Add(1)
	t.processRunning.Add(-1)
	t.processDuration.Add(uint64(duration))
}

// ProcessFailed records a failed process completion.
func (t *Telemetry) ProcessFailed(duration time.Duration) {
	if t == nil {
		return
	}
	t.processFailed.Add(1)
	t.processRunning.Add(-1)
	t.processDuration.Add(uint64(duration))
}

// SessionStarted records that a new interactive session has been launched.
func (t *Telemetry) SessionStarted() {
	if t == nil {
		return
	}
	t.sessionStarted.Add(1)
	t.sessionActive.Add(1)
}

// SessionCompleted records a session that ended naturally.
func (t *Telemetry) SessionCompleted(duration time.Duration) {
	if t == nil {
		return
	}
	t.sessionCompleted.Add(1)
	t.sessionActive.Add(-1)
	t.sessionDuration.Add(uint64(duration))
}

// SessionTerminated records a session that was explicitly terminated.
func (t *Telemetry) SessionTerminated(duration time.Duration) {
	if t == nil {
		return
	}
	t.sessionTerminated.Add(1)
	t.sessionActive.Add(-1)
	t.sessionDuration.Add(uint64(duration))
}

// ConnectionAccepted records a new vsock connection.
func (t *Telemetry) ConnectionAccepted() {
	if t == nil {
		return
	}
	t.connectionsAccepted.Add(1)
	t.connectionsActive.Add(1)
}

// ConnectionClosed records the closure of a vsock connection.
func (t *Telemetry) ConnectionClosed() {
	if t == nil {
		return
	}
	t.connectionsActive.Add(-1)
}

// ObserveRequest records a completed vsock request for the given operation,
// duration, and outcome.
func (t *Telemetry) ObserveRequest(operation string, duration time.Duration, err error) {
	if t == nil {
		return
	}

	operation = normalizeTelemetryOperation(operation)
	if err != nil {
		t.requestFailures.Add(1)
	}

	t.mu.Lock()
	stats := t.requests[operation]
	if stats == nil {
		stats = &operationStats{}
		t.requests[operation] = stats
	}
	stats.Count++
	if err != nil {
		stats.Failed++
	}
	stats.TotalDuration += uint64(duration)
	t.mu.Unlock()
}

// RecordRequestFailure records a request rejected while writing its response.
func (t *Telemetry) RecordRequestFailure() {
	if t != nil {
		t.requestFailures.Add(1)
	}
}

// RecordProtocolError records a protocol or framing error.
func (t *Telemetry) RecordProtocolError() {
	if t != nil {
		t.protocolErrors.Add(1)
	}
}

// collectResources reads cheap, reliably available guest resource information
// (/proc/meminfo, /proc/stat, /proc PIDs) and updates the atomic resource
// gauges. It never blocks the caller for long and ignores read failures so
// telemetry never interferes with agent operation.
func (t *Telemetry) collectResources() {
	if t == nil {
		return
	}

	// Memory from /proc/meminfo.
	if data, err := os.ReadFile("/proc/meminfo"); err == nil {
		var total, available uint64
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			switch {
			case strings.HasPrefix(line, "MemTotal:"):
				total = parseProcMeminfoKb(strings.TrimPrefix(line, "MemTotal:"))
			case strings.HasPrefix(line, "MemAvailable:"):
				available = parseProcMeminfoKb(strings.TrimPrefix(line, "MemAvailable:"))
			}
		}
		t.memoryTotal.Store(total * 1024)
		t.memoryAvailable.Store(available * 1024)
		if total >= available {
			t.memoryUsed.Store((total - available) * 1024)
		}
	}

	// CPU jiffies from /proc/stat (aggregate "cpu" line).
	if data, err := os.ReadFile("/proc/stat"); err == nil {
		scanner := bufio.NewReader(strings.NewReader(string(data)))
		for {
			line, err := scanner.ReadString('\n')
			if strings.HasPrefix(line, "cpu ") {
				fields := strings.Fields(line)
				if len(fields) >= 5 {
					if v, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
						t.cpuUserJiffies.Store(v)
					}
					if v, err := strconv.ParseUint(fields[3], 10, 64); err == nil {
						t.cpuSystemJiffies.Store(v)
					}
					if v, err := strconv.ParseUint(fields[4], 10, 64); err == nil {
						t.cpuIdleJiffies.Store(v)
					}
				}
				break
			}
			if err != nil {
				break
			}
		}
	}

	// Process count from /proc directory entries.
	if entries, err := os.ReadDir("/proc"); err == nil {
		var count uint64
		for _, entry := range entries {
			if entry.IsDir() {
				if _, err := strconv.ParseUint(entry.Name(), 10, 64); err == nil {
					count++
				}
			}
		}
		t.processCount.Store(count)
	}
}

func parseProcMeminfoKb(s string) uint64 {
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(s, "kB")
	s = strings.TrimSpace(s)
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0
	}
	return v
}

func loadState(v atomic.Value) string {
	if val := v.Load(); val != nil {
		if s, ok := val.(string); ok {
			return s
		}
	}
	return string(StateStarting)
}

// Snapshot returns a telemetry snapshot with individually atomic cumulative
// counters and current gauges. Resource information is collected on demand;
// concurrent activity can therefore make fields reflect nearby instants. The
// snapshot is safe to call concurrently.
func (t *Telemetry) Snapshot() TelemetrySnapshot {
	if t == nil {
		return TelemetrySnapshot{}
	}

	t.collectResources()

	t.mu.Lock()
	requests := make(map[string]operationStats, len(t.requests))
	for name, stats := range t.requests {
		requests[name] = *stats
	}
	t.mu.Unlock()

	return TelemetrySnapshot{
		Timestamp:            time.Now().UTC().Format(time.RFC3339Nano),
		State:                loadState(t.state),
		StartupCount:         t.startupCount.Load(),
		ShutdownSuccess:      t.shutdownSuccess.Load(),
		ShutdownFailures:     t.shutdownFailures.Load(),
		UptimeSeconds:        time.Since(t.startTime).Seconds(),
		ProcessStarted:       t.processStarted.Load(),
		ProcessCompleted:     t.processCompleted.Load(),
		ProcessFailed:        t.processFailed.Load(),
		ProcessRunning:       t.processRunning.Load(),
		ProcessDuration:      t.processDuration.Load(),
		SessionStarted:       t.sessionStarted.Load(),
		SessionCompleted:     t.sessionCompleted.Load(),
		SessionTerminated:    t.sessionTerminated.Load(),
		SessionActive:        t.sessionActive.Load(),
		SessionDuration:      t.sessionDuration.Load(),
		ConnectionsAccepted:  t.connectionsAccepted.Load(),
		ConnectionsActive:    t.connectionsActive.Load(),
		Requests:             requests,
		ProtocolErrors:       t.protocolErrors.Load(),
		RequestFailures:      t.requestFailures.Load(),
		MemoryTotalBytes:     t.memoryTotal.Load(),
		MemoryAvailableBytes: t.memoryAvailable.Load(),
		MemoryUsedBytes:      t.memoryUsed.Load(),
		ProcessCount:         t.processCount.Load(),
		CPUUserJiffies:       t.cpuUserJiffies.Load(),
		CPUSystemJiffies:     t.cpuSystemJiffies.Load(),
		CPUIdleJiffies:       t.cpuIdleJiffies.Load(),
	}
}

// MarshalJSON implements json.Marshaler so TelemetrySnapshot can be embedded
// in a JSON response without a top-level type mismatch.
func (s TelemetrySnapshot) MarshalJSON() ([]byte, error) {
	type alias TelemetrySnapshot
	return json.Marshal(alias(s))
}
