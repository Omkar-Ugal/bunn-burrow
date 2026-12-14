package vmm

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Omkar-Ugal/bunn-burrow/internal/observability"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"
)

func newAggregator() (*GuestTelemetryAggregator, *observability.Metrics) {
	m := observability.NewMetrics()
	return NewGuestTelemetryAggregator(m), m
}

func snapshot(processStarted, processCompleted, processFailed uint64, sessionsActive int64, requests map[string]GuestRequestStats) GuestTelemetrySnapshot {
	s := GuestTelemetrySnapshot{}
	s.Snapshot.ProcessStarted = processStarted
	s.Snapshot.ProcessCompleted = processCompleted
	s.Snapshot.ProcessFailed = processFailed
	s.Snapshot.SessionActive = sessionsActive
	s.Snapshot.Requests = requests
	return s
}

func TestGuestTelemetryFirstSnapshotFullValues(t *testing.T) {
	agg, m := newAggregator()
	snap := snapshot(5, 3, 1, 2, map[string]GuestRequestStats{
		"execute": {Count: 10, TotalDuration: 1000},
	})
	agg.ApplySnapshot(snap)

	require.Equal(t, uint64(5), counterValue(gatherFamily(t, m, "bunn_guest_agent_processes_started_total"), nil))
	require.Equal(t, uint64(3), counterValue(gatherFamily(t, m, "bunn_guest_agent_processes_completed_total"), nil))
	require.Equal(t, uint64(1), counterValue(gatherFamily(t, m, "bunn_guest_agent_processes_failed_total"), nil))
	require.Equal(t, uint64(10), counterValue(gatherFamily(t, m, "bunn_guest_agent_requests_total"), map[string]string{"operation": "execute"}))
	require.Equal(t, float64(2), gaugeValue(gatherFamily(t, m, "bunn_guest_agent_sessions_active"), map[string]string{}))
}

func TestGuestTelemetryDeltaAggregationNoDoubleCount(t *testing.T) {
	agg, m := newAggregator()

	agg.ApplySnapshot(snapshot(5, 3, 1, 0, nil))
	agg.ApplySnapshot(snapshot(5, 3, 1, 0, nil)) // duplicate: no change

	require.Equal(t, uint64(5), counterValue(gatherFamily(t, m, "bunn_guest_agent_processes_started_total"), nil))
	require.Equal(t, uint64(3), counterValue(gatherFamily(t, m, "bunn_guest_agent_processes_completed_total"), nil))

	agg.ApplySnapshot(snapshot(8, 4, 1, 0, nil)) // +3 started, +1 completed

	require.Equal(t, uint64(8), counterValue(gatherFamily(t, m, "bunn_guest_agent_processes_started_total"), nil))
	require.Equal(t, uint64(4), counterValue(gatherFamily(t, m, "bunn_guest_agent_processes_completed_total"), nil))
}

func TestGuestTelemetryCounterReset(t *testing.T) {
	agg, m := newAggregator()

	first := snapshot(10, 5, 0, 0, map[string]GuestRequestStats{
		"execute": {Count: 8, TotalDuration: 9_000_000_000},
	})
	first.Snapshot.ProcessDuration = 11_000_000_000
	agg.ApplySnapshot(first)
	// Guest restarted: counters reset to 3.
	reset := snapshot(3, 1, 0, 0, map[string]GuestRequestStats{
		"execute": {Count: 2, TotalDuration: 1_500_000_000},
	})
	reset.Snapshot.ProcessDuration = 2_000_000_000
	agg.ApplySnapshot(reset)

	// Delta handles reset: treat as fresh start of 3 (not negative).
	require.Equal(t, uint64(13), counterValue(gatherFamily(t, m, "bunn_guest_agent_processes_started_total"), nil))
	require.InDelta(t, 13.0, counterFloat(gatherFamily(t, m, "bunn_guest_agent_process_duration_seconds_total"), nil), 0.000001)
	require.InDelta(t, 10.5, counterFloat(gatherFamily(t, m, "bunn_guest_agent_request_duration_seconds_total"), map[string]string{"operation": "execute"}), 0.000001)
}

func TestGuestTelemetryAggregatesConcurrentSandboxes(t *testing.T) {
	m := observability.NewMetrics()
	first := NewGuestTelemetryAggregator(m, "vm-a")
	second := NewGuestTelemetryAggregator(m, "vm-b")

	a := snapshot(1, 0, 0, 2, nil)
	a.Snapshot.ProcessRunning = 3
	a.Snapshot.ConnectionsActive = 4
	a.Snapshot.MemoryTotalBytes = 100
	a.Snapshot.MemoryAvailableBytes = 60
	a.Snapshot.MemoryUsedBytes = 40
	a.Snapshot.ProcessCount = 8
	a.Snapshot.CPUUserJiffies = 10
	a.Snapshot.CPUSystemJiffies = 20
	a.Snapshot.CPUIdleJiffies = 30
	a.Snapshot.State = "ready"
	a.Snapshot.UptimeSeconds = 12

	b := snapshot(2, 0, 0, 5, nil)
	b.Snapshot.ProcessRunning = 7
	b.Snapshot.ConnectionsActive = 6
	b.Snapshot.MemoryTotalBytes = 300
	b.Snapshot.MemoryAvailableBytes = 120
	b.Snapshot.MemoryUsedBytes = 180
	b.Snapshot.ProcessCount = 11
	b.Snapshot.CPUUserJiffies = 40
	b.Snapshot.CPUSystemJiffies = 50
	b.Snapshot.CPUIdleJiffies = 60
	b.Snapshot.State = "stopping"
	b.Snapshot.UptimeSeconds = 20

	first.ApplySnapshot(a)
	second.ApplySnapshot(b)
	assertGuestAggregate(t, m, 10, 7, 10, 400, 180, 220, 19, 50, 70, 90, 20)
	require.Equal(t, float64(1), gaugeValue(gatherFamily(t, m, "bunn_guest_agent_state"), map[string]string{"state": "ready"}))
	require.Equal(t, float64(1), gaugeValue(gatherFamily(t, m, "bunn_guest_agent_state"), map[string]string{"state": "stopping"}))

	a.Snapshot.ProcessRunning = 9
	a.Snapshot.MemoryUsedBytes = 45
	a.Snapshot.CPUUserJiffies = 15
	first.ApplySnapshot(a)
	assertGuestAggregate(t, m, 16, 7, 10, 400, 180, 225, 19, 55, 70, 90, 20)

	first.Remove()
	assertGuestAggregate(t, m, 7, 5, 6, 300, 120, 180, 11, 40, 50, 60, 20)
	first.Remove()
	require.NotContains(t, metricLabelNames(gatherFamily(t, m, "bunn_guest_agent_processes_running")), "vm_id")
}

func TestGuestTelemetryDurationCountersAndDuplicateSnapshots(t *testing.T) {
	agg, m := newAggregator()
	snap := snapshot(0, 2, 0, 0, map[string]GuestRequestStats{
		"execute": {Count: 2, TotalDuration: 1_500_000_000},
	})
	snap.Snapshot.ProcessDuration = 2_250_000_000
	snap.Snapshot.SessionDuration = 3_750_000_000
	agg.ApplySnapshot(snap)
	agg.ApplySnapshot(snap)

	requestDuration := gatherFamily(t, m, "bunn_guest_agent_request_duration_seconds_total")
	processDuration := gatherFamily(t, m, "bunn_guest_agent_process_duration_seconds_total")
	sessionDuration := gatherFamily(t, m, "bunn_guest_agent_session_duration_seconds_total")
	require.Equal(t, dto.MetricType_COUNTER, requestDuration.GetType())
	require.Equal(t, dto.MetricType_COUNTER, processDuration.GetType())
	require.Equal(t, dto.MetricType_COUNTER, sessionDuration.GetType())
	require.InDelta(t, 1.5, counterFloat(requestDuration, map[string]string{"operation": "execute"}), 0.000001)
	require.InDelta(t, 2.25, counterFloat(processDuration, nil), 0.000001)
	require.InDelta(t, 3.75, counterFloat(sessionDuration, nil), 0.000001)
	require.Nil(t, gatherFamily(t, m, "bunn_guest_agent_request_duration_seconds"))
}

func TestGuestTelemetryIgnoresOutOfOrderSnapshots(t *testing.T) {
	agg, m := newAggregator()
	newer := snapshot(9, 0, 0, 0, nil)
	newer.Snapshot.Timestamp = "2026-12-14T01:00:02Z"
	newer.Snapshot.UptimeSeconds = 200
	older := snapshot(3, 0, 0, 0, nil)
	older.Snapshot.Timestamp = "2026-12-14T01:00:01Z"
	older.Snapshot.UptimeSeconds = 100

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		agg.ApplySnapshot(newer)
	}()
	go func() {
		defer wg.Done()
		agg.ApplySnapshot(older)
	}()
	wg.Wait()
	require.Equal(t, uint64(9), counterValue(gatherFamily(t, m, "bunn_guest_agent_processes_started_total"), nil))
}

func TestGuestTelemetryNilMetrics(t *testing.T) {
	agg := NewGuestTelemetryAggregator(nil)
	require.NotPanics(t, func() { agg.ApplySnapshot(snapshot(1, 1, 0, 0, nil)) })
}

func TestGuestTelemetryDecodeSnapshot(t *testing.T) {
	resp := validTelemetryResponse()
	snapshotMap := resp["snapshot"].(map[string]any)
	snapshotMap["process_started_total"] = uint64(4)
	snapshotMap["process_completed_total"] = uint64(2)
	snapshotMap["processes_running"] = int64(1)
	snapshotMap["sessions_active"] = int64(0)
	snapshotMap["connections_accepted_total"] = uint64(3)
	snapshotMap["connections_active"] = int64(1)
	snapshotMap["requests"] = map[string]any{
		"execute": map[string]any{"count": uint64(4), "total_duration_ns": uint64(4000000), "failed": uint64(0)},
	}
	snapshotMap["memory_total_bytes"] = uint64(1024)
	snapshotMap["uptime_seconds"] = 3600.0
	snap, err := decodeTelemetrySnapshot(resp)
	require.NoError(t, err)
	require.Equal(t, "telemetry_snapshot", snap.Kind)
	require.Equal(t, uint64(4), snap.Snapshot.ProcessStarted)
	require.Equal(t, int64(1), snap.Snapshot.ProcessRunning)
	require.Equal(t, uint64(4), snap.Snapshot.Requests["execute"].Count)
	require.Equal(t, uint64(4000000), snap.Snapshot.Requests["execute"].TotalDuration)
	require.Equal(t, 3600.0, snap.Snapshot.UptimeSeconds)
}

func TestGuestTelemetryDecodeMissingSnapshot(t *testing.T) {
	_, err := decodeTelemetrySnapshot(map[string]any{"kind": "telemetry_snapshot"})
	require.Error(t, err)
	_, err = decodeTelemetrySnapshot(nil)
	require.Error(t, err)
	_, err = decodeTelemetrySnapshot(map[string]any{"kind": "error", "message": "unknown kind"})
	require.Error(t, err)
	malformed := validTelemetryResponse()
	delete(malformed["snapshot"].(map[string]any), "process_count")
	_, err = decodeTelemetrySnapshot(malformed)
	require.Error(t, err)
	malformed = validTelemetryResponse()
	malformed["snapshot"].(map[string]any)["connections_active"] = nil
	_, err = decodeTelemetrySnapshot(malformed)
	require.Error(t, err)
}

func TestGuestTelemetryDecodePreservesLargeCounters(t *testing.T) {
	resp := validTelemetryResponse()
	resp["snapshot"].(map[string]any)["process_started_total"] = json.Number("9007199254740993")
	snap, err := decodeTelemetrySnapshot(resp)
	require.NoError(t, err)
	require.Equal(t, uint64(9007199254740993), snap.Snapshot.ProcessStarted)
}

func TestGuestTelemetryPollerSurvivesStartupContextCancellation(t *testing.T) {
	socketPath, requests, cleanup := startTelemetrySocket(t)
	defer cleanup()

	m := observability.NewMetrics()
	agg := NewGuestTelemetryAggregator(m, "cancel-test")
	poller := NewGuestTelemetryPoller(func() *Transport { return NewTransport(socketPath, 3) }, 8080, agg, nil, nil)
	poller.interval = time.Millisecond
	parent, cancel := context.WithCancel(context.WithValue(context.Background(), struct{}{}, "startup"))
	poller.Start(guestTelemetryContext(parent))
	cancel()

	select {
	case <-requests:
	case <-time.After(time.Second):
		t.Fatal("poller stopped when startup context was cancelled")
	}
	require.NoError(t, poller.Stop(context.Background()))
}

func TestGuestTelemetryPollerConcurrentShutdown(t *testing.T) {
	socketPath, requests, cleanup := startTelemetrySocket(t)
	defer cleanup()

	m := observability.NewMetrics()
	agg := NewGuestTelemetryAggregator(m, "concurrent-stop")
	poller := NewGuestTelemetryPoller(func() *Transport { return NewTransport(socketPath, 3) }, 8080, agg, nil, nil)
	poller.interval = time.Millisecond
	poller.Start(context.Background())
	select {
	case <-requests:
	case <-time.After(time.Second):
		t.Fatal("poller did not perform a snapshot")
	}

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- poller.Stop(context.Background())
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	require.Equal(t, uint64(7), counterValue(gatherFamily(t, m, "bunn_guest_agent_processes_started_total"), nil))
	require.Equal(t, float64(0), gaugeValue(gatherFamily(t, m, "bunn_guest_agent_processes_running"), nil))
}

func TestGuestTelemetryFailedPollPreservesLastSnapshot(t *testing.T) {
	socketPath, _, cleanup := startTelemetrySocketWithResponse(t, func() map[string]any {
		response := validTelemetryResponse()
		delete(response["snapshot"].(map[string]any), "process_count")
		response["snapshot"].(map[string]any)["process_started_total"] = uint64(100)
		return response
	})
	defer cleanup()

	m := observability.NewMetrics()
	agg := NewGuestTelemetryAggregator(m, "failed-poll")
	initial := snapshot(4, 0, 0, 1, nil)
	initial.Snapshot.ProcessRunning = 2
	agg.ApplySnapshot(initial)
	poller := NewGuestTelemetryPoller(func() *Transport { return NewTransport(socketPath, 3) }, 8080, agg, nil, nil)
	poller.interval = time.Millisecond
	poller.Start(context.Background())

	require.Eventually(t, func() bool {
		return counterValue(gatherFamily(t, m, "bunn_guest_agent_telemetry_poll_failures_total"), nil) > 0
	}, time.Second, time.Millisecond)
	require.Equal(t, uint64(4), counterValue(gatherFamily(t, m, "bunn_guest_agent_processes_started_total"), nil))
	require.Equal(t, float64(2), gaugeValue(gatherFamily(t, m, "bunn_guest_agent_processes_running"), nil))
	require.GreaterOrEqual(t, counterValue(gatherFamily(t, m, "bunn_guest_agent_telemetry_poll_failures_total"), nil), uint64(1))
	require.Error(t, poller.Stop(context.Background()))
}

func TestGuestTelemetryPollerRemovesGuestAfterVMCrash(t *testing.T) {
	m := observability.NewMetrics()
	agg := NewGuestTelemetryAggregator(m, "crashed")
	initial := snapshot(0, 0, 0, 2, nil)
	initial.Snapshot.ProcessRunning = 3
	agg.ApplySnapshot(initial)

	exit := make(chan struct{})
	poller := NewGuestTelemetryPoller(nil, 8080, agg, func() bool { return false }, exit)
	poller.interval = time.Millisecond
	poller.Start(context.Background())
	close(exit)
	select {
	case <-poller.doneCh:
	case <-time.After(time.Second):
		t.Fatal("poller did not exit after VM crash")
	}
	require.Equal(t, float64(0), gaugeValue(gatherFamily(t, m, "bunn_guest_agent_processes_running"), nil))
	require.NoError(t, poller.Stop(context.Background()))
}

func TestSandboxCloseCleansPollerWhenVMStopFails(t *testing.T) {
	dir := t.TempDir()
	socketPath, requests, cleanup := startTelemetrySocket(t)
	defer cleanup()
	kernel := filepath.Join(dir, "vmlinux")
	rootfs := filepath.Join(dir, "rootfs.ext4")
	require.NoError(t, os.WriteFile(kernel, []byte("kernel"), 0o600))
	require.NoError(t, os.WriteFile(rootfs, []byte("rootfs"), 0o600))

	cfg := DefaultConfig()
	cfg.ID = "failed-stop"
	cfg.KernelImage = kernel
	cfg.RootFS = rootfs
	cfg.WorkDir = filepath.Join(dir, "vms")
	cfg.StopTimeout = time.Millisecond
	cfg.StopGraceTimeout = time.Millisecond
	cfg.Metrics = observability.NewMetrics()
	cfg.Logger = observability.NopLogger()
	sb, err := NewSandbox(cfg)
	require.NoError(t, err)
	require.NoError(t, sb.vm.sm.Transition(StateCreated, StatePreparing))
	require.NoError(t, sb.vm.sm.Transition(StatePreparing, StateRunning))
	require.NoError(t, sb.vm.sm.Transition(StateRunning, StatePaused))

	agg := NewGuestTelemetryAggregator(cfg.Metrics, sb.vm.id)
	current := snapshot(0, 0, 0, 1, nil)
	current.Snapshot.ProcessRunning = 2
	agg.ApplySnapshot(current)
	poller := NewGuestTelemetryPoller(func() *Transport { return NewTransport(socketPath, 3) }, cfg.VsockPort, agg, func() bool {
		state := sb.vm.State()
		return state == StateRunning || state == StatePaused
	}, sb.vm.exitCh)
	poller.Start(context.Background())
	sb.mu.Lock()
	sb.guestTelemetry = poller
	sb.guestAggregator = agg
	sb.mu.Unlock()

	closeErr := sb.Close(context.Background())
	require.Error(t, closeErr)
	require.Contains(t, closeErr.Error(), "sandbox stop")
	select {
	case <-requests:
	default:
		t.Fatal("Close did not attempt a final guest snapshot before VM shutdown")
	}
	require.Equal(t, float64(0), gaugeValue(gatherFamily(t, cfg.Metrics, "bunn_guest_agent_processes_running"), nil))
	require.ErrorIs(t, sb.Close(context.Background()), closeErr)
}

func TestGuestTelemetryContextPreservesValuesWithoutCancellation(t *testing.T) {
	key := struct{}{}
	parent, cancel := context.WithCancel(context.WithValue(context.Background(), key, "retained"))
	cancel()
	detached := guestTelemetryContext(parent)
	require.Equal(t, "retained", detached.Value(key))
	require.NoError(t, detached.Err())
}

func validTelemetryResponse() map[string]any {
	return map[string]any{
		"kind": "telemetry_snapshot",
		"snapshot": map[string]any{
			"timestamp": "2026-12-14T01:00:00Z", "state": "ready",
			"startup_count": uint64(1), "shutdown_success_total": uint64(0),
			"shutdown_failures_total": uint64(0), "uptime_seconds": float64(1),
			"process_started_total": uint64(0), "process_completed_total": uint64(0),
			"process_failed_total": uint64(0), "processes_running": int64(0),
			"process_duration_total_ns": uint64(0), "session_started_total": uint64(0),
			"session_completed_total": uint64(0), "session_terminated_total": uint64(0),
			"sessions_active": int64(0), "session_duration_total_ns": uint64(0),
			"connections_accepted_total": uint64(0), "connections_active": int64(0),
			"requests": map[string]any{}, "protocol_errors_total": uint64(0),
			"request_failures_total": uint64(0), "memory_total_bytes": uint64(0),
			"memory_available_bytes": uint64(0), "memory_used_bytes": uint64(0),
			"process_count": uint64(0), "cpu_user_jiffies": uint64(0),
			"cpu_system_jiffies": uint64(0), "cpu_idle_jiffies": uint64(0),
		},
	}
}

func startTelemetrySocket(t *testing.T) (string, <-chan struct{}, func()) {
	return startTelemetrySocketWithResponse(t, func() map[string]any {
		response := validTelemetryResponse()
		response["snapshot"].(map[string]any)["process_started_total"] = uint64(7)
		response["snapshot"].(map[string]any)["timestamp"] = time.Now().UTC().Format(time.RFC3339Nano)
		return response
	})
}

func startTelemetrySocketWithResponse(t *testing.T, responseFactory func() map[string]any) (string, <-chan struct{}, func()) {
	t.Helper()
	listener, err := net.Listen("unix", filepath.Join(t.TempDir(), "vsock.sock"))
	require.NoError(t, err)
	requests := make(chan struct{}, 100)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				reader := bufio.NewReader(conn)
				if _, err := reader.ReadString('\n'); err != nil {
					return
				}
				if _, err := io.WriteString(conn, "OK 123\n"); err != nil {
					return
				}
				var size [4]byte
				if _, err := io.ReadFull(reader, size[:]); err != nil {
					return
				}
				payload := make([]byte, binary.BigEndian.Uint32(size[:]))
				if _, err := io.ReadFull(reader, payload); err != nil {
					return
				}
				select {
				case requests <- struct{}{}:
				default:
				}
				response := responseFactory()
				body, err := json.Marshal(response)
				if err != nil {
					return
				}
				binary.BigEndian.PutUint32(size[:], uint32(len(body)))
				if err := writeFull(conn, size[:]); err != nil {
					return
				}
				_ = writeFull(conn, body)
			}(conn)
		}
	}()
	cleanup := func() {
		_ = listener.Close()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("telemetry socket server did not stop")
		}
	}
	return listener.Addr().String(), requests, cleanup
}

func assertGuestAggregate(t *testing.T, m *observability.Metrics, processes, sessions, connections, total, available, used, count, user, system, idle, uptime float64) {
	t.Helper()
	require.Equal(t, processes, gaugeValue(gatherFamily(t, m, "bunn_guest_agent_processes_running"), nil))
	require.Equal(t, sessions, gaugeValue(gatherFamily(t, m, "bunn_guest_agent_sessions_active"), nil))
	require.Equal(t, connections, gaugeValue(gatherFamily(t, m, "bunn_guest_agent_connections_active"), nil))
	require.Equal(t, total, gaugeValue(gatherFamily(t, m, "bunn_guest_agent_memory_bytes"), map[string]string{"type": "total"}))
	require.Equal(t, available, gaugeValue(gatherFamily(t, m, "bunn_guest_agent_memory_bytes"), map[string]string{"type": "available"}))
	require.Equal(t, used, gaugeValue(gatherFamily(t, m, "bunn_guest_agent_memory_bytes"), map[string]string{"type": "used"}))
	require.Equal(t, count, gaugeValue(gatherFamily(t, m, "bunn_guest_agent_process_count"), nil))
	require.Equal(t, user, gaugeValue(gatherFamily(t, m, "bunn_guest_agent_cpu_jiffies"), map[string]string{"type": "user"}))
	require.Equal(t, system, gaugeValue(gatherFamily(t, m, "bunn_guest_agent_cpu_jiffies"), map[string]string{"type": "system"}))
	require.Equal(t, idle, gaugeValue(gatherFamily(t, m, "bunn_guest_agent_cpu_jiffies"), map[string]string{"type": "idle"}))
	require.Equal(t, uptime, gaugeValue(gatherFamily(t, m, "bunn_guest_agent_uptime_seconds"), nil))
}

func metricLabelNames(family *dto.MetricFamily) []string {
	if family == nil {
		return nil
	}
	names := make([]string, 0)
	for _, metric := range family.GetMetric() {
		for _, label := range metric.GetLabel() {
			names = append(names, label.GetName())
		}
	}
	return names
}

func gatherFamily(t *testing.T, m *observability.Metrics, name string) *dto.MetricFamily {
	families, err := m.Registry().Gather()
	require.NoError(t, err)
	for _, f := range families {
		if f.GetName() == name {
			return f
		}
	}
	return nil
}

func counterValue(f *dto.MetricFamily, labels map[string]string) uint64 {
	if f == nil {
		return 0
	}
	for _, metric := range f.GetMetric() {
		if labelsMatch(metric.GetLabel(), labels) {
			return uint64(metric.GetCounter().GetValue())
		}
	}
	return 0
}

func counterFloat(f *dto.MetricFamily, labels map[string]string) float64 {
	if f == nil {
		return 0
	}
	for _, metric := range f.GetMetric() {
		if labelsMatch(metric.GetLabel(), labels) {
			return metric.GetCounter().GetValue()
		}
	}
	return 0
}

func gaugeValue(f *dto.MetricFamily, labels map[string]string) float64 {
	if f == nil {
		return 0
	}
	for _, metric := range f.GetMetric() {
		if labelsMatch(metric.GetLabel(), labels) {
			return metric.GetGauge().GetValue()
		}
	}
	return 0
}

func labelsMatch(lps []*dto.LabelPair, want map[string]string) bool {
	for k, v := range want {
		found := false
		for _, lp := range lps {
			if lp.GetName() == k && lp.GetValue() == v {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}
