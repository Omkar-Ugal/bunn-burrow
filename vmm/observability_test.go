package vmm

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Omkar-Ugal/bunn-burrow/internal/observability"
	"github.com/firecracker-microvm/firecracker-go-sdk/client/models"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

type fakeAPI struct {
	failMachine bool
	failStart   bool
}

func (f *fakeAPI) PutMachineConfiguration(ctx context.Context, cfg *models.MachineConfiguration) error {
	if f.failMachine {
		return errors.New("machine config failed")
	}
	return nil
}
func (f *fakeAPI) PutGuestBootSource(ctx context.Context, src *models.BootSource) error { return nil }
func (f *fakeAPI) PutGuestDriveByID(ctx context.Context, driveID string, d *models.Drive) error {
	return nil
}
func (f *fakeAPI) PutGuestNetworkInterfaceByID(ctx context.Context, ifaceID string, ni *models.NetworkInterface) error {
	return nil
}
func (f *fakeAPI) PutGuestVsock(ctx context.Context, vsock *models.Vsock) error { return nil }
func (f *fakeAPI) CreateSyncAction(ctx context.Context, action *models.InstanceActionInfo) error {
	if f.failStart {
		return errors.New("instance start failed")
	}
	return nil
}
func (f *fakeAPI) PatchVM(ctx context.Context, vm *models.VM) error { return nil }
func (f *fakeAPI) GetInstanceInfo(ctx context.Context) (*models.InstanceInfo, error) {
	return &models.InstanceInfo{}, nil
}
func (f *fakeAPI) GetMachineConfiguration(ctx context.Context) (*models.MachineConfiguration, error) {
	return &models.MachineConfiguration{}, nil
}

func TestVMLifecycleObservabilityMetricsAndSpans(t *testing.T) {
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
	tp := observability.NewTracingProviderFromSDK(sdkTP, "vmm-test")
	defer func() { _ = tp.Shutdown(context.Background()) }()

	// 1. Validation error increments error creation counter and records error span.
	badCfg := DefaultConfig()
	badCfg.Logger = logger
	badCfg.Metrics = metrics
	badCfg.Tracing = tp
	if _, err := NewWithContext(context.Background(), badCfg, nil); err == nil {
		t.Fatal("expected config validation error")
	}

	// 2. Valid creation + simulated failure in configureDevices/instanceStart + Destroy.
	cfg := DefaultConfig()
	cfg.ID = "vm-obs-1"
	cfg.KernelImage = kernel
	cfg.RootFS = rootfs
	cfg.WorkDir = filepath.Join(dir, "vms")
	cfg.Logger = logger
	cfg.Metrics = metrics
	cfg.Tracing = tp

	vm, err := NewWithContext(context.Background(), cfg, nil)
	if err != nil {
		t.Fatalf("NewWithContext: %v", err)
	}
	vm.api = &fakeAPI{failMachine: true}
	if err := vm.configureDevices(context.Background()); err == nil {
		t.Fatal("expected configureDevices error")
	}

	// Simulate active transition tracking idempotency.
	vm.markActive()
	vm.markActive()
	vm.markInactive()
	vm.markInactive()

	if err := vm.Destroy(context.Background()); err != nil {
		t.Fatalf("Destroy: %v", err)
	}
	if vm.State() != StateDestroyed {
		t.Fatalf("State = %s, want Destroyed", vm.State())
	}

	var out bytes.Buffer
	if err := metrics.WriteText(&out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if !strings.Contains(text, `bunn_vm_creations_total{result="error"} 1`) {
		t.Errorf("missing creation error counter in:\n%s", text)
	}
	if !strings.Contains(text, `bunn_vm_creations_total{result="success"} 1`) {
		t.Errorf("missing creation success counter in:\n%s", text)
	}
	if !strings.Contains(text, `bunn_vm_active 0`) {
		t.Errorf("expected vm_active == 0 in:\n%s", text)
	}

	spans := exp.GetSpans()
	var sawCreateErr, sawDestroy bool
	for _, sp := range spans {
		if sp.Name == "vmm.create" && sp.Status.Code == codes.Error {
			sawCreateErr = true
		}
		if sp.Name == "vmm.destroy" {
			sawDestroy = true
		}
	}
	if !sawCreateErr || !sawDestroy {
		t.Errorf("missing expected spans (sawCreateErr=%v, sawDestroy=%v)", sawCreateErr, sawDestroy)
	}
	if !strings.Contains(logBuf.String(), `"vm_id":"vm-obs-1"`) {
		t.Errorf("expected vm_id field in logs, got %q", logBuf.String())
	}
}

func TestSandboxCloseAndFailureObservability(t *testing.T) {
	dir := t.TempDir()
	kernel := filepath.Join(dir, "vmlinux")
	rootfs := filepath.Join(dir, "rootfs.ext4")
	if err := os.WriteFile(kernel, []byte("k"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rootfs, []byte("r"), 0o644); err != nil {
		t.Fatal(err)
	}

	metrics := observability.NewMetrics()
	exp := tracetest.NewInMemoryExporter()
	sdkTP := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp))
	tp := observability.NewTracingProviderFromSDK(sdkTP, "vmm-test")
	defer func() { _ = tp.Shutdown(context.Background()) }()

	cfg := DefaultConfig()
	cfg.ID = "sb-obs-1"
	cfg.KernelImage = kernel
	cfg.RootFS = rootfs
	cfg.WorkDir = filepath.Join(dir, "vms")
	cfg.BinPath = filepath.Join(dir, "nonexistent-firecracker")
	cfg.StartTimeout = 200 * time.Millisecond
	cfg.Logger = observability.NopLogger()
	cfg.Metrics = metrics
	cfg.Tracing = tp

	sb, err := NewSandboxWithContext(context.Background(), cfg)
	if err != nil {
		t.Fatalf("NewSandboxWithContext: %v", err)
	}
	if err := sb.Start(context.Background()); err == nil {
		t.Fatal("expected Start error for missing firecracker binary")
	}
	if err := sb.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}

	var out bytes.Buffer
	if err := metrics.WriteText(&out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `bunn_vm_start_failures_total{stage="process"} 1`) {
		t.Errorf("expected stage=process failure metric, got:\n%s", out.String())
	}
	if !strings.Contains(out.String(), `bunn_vm_startup_duration_seconds_count{result="error"} 1`) {
		t.Errorf("expected startup error duration metric, got:\n%s", out.String())
	}
}
