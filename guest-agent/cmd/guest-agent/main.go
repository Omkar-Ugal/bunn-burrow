package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"os"
	"syscall"
	"time"

	"github.com/Omkar-Ugal/bunn-burrow/guest-agent/internal/guestagent"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))

	telemetry := guestagent.NewTelemetry()

	var (
		entrypoint = flag.String("entrypoint", "", "OCI entrypoint (comma-separated)")
		cmd        = flag.String("cmd", "", "OCI cmd (comma-separated)")
		env        = flag.String("env", "", "OCI env (comma-separated KEY=VAL)")
		workdir    = flag.String("workdir", "", "OCI working directory")
		user       = flag.String("user", "", "OCI user")
	)
	flag.Parse()

	// Mount essential filesystems before running as PID 1.
	for _, m := range [][3]string{
		{"proc", "/proc", "proc"},
		{"sysfs", "/sys", "sysfs"},
	} {
		target := m[1]
		if err := os.MkdirAll(target, 0o755); err != nil {
			logger.Warn("mkdir failed", "target", target, "error", err)
		}
		if err := syscall.Mount(m[0], target, m[2], 0, ""); err != nil {
			logger.Warn("mount failed", "source", m[0], "target", target, "type", m[2], "error", err)
		}
	}
	if err := syscall.Mount("devtmpfs", "/dev", "devtmpfs", 0, "mode=0755"); err != nil && !errors.Is(err, syscall.EBUSY) {
		logger.Warn("mount devtmpfs failed", "target", "/dev", "error", err)
	}
	if err := os.MkdirAll("/dev/pts", 0o755); err != nil {
		logger.Warn("mkdir failed", "target", "/dev/pts", "error", err)
	}
	if err := syscall.Mount("devpts", "/dev/pts", "devpts", syscall.MS_NOSUID|syscall.MS_NOEXEC, "gid=5,mode=620,ptmxmode=666"); err != nil {
		logger.Warn("mount devpts failed", "target", "/dev/pts", "error", err)
	}
	if err := guestagent.ConfigureNetworkFromCmdline("/proc/cmdline"); err != nil {
		logger.Error("configure guest network failed", "error", err)
		os.Exit(1)
	}

	agent := guestagent.New()
	agent.SetTelemetry(telemetry)

	if err := agent.ValidatePID1(); err != nil {
		logger.Error("PID 1 validation failed", "error", err)
		os.Exit(1)
	}

	// Create process manager.
	pm := guestagent.NewProcessManager()
	pm.SetTelemetry(telemetry)
	agent.SetProcessManager(pm)

	// Create session manager for PTY sessions.
	sm := guestagent.NewSessionManager()
	sm.SetTelemetry(telemetry)

	// Build OCI config from flags.
	oci := &guestagent.OCIConfig{}
	if *entrypoint != "" {
		oci.Entrypoint = splitComma(*entrypoint)
	}
	if *cmd != "" {
		oci.Cmd = splitComma(*cmd)
	}
	if *env != "" {
		oci.Env = splitComma(*env)
	}
	oci.Workdir = *workdir
	oci.User = *user

	signals, stopSignals := guestagent.NotifySignals()
	defer stopSignals()

	// Context cancelled when vsock shutdown request is received.
	vsockCtx, vsockCancel := context.WithCancel(context.Background())

	// Set shutdown callback on agent.
	agent.SetShutdownFn(func() {
		logger.Info("agent shutdown initiated")
	})

	// Wire shared telemetry into the vsock server and its sub-components.
	vsockServer := guestagent.NewVSockServer(8080, func() {
		logger.Info("vsock shutdown requested")
		vsockCancel()
	}, pm, sm, oci, guestagent.DefaultWorkspaceLimits())
	vsockServer.SetTelemetry(telemetry)
	vsockServer.SetLogger(logger)
	if err := vsockServer.Listen(); err != nil {
		logger.Error("vsock listen failed", "error", err)
		os.Exit(1)
	}
	go func() {
		if err := vsockServer.Serve(); err != nil {
			logger.Error("vsock server stopped", "error", err)
		}
	}()
	defer vsockServer.Close()

	logger.Info("guest agent starting")

	if err := agent.Run(
		vsockCtx,
		signals,
		guestagent.ReapChildren,
	); err != nil {
		logger.Error("guest agent lifecycle error", "error", err)
	}

	logger.Info("guest agent state", "state", agent.State())
	logger.Info("requesting Linux power-off")

	if err := syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF); err != nil {
		logger.Error("power-off failed", "error", err)
	}

	// PID 1 must not exit. If power-off fails, remain alive
	// so the kernel does not panic due to init exiting.
	for {
		time.Sleep(time.Hour)
	}
}

func splitComma(s string) []string {
	if s == "" {
		return nil
	}
	var result []string
	for _, part := range split(s, ",") {
		if trimmed := trimSpace(part); trimmed != "" {
			result = append(result, trimmed)
		}
	}
	return result
}

func split(s, sep string) []string {
	var result []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i:i+1] == sep {
			result = append(result, s[start:i])
			start = i + 1
		}
	}
	result = append(result, s[start:])
	return result
}

func trimSpace(s string) string {
	start := 0
	end := len(s)
	for start < end && s[start] == ' ' {
		start++
	}
	for end > start && s[end-1] == ' ' {
		end--
	}
	return s[start:end]
}
