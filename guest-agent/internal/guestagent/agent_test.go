package guestagent

import (
	"context"
	"os"
	"syscall"
	"testing"
	"time"
)

func TestAgentLifecycleAndChildReaping(t *testing.T) {
	agent := New()

	signals := make(chan os.Signal, 2)
	signals <- syscall.SIGCHLD
	signals <- syscall.SIGTERM

	reaped := 0

	err := agent.Run(
		context.Background(),
		signals,
		func() error {
			reaped++
			return nil
		},
	)

	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	if reaped != 1 {
		t.Fatalf("expected one reaper invocation, got %d", reaped)
	}

	if got := agent.State(); got != StateStopped {
		t.Fatalf("expected stopped, got %s", got)
	}
}

func TestAgentContextShutdown(t *testing.T) {
	agent := New()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := agent.Run(
		ctx,
		make(chan os.Signal),
		func() error { return nil },
	)

	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	if got := agent.State(); got != StateStopped {
		t.Fatalf("expected stopped, got %s", got)
	}
}

func TestAgentTelemetryIncludesStoppingState(t *testing.T) {
	agent := New()
	telemetry := NewTelemetry()
	agent.SetTelemetry(telemetry)
	shutdownStarted := make(chan struct{})
	continueShutdown := make(chan struct{})
	agent.SetShutdownFn(func() {
		close(shutdownStarted)
		<-continueShutdown
	})
	signals := make(chan os.Signal, 1)
	signals <- syscall.SIGTERM

	done := make(chan error, 1)
	go func() {
		done <- agent.Run(context.Background(), signals, func() error { return nil })
	}()
	select {
	case <-shutdownStarted:
	case <-time.After(time.Second):
		t.Fatal("agent did not begin shutdown")
	}
	if got := telemetry.stateLoad(); got != string(StateStopping) {
		t.Fatalf("telemetry state = %q, want %q", got, StateStopping)
	}
	close(continueShutdown)
	if err := <-done; err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if got := telemetry.stateLoad(); got != string(StateStopped) {
		t.Fatalf("telemetry state = %q, want %q", got, StateStopped)
	}
}
