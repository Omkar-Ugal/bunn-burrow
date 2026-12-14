package guestagent

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestTelemetryProcessLifecycle(t *testing.T) {
	tel := NewTelemetry()

	tel.ProcessStarted()
	tel.ProcessStarted()
	require.Equal(t, uint64(2), tel.processStarted.Load())
	require.Equal(t, int64(2), tel.processRunning.Load())

	tel.ProcessCompleted(10 * time.Millisecond)
	require.Equal(t, uint64(1), tel.processCompleted.Load())
	require.Equal(t, int64(1), tel.processRunning.Load())
	require.Equal(t, uint64(10*time.Millisecond), tel.processDuration.Load())

	tel.ProcessFailed(5 * time.Millisecond)
	require.Equal(t, uint64(1), tel.processFailed.Load())
	require.Equal(t, int64(0), tel.processRunning.Load())
}

func TestTelemetrySessionLifecycle(t *testing.T) {
	tel := NewTelemetry()

	tel.SessionStarted()
	tel.SessionStarted()
	require.Equal(t, uint64(2), tel.sessionStarted.Load())
	require.Equal(t, int64(2), tel.sessionActive.Load())

	tel.SessionCompleted(20 * time.Millisecond)
	require.Equal(t, uint64(1), tel.sessionCompleted.Load())
	require.Equal(t, int64(1), tel.sessionActive.Load())

	tel.SessionTerminated(30 * time.Millisecond)
	require.Equal(t, uint64(1), tel.sessionTerminated.Load())
	require.Equal(t, int64(0), tel.sessionActive.Load())
	require.Equal(t, uint64(50*time.Millisecond), tel.sessionDuration.Load())
}

func TestTelemetryConcurrentUpdates(t *testing.T) {
	tel := NewTelemetry()

	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tel.ProcessStarted()
			tel.ProcessCompleted(time.Millisecond)
			tel.SessionStarted()
			tel.SessionTerminated(time.Millisecond)
			tel.ConnectionAccepted()
			tel.ConnectionClosed()
			tel.RecordProtocolError()
			tel.ObserveRequest("health", time.Millisecond, nil)
		}()
	}
	wg.Wait()

	snap := tel.Snapshot()
	require.Equal(t, uint64(50), snap.ProcessStarted)
	require.Equal(t, uint64(50), snap.ProcessCompleted)
	require.Equal(t, int64(0), snap.ProcessRunning)
	require.Equal(t, uint64(50), snap.SessionStarted)
	require.Equal(t, uint64(50), snap.SessionTerminated)
	require.Equal(t, int64(0), snap.SessionActive)
	require.Equal(t, uint64(50), snap.ConnectionsAccepted)
	require.Equal(t, int64(0), snap.ConnectionsActive)
	require.Equal(t, uint64(50), snap.ProtocolErrors)
	require.Equal(t, uint64(50), snap.Requests["health"].Count)
}

func TestTelemetrySnapshotSerialization(t *testing.T) {
	tel := NewTelemetry()
	tel.ProcessStarted()
	tel.ProcessCompleted(time.Second)
	tel.ConnectionAccepted()
	tel.ObserveRequest("execute", 100*time.Millisecond, nil)
	tel.RecordProtocolError()

	snap := tel.Snapshot()
	data, err := json.Marshal(snap)
	require.NoError(t, err)

	var raw map[string]any
	require.NoError(t, json.Unmarshal(data, &raw))
	require.Equal(t, float64(1), raw["process_started_total"])
	require.Equal(t, float64(1), raw["process_completed_total"])
	require.Equal(t, float64(1), raw["connections_accepted_total"])
	require.Equal(t, float64(1), raw["protocol_errors_total"])
	requests, ok := raw["requests"].(map[string]any)
	require.True(t, ok)
	execute, ok := requests["execute"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, float64(1), execute["count"])
	require.Contains(t, raw, "timestamp")
	require.Contains(t, raw, "state")
	require.Contains(t, raw, "uptime_seconds")
}

func TestTelemetrySnapshotEmpty(t *testing.T) {
	tel := NewTelemetry()
	snap := tel.Snapshot()
	require.Equal(t, uint64(0), snap.ProcessStarted)
	require.Equal(t, uint64(0), snap.ProcessCompleted)
	require.Equal(t, int64(0), snap.ProcessRunning)
	require.Equal(t, uint64(0), snap.SessionStarted)
	require.Equal(t, int64(0), snap.SessionActive)
	require.Equal(t, uint64(0), snap.ConnectionsAccepted)
	require.Equal(t, int64(0), snap.ConnectionsActive)
	require.Equal(t, uint64(0), snap.ProtocolErrors)
	require.Empty(t, snap.Requests)
	require.NotEmpty(t, snap.Timestamp)
	require.GreaterOrEqual(t, snap.UptimeSeconds, 0.0)
}

func TestTelemetryRequestFailureAndDuration(t *testing.T) {
	tel := NewTelemetry()
	tel.ObserveRequest("execute", 100*time.Millisecond, nil)
	tel.ObserveRequest("execute", 50*time.Millisecond, errors.New("failed"))

	snap := tel.Snapshot()
	require.Equal(t, uint64(2), snap.Requests["execute"].Count)
	require.Equal(t, uint64(1), snap.Requests["execute"].Failed)
	require.Equal(t, uint64(150*time.Millisecond), snap.Requests["execute"].TotalDuration)
	require.Equal(t, uint64(1), snap.RequestFailures)
}

func TestTelemetryNilSafe(t *testing.T) {
	var tel *Telemetry
	require.NotPanics(t, func() { tel.ProcessStarted() })
	require.NotPanics(t, func() { tel.ProcessCompleted(0) })
	require.NotPanics(t, func() { tel.SessionStarted() })
	require.NotPanics(t, func() { tel.SessionTerminated(0) })
	require.NotPanics(t, func() { tel.ConnectionAccepted() })
	require.NotPanics(t, func() { tel.ConnectionClosed() })
	require.NotPanics(t, func() { tel.RecordProtocolError() })
	require.NotPanics(t, func() { tel.ObserveRequest("execute", 0, nil) })
	require.NotPanics(t, func() { tel.AgentStarted() })
	require.NotPanics(t, func() { tel.AgentShutdown(true) })
	require.NotPanics(t, func() { tel.Snapshot() })
}

func TestNormalizeTelemetryOperationBounding(t *testing.T) {
	require.Equal(t, "execute", normalizeTelemetryOperation("execute"))
	require.Equal(t, "health", normalizeTelemetryOperation("health"))
	require.Equal(t, "other", normalizeTelemetryOperation("arbitrary-unknown-op"))
	require.Equal(t, "other", normalizeTelemetryOperation(""))
	require.Equal(t, "telemetry_snapshot", normalizeTelemetryOperation("telemetry_snapshot"))
}

func TestTelemetryAgentLifecycle(t *testing.T) {
	tel := NewTelemetry()
	tel.AgentStarted()
	require.Equal(t, string(StateReady), tel.stateLoad())
	tel.AgentShutdown(true)
	require.Equal(t, uint64(1), tel.startupCount.Load())
	require.Equal(t, uint64(1), tel.shutdownSuccess.Load())
	require.Equal(t, string(StateStopped), tel.stateLoad())

	tel2 := NewTelemetry()
	tel2.AgentShutdown(false)
	require.Equal(t, uint64(1), tel2.shutdownFailures.Load())
}

func TestTelemetryRequestFailureRecordedOnceByOperation(t *testing.T) {
	tel := NewTelemetry()
	tel.ConnectionAccepted()
	server := &Server{telemetry: tel}
	host, guest := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		server.handleConn(guest)
	}()

	payload, err := json.Marshal(map[string]any{"kind": "execute"})
	require.NoError(t, err)
	var size [4]byte
	binary.BigEndian.PutUint32(size[:], uint32(len(payload)))
	require.NoError(t, writeFull(host, size[:]))
	require.NoError(t, writeFull(host, payload))
	_, err = io.ReadFull(host, size[:])
	require.NoError(t, err)
	response := make([]byte, binary.BigEndian.Uint32(size[:]))
	_, err = io.ReadFull(host, response)
	require.NoError(t, err)
	require.NoError(t, host.Close())
	<-done

	snap := tel.Snapshot()
	require.Equal(t, uint64(1), snap.Requests["execute"].Count)
	require.Equal(t, uint64(1), snap.Requests["execute"].Failed)
	require.Equal(t, uint64(1), snap.RequestFailures)
}

func TestTelemetrySnapshotProtocolOperation(t *testing.T) {
	tel := NewTelemetry()
	tel.ProcessStarted()
	tel.ConnectionAccepted()
	server := &Server{telemetry: tel}
	host, guest := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		server.handleConn(guest)
	}()

	payload, err := json.Marshal(map[string]any{"kind": "telemetry_snapshot"})
	require.NoError(t, err)
	var size [4]byte
	binary.BigEndian.PutUint32(size[:], uint32(len(payload)))
	require.NoError(t, writeFull(host, size[:]))
	require.NoError(t, writeFull(host, payload))
	_, err = io.ReadFull(host, size[:])
	require.NoError(t, err)
	response := make([]byte, binary.BigEndian.Uint32(size[:]))
	_, err = io.ReadFull(host, response)
	require.NoError(t, err)
	require.NoError(t, host.Close())
	<-done

	var decoded map[string]any
	require.NoError(t, json.Unmarshal(response, &decoded))
	require.Equal(t, "telemetry_snapshot", decoded["kind"])
	snapshot, ok := decoded["snapshot"].(map[string]any)
	require.True(t, ok)
	require.NotEmpty(t, snapshot["timestamp"])
	require.Equal(t, float64(1), snapshot["process_started_total"])
}

func (t *Telemetry) stateLoad() string {
	return loadState(t.state)
}
