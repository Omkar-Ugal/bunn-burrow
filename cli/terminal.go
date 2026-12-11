package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/Omkar-Ugal/bunn-burrow/cli/helpers"
	"github.com/Omkar-Ugal/bunn-burrow/config"
	"github.com/Omkar-Ugal/bunn-burrow/internal/observability"
	"github.com/Omkar-Ugal/bunn-burrow/internal/storage"
	"github.com/Omkar-Ugal/bunn-burrow/internal/template"
	"github.com/Omkar-Ugal/bunn-burrow/pkg/disksize"
	"github.com/Omkar-Ugal/bunn-burrow/pkg/environment"
	"github.com/Omkar-Ugal/bunn-burrow/vmm"
	"go.opentelemetry.io/otel/attribute"
)

func newTerminalCommand(loader *config.Loader) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "terminal",
		Short: "Open an interactive terminal in a VM",
		Long: `Open an interactive guest shell inside a Firecracker microVM.

This command directly creates and boots a Firecracker VM, starts an interactive
shell inside the guest over vsock, and attaches the current local terminal to
it. No daemon is required: VM lifecycle, networking, and guest session
management are handled directly by this process.

When stdin is a TTY, the local terminal is switched to raw mode so interactive
applications (vim, htop, Python REPL, etc.) behave correctly. The command exits
when the guest shell exits or when the local terminal session is interrupted.`,
	}

	cmd.AddCommand(newTerminalRunCommand(loader))
	return cmd
}

func newTerminalRunCommand(loader *config.Loader) *cobra.Command {
	var (
		shell       string
		workdir     string
		rows        int
		cols        int
		vcpu        int64
		mem         int64
		kernel      string
		rootfs      string
		jsonOut     bool
		network     bool
		bridge      string
		cidr        string
		gateway     string
		dnsServers  []string
		natIface    string
		firewall    bool
		mtu         int
		image       string
		guestAgent  string
		secrets     []string
		diskSize    string
		volumeFlags []string
	)

	cmd := &cobra.Command{
		Use:   "run [vm-id]",
		Short: "Create a sandbox VM and attach to an interactive shell",
		Long: `Create a Firecracker microVM, boot it, start an interactive shell in
the guest, and attach the current local terminal to it.

The VM is stopped and destroyed when the session exits.

When stdin is a TTY, the local terminal is switched to raw mode so interactive
applications behave correctly. The command exits when the guest shell exits or
when the local terminal session is interrupted.

Examples:
  bunn terminal run --shell /bin/bash
  bunn terminal run my-vm --workdir /workspace`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) (runErr error) {
			vmID := "vm-terminal"
			if len(args) > 0 {
				vmID = args[0]
			}

			loader.BindPFlag(config.KeyNetworkDNS, cmd.Flags().Lookup("network-dns"))
			cfg, err := helpers.LoadVMMConfig(loader, cmd.Flags(), "vm-workdir", vmID)
			if err != nil {
				return err
			}
			if vcpu != 0 {
				cfg.VCPU = vcpu
			}
			if mem != 0 {
				cfg.MemSizeMiB = mem
			}
			if diskSize != "" {
				parsedDiskSize, err := disksize.ParseDiskSize(diskSize)
				if err != nil {
					return fmt.Errorf("invalid --disk-size %q: %w", diskSize, err)
				}
				cfg.DiskSize = parsedDiskSize
			}
			if kernel != "" {
				cfg.KernelImage = kernel
			}
			if rootfs != "" {
				cfg.RootFS = rootfs
			}

			imageReference := image
			if imageReference == "" && cfg.RootFS == "" {
				imageReference = "bunn/ubuntu:24.04"
			}
			imageMode := imageReference != ""
			var imageEnv []string
			var imageWorkDir string
			if cmd.Flags().Changed("image") && cmd.Flags().Changed("rootfs") && rootfs != "" {
				return fmt.Errorf("--image and --rootfs cannot be used together")
			}
			if imageMode {
				cfg.RootFS = ""
			}

			networkEnabled := cfg.Network != nil && cfg.Network.Enabled
			if cmd.Flags().Changed("network") {
				networkEnabled = network
			} else if imageMode && !terminalNetworkSettingConfigured(loader) {
				networkEnabled = true
			}
			if networkEnabled {
				cfg.Network, err = helpers.ResolveNetworkConfig(loader)
				if err != nil {
					return err
				}
			} else {
				cfg.Network = nil
			}

			if err := terminalPrerequisiteError(prerequisiteOptions{
				firecrackerPath: cfg.BinPath,
				kernelPath:      cfg.KernelImage,
				rootfsPath:      cfg.RootFS,
				image:           imageReference,
				guestAgentPath:  guestAgent,
				diskSize:        diskSize,
				volumes:         volumeFlags,
				networkEnabled:  networkEnabled,
				firewallEnabled: cfg.Network != nil && cfg.Network.Firewall,
				imageMode:       imageMode,
			}); err != nil {
				return err
			}

			terminalCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGQUIT)
			defer stopSignals()

			obsCfg := helpers.ResolveObservabilityConfig(loader)
			telemetry, telErr := observability.New(terminalCtx, obsCfg, cmd.ErrOrStderr())
			if telErr != nil && obsCfg.Metrics.HTTP.Enabled {
				return fmt.Errorf("initialize telemetry for metrics HTTP endpoint: %w", telErr)
			}
			if telErr != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: observability disabled (%v)\n", telErr)
				fallbackLogger, _ := observability.NewLogger(obsCfg.Logging, cmd.ErrOrStderr())
				telemetry = &observability.Telemetry{
					Logger:  fallbackLogger,
					Tracing: observability.NewTracingProviderFromSDK(nil, obsCfg.ServiceName),
				}
			}
			defer func() {
				shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := telemetry.Shutdown(shutdownCtx); err != nil {
					telemetry.Logger.Warn("observability shutdown failed", "error", err)
				}
			}()

			if obsCfg.Metrics.HTTP.Enabled {
				metricsServer, err := observability.StartMetricsHTTPServer(obsCfg.Metrics.HTTP.Address, telemetry.Metrics)
				if err != nil {
					return fmt.Errorf("start metrics HTTP endpoint: %w", err)
				}
				telemetry.Logger.Info("metrics HTTP endpoint listening",
					"address", metricsServer.Addr().String(),
					"path", "/metrics",
				)
				defer func() {
					shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					if err := metricsServer.Shutdown(shutdownCtx); err != nil {
						runErr = errors.Join(runErr, fmt.Errorf("stop metrics HTTP endpoint: %w", err))
					}
				}()
			}

			runCtx, runSpan := telemetry.Tracing.StartSpan(terminalCtx, "terminal.run")
			runSpan.SetAttributes(
				attribute.String("vm.id", vmID),
				attribute.Bool("vm.image_mode", imageMode),
				attribute.Bool("vm.network_enabled", networkEnabled),
			)
			defer func() {
				if runErr != nil {
					observability.RecordError(runSpan, runErr)
					telemetry.Logger.ErrorContext(runCtx, "terminal session failed", "vm_id", vmID, "error", runErr)
				} else {
					telemetry.Logger.InfoContext(runCtx, "terminal session finished", "vm_id", vmID)
				}
				runSpan.End()
			}()

			telemetry.Logger.InfoContext(runCtx, "starting terminal session",
				"vm_id", vmID,
				"image_mode", imageMode,
				"network_enabled", networkEnabled,
				"secret_count", len(secrets),
				"volume_count", len(volumeFlags),
			)

			if imageMode {
				agentPath := terminalGuestAgentPath(guestAgent)
				agentVersion, err := environment.GuestAgentVersion(agentPath)
				if err != nil {
					return err
				}
				preparer, err := environment.NewPreparer(environment.Config{
					CacheDir:   loader.Viper().GetString(config.KeyStorageCacheDir),
					GuestAgent: agentPath,
					Logger:     telemetry.Logger,
					Metrics:    telemetry.Metrics,
					Tracing:    telemetry.Tracing,
				})
				if err != nil {
					return fmt.Errorf("initialize environment preparation: %w", err)
				}

				fmt.Fprintf(cmd.ErrOrStderr(), "Preparing image %s...\n", imageReference)
				prepared, err := preparer.Prepare(runCtx, imageReference, agentVersion)
				if err != nil {
					return fmt.Errorf("prepare image %q: %w", imageReference, err)
				}
				if isFullstackImage(imageReference) {
					prepared, err = preparer.BuildFullstack(runCtx, prepared, cfg, cmd.ErrOrStderr())
					if err != nil {
						return fmt.Errorf("build fullstack profile: %w", err)
					}
				}
				cfg.RootFS = prepared.RootfsPath
				cfg.BootArgs = prepared.BootArgs
				imageEnv = prepared.Env
				imageWorkDir = prepared.WorkDir
			}

			// Initialize persistent storage (VolumeManager, metadata, NBD) for
			// the lifetime of this terminal process. Volumes and metadata
			// survive separate CLI invocations via on-disk metadata storage.
			storageRoot := loader.Viper().GetString(config.KeyStorageRootDir)
			if storageRoot == "" {
				storageRoot = config.Defaults().Storage.RootDir
			}
			volMgr, err := initTerminalStorage(storageRoot, telemetry)
			if err != nil {
				return fmt.Errorf("initialize storage: %w", err)
			}
			cfg.VolumeManager = volMgr

			// Handle --disk-size: expand the root filesystem image to the
			// requested capacity. A copy is made so the shared/cached base
			// image is never modified.
			var resizedRootfsPath string
			if cfg.DiskSize > 0 && cfg.RootFS != "" {
				workDir := cfg.WorkDir
				if workDir == "" {
					home, herr := os.UserHomeDir()
					if herr != nil {
						return fmt.Errorf("resolve VM work directory: %w", herr)
					}
					workDir = filepath.Join(home, ".local", "share", "bunn-burrow", "vms")
				}
				_, resizeSpan := telemetry.Tracing.StartSpan(runCtx, "rootfs.resize")
				resizedRootfsPath, err = resizeRootfsImage(cfg.RootFS, cfg.DiskSize, workDir, vmID)
				if err != nil {
					observability.RecordError(resizeSpan, err)
					resizeSpan.End()
					return fmt.Errorf("resize root disk: %w", err)
				}
				resizeSpan.End()
				telemetry.Logger.DebugContext(runCtx, "rootfs resized", "vm_id", vmID, "disk_size_bytes", cfg.DiskSize)
				cfg.RootFS = resizedRootfsPath
			}

			// Parse --volume flags: create new volumes with a size, attach
			// existing volumes without a size.
			var volumeRefs []storage.VolumeRef
			for _, volSpec := range volumeFlags {
				volRef, err := resolveVolume(volMgr, volSpec, vmID)
				if err != nil {
					return err
				}
				volumeRefs = append(volumeRefs, volRef)
			}
			cfg.Volumes = volumeRefs
			cfg.Logger = telemetry.Logger
			cfg.Metrics = telemetry.Metrics
			cfg.Tracing = telemetry.Tracing

			// Directly create and start a Firecracker sandbox VM. No daemon.
			fmt.Fprintln(cmd.ErrOrStderr(), "Creating sandbox VM...")
			sandbox, err := vmm.NewSandboxWithContext(runCtx, cfg)
			if err != nil {
				if resizedRootfsPath != "" {
					_ = os.RemoveAll(filepath.Dir(resizedRootfsPath))
				}
				return fmt.Errorf("create sandbox: %w", err)
			}
			defer func() {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				if err := sandbox.Close(ctx); err != nil {
					runErr = errors.Join(runErr, fmt.Errorf("destroy sandbox: %w", err))
				}
			}()

			fmt.Fprintln(cmd.ErrOrStderr(), "Starting VM...")
			if err := sandbox.Start(runCtx); err != nil {
				return fmt.Errorf("start VM: %w", err)
			}

			// Prepare session environment.
			shellArgs := resolveTerminalCommand(shell)
			terminalEnv, err := terminalEnvironment(secrets)
			if err != nil {
				return err
			}
			sessionWorkDir := workdir
			if imageWorkDir != "" && !cmd.Flags().Changed("workdir") {
				sessionWorkDir = imageWorkDir
			}
			sessionEnv := append(append([]string{}, imageEnv...), terminalEnv...)

			if rows <= 0 || cols <= 0 {
				if width, height, err := term.GetSize(int(os.Stdin.Fd())); err == nil {
					rows = height
					cols = width
				}
			}
			if rows <= 0 {
				rows = 24
			}
			if cols <= 0 {
				cols = 80
			}

			// Start an interactive PTY session inside the guest over vsock.
			fmt.Fprintln(cmd.ErrOrStderr(), "Starting terminal session...")
			session, err := sandbox.StartSession(runCtx, vmm.SessionConfig{
				Cmd:     shellArgs[0],
				Args:    shellArgs[1:],
				Env:     sessionEnv,
				Dir:     sessionWorkDir,
				Rows:    uint16(rows),
				Cols:    uint16(cols),
				Timeout: 0,
			})
			if err != nil {
				return fmt.Errorf("start terminal session: %w", err)
			}

			sessionID := ""
			// We don't have the session ID from StartSession (it's internal).
			// Track it for logging purposes only.
			_ = sessionID

			fmt.Fprintf(cmd.ErrOrStderr(), "Session started.\n")
			defer func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := session.Terminate(ctx); err != nil {
					runErr = errors.Join(runErr, fmt.Errorf("terminate terminal session: %w", err))
				}
			}()

			fmt.Fprintln(cmd.ErrOrStderr(), "Connected.")
			fmt.Fprintln(cmd.ErrOrStderr())
			if jsonOut {
				meta := map[string]any{"state": "running", "shell": shellArgs[0], "args": shellArgs[1:]}
				enc := json.NewEncoder(cmd.OutOrStdout())
				if err := enc.Encode(meta); err != nil {
					return err
				}
			}

			input := cmd.InOrStdin()
			output := cmd.OutOrStdout()
			ttyFile, isFile := input.(*os.File)
			stdinTTY := isFile && term.IsTerminal(int(ttyFile.Fd()))
			if stdinTTY {
				oldState, err := term.MakeRaw(int(ttyFile.Fd()))
				if err != nil {
					return fmt.Errorf("enter raw mode: %w", err)
				}
				defer func() {
					if err := term.Restore(int(ttyFile.Fd()), oldState); err != nil {
						runErr = errors.Join(runErr, fmt.Errorf("restore local terminal: %w", err))
					}
				}()
			}

			resizeErrCh := make(chan error, 1)
			if stdinTTY {
				go func() {
					ch := make(chan os.Signal, 1)
					signal.Notify(ch, syscall.SIGWINCH)
					defer signal.Stop(ch)
					for {
						select {
						case <-terminalCtx.Done():
							return
						case <-ch:
							width, height, err := term.GetSize(int(ttyFile.Fd()))
							if err != nil {
								resizeErrCh <- fmt.Errorf("read local terminal size: %w", err)
								return
							}
							if err := session.Resize(uint16(height), uint16(width)); err != nil {
								resizeErrCh <- fmt.Errorf("resize guest terminal: %w", err)
								return
							}
						}
					}
				}()
			}

			outputDone := make(chan error, 1)
			go func() {
				for {
					data, err := session.ReceiveOutput(terminalCtx)
					if err != nil {
						if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
							return
						}
						outputDone <- err
						return
					}
					if _, writeErr := output.Write(data); writeErr != nil {
						outputDone <- writeErr
						return
					}
				}
			}()

			type inputResult struct {
				data []byte
				err  error
			}
			inputCh := make(chan inputResult)
			go func() {
				buf := make([]byte, 4096)
				for {
					n, readErr := input.Read(buf)
					if n > 0 {
						chunk := append([]byte(nil), buf[:n]...)
						select {
						case inputCh <- inputResult{data: chunk}:
						case <-terminalCtx.Done():
							return
						}
					}
					if readErr != nil {
						select {
						case inputCh <- inputResult{err: readErr}:
						case <-terminalCtx.Done():
						}
						return
					}
				}
			}()

			for {
				select {
				case err := <-outputDone:
					if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
						return nil
					}
					if err.Error() == "session finished" {
						return nil
					}
					return err
				case <-terminalCtx.Done():
					return nil
				case err := <-resizeErrCh:
					return err
				case inputResult := <-inputCh:
					if inputResult.err != nil {
						if errors.Is(inputResult.err, io.EOF) {
							if err := session.SendInput([]byte{4}); err != nil {
								return fmt.Errorf("send terminal EOF: %w", err)
							}
							continue
						}
						return inputResult.err
					}
					if len(inputResult.data) > 0 {
						if err := session.SendInput(inputResult.data); err != nil {
							return fmt.Errorf("send terminal input: %w", err)
						}
					}
				}
			}
		},
	}

	cmd.Flags().StringVar(&shell, "shell", "/bin/sh", "Shell to run in the guest (e.g. /bin/bash or /bin/sh)")
	cmd.Flags().StringVar(&workdir, "workdir", "/", "Working directory to use inside the guest")
	cmd.Flags().IntVar(&rows, "rows", 0, "Initial terminal row count")
	cmd.Flags().IntVar(&cols, "cols", 0, "Initial terminal column count")
	cmd.Flags().StringVar(&kernel, "kernel", "", "Kernel image path")
	cmd.Flags().StringVar(&rootfs, "rootfs", "", "Root filesystem image path")
	cmd.Flags().StringVar(&image, "image", "", "OCI image or Bunn preset for rootfs (e.g. bunn/ubuntu:24.04, bunn/debian:12, bunn/kali-rolling, bunn/alpine:3.24; default: bunn/ubuntu:24.04 when no rootfs is configured)")
	cmd.Flags().StringVar(&guestAgent, "guest-agent", "", "Guest Agent binary path (defaults to BUNN_GUEST_AGENT or bin/guest-agent-static)")
	cmd.Flags().StringArrayVar(&secrets, "secret", nil, "Forward a host environment variable by name to the guest (repeatable; never pass secret values as arguments)")
	cmd.Flags().Int64Var(&vcpu, "vcpu", 0, "Guest vCPU count")
	cmd.Flags().Int64Var(&mem, "mem", 0, "Guest memory in MiB")
	cmd.Flags().BoolVar(&network, "network", false, "Enable VM networking")
	cmd.Flags().StringVar(&bridge, "network-bridge", "", "Bridge name for VM TAPs")
	cmd.Flags().StringVar(&cidr, "network-cidr", "", "CIDR pool for VM IP allocation")
	cmd.Flags().StringVar(&gateway, "network-gateway", "", "Gateway IP for VM subnet")
	cmd.Flags().StringSliceVar(&dnsServers, "network-dns", nil, "Guest DNS server IPv4 address (repeatable)")
	cmd.Flags().StringVar(&natIface, "network-nat-iface", "", "Host interface for outbound masquerade")
	cmd.Flags().BoolVar(&firewall, "network-firewall", true, "Enable VM firewall")
	cmd.Flags().IntVar(&mtu, "network-mtu", 1500, "MTU for VM TAP devices")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Output JSON metadata before attaching")
	cmd.Flags().StringVar(&diskSize, "disk-size", "", "Guest disk size (e.g. 20G, 512M, 1T). Defaults to the prepared image's natural size.")
	cmd.Flags().StringArrayVar(&volumeFlags, "volume", nil, "Attach a persistent volume (volume-id or volume-id:size, e.g. workspace:10G). Repeatable.")
	return cmd
}

func resolveTerminalCommand(shell string) []string {
	trimmed := strings.TrimSpace(shell)
	if trimmed == "" {
		trimmed = "/bin/sh"
	}
	if strings.ContainsAny(trimmed, " \t\n\r\"'") {
		return splitCommandLine(trimmed)
	}
	return []string{trimmed, "-i"}
}

func splitCommandLine(s string) []string {
	var (
		parts []string
		cur   strings.Builder
		inS   bool
		inD   bool
	)
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch ch {
		case '\'':
			if !inD {
				inS = !inS
			}
		case '"':
			if !inS {
				inD = !inD
			}
		case ' ', '\t', '\n', '\r':
			if inS || inD {
				cur.WriteByte(ch)
				continue
			}
			if cur.Len() > 0 {
				parts = append(parts, cur.String())
				cur.Reset()
			}
		case '\\':
			if i+1 < len(s) && (inD || inS) {
				cur.WriteByte(s[i+1])
				i++
				continue
			}
			cur.WriteByte(ch)
		default:
			cur.WriteByte(ch)
		}
	}
	if cur.Len() > 0 {
		parts = append(parts, cur.String())
	}
	if len(parts) == 0 {
		return []string{strings.TrimSpace(s)}
	}
	return parts
}

func splitEnv(s string) []string {
	for i := 0; i < len(s); i++ {
		if s[i] == '=' {
			return []string{s[:i], s[i+1:]}
		}
	}
	return []string{s, ""}
}

func terminalEnvironment(secretNames []string) ([]string, error) {
	terminal := os.Getenv("TERM")
	if terminal == "" {
		terminal = "xterm-256color"
	}
	env := []string{
		"HOME=/root",
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"SHELL=/bin/sh",
		"TERM=" + terminal,
	}
	seen := map[string]struct{}{
		"HOME":  {},
		"PATH":  {},
		"SHELL": {},
		"TERM":  {},
	}
	for _, name := range secretNames {
		if !validEnvironmentName(name) {
			return nil, fmt.Errorf("invalid secret environment variable name %q", name)
		}
		if _, exists := seen[name]; exists {
			return nil, fmt.Errorf("duplicate or reserved secret environment variable %q", name)
		}
		value, exists := os.LookupEnv(name)
		if !exists {
			return nil, fmt.Errorf("secret environment variable %q is not set on the host", name)
		}
		seen[name] = struct{}{}
		env = append(env, name+"="+value)
	}
	return env, nil
}

func validEnvironmentName(name string) bool {
	if name == "" || !(name[0] == '_' || name[0] >= 'A' && name[0] <= 'Z' || name[0] >= 'a' && name[0] <= 'z') {
		return false
	}
	for i := 1; i < len(name); i++ {
		ch := name[i]
		if ch != '_' && !(ch >= 'A' && ch <= 'Z') && !(ch >= 'a' && ch <= 'z') && !(ch >= '0' && ch <= '9') {
			return false
		}
	}
	return true
}

func terminalNetworkSettingConfigured(loader *config.Loader) bool {
	if loader.Viper().InConfig(config.KeyNetworkEnabled) {
		return true
	}
	_, exists := os.LookupEnv(config.EnvPrefix + "_NETWORK_ENABLED")
	return exists
}

func isFullstackImage(reference string) bool {
	return reference == "bunn/fullstack" || reference == "bunn/fullstack:latest"
}

func terminalGuestAgentPath(configured string) string {
	if configured != "" {
		return configured
	}
	if path := os.Getenv("BUNN_GUEST_AGENT"); path != "" {
		return path
	}
	candidates := []string{"bin/guest-agent-static", "../bin/guest-agent-static"}
	if executable, err := os.Executable(); err == nil {
		candidates = append([]string{filepath.Join(filepath.Dir(executable), "guest-agent-static")}, candidates...)
	}
	for _, path := range candidates {
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}
	return candidates[0]
}

// initTerminalStorage creates the shared storage stack used by the standalone
// terminal CLI: MetadataStore, TemplateStore, LayerManager, NBDManager, and
// VolumeManager. It recovers existing volume metadata from disk so volumes
// survive separate CLI invocations. The returned VolumeManager must be kept
// alive for the lifetime of the terminal process.
func initTerminalStorage(rootDir string, tel *observability.Telemetry) (*storage.VolumeManager, error) {
	if err := os.MkdirAll(rootDir, 0o750); err != nil {
		return nil, fmt.Errorf("create storage root %q: %w", rootDir, err)
	}

	metaStore := storage.NewMetadataStore(rootDir)
	tmplStore := template.New(rootDir)
	layerMgr := storage.NewLayerManager(rootDir, tmplStore)
	nbdMgr := storage.NewNBDManager(0, 16, "/dev", filepath.Join(rootDir, "locks"))

	volMgr := storage.NewVolumeManager(
		storage.DefaultVolumeConfig(rootDir),
		layerMgr,
		nbdMgr,
		metaStore,
	)
	if tel != nil {
		volMgr.WithObservability(tel.Logger, tel.Metrics, tel.Tracing)
	}

	if err := volMgr.EnsureDirs(); err != nil {
		return nil, fmt.Errorf("ensure storage dirs: %w", err)
	}

	// Recover existing volume metadata from disk. NBD attachments are
	// intentionally not restored; they are runtime state.
	if err := volMgr.Recover(); err != nil {
		return nil, fmt.Errorf("recover storage: %w", err)
	}

	return volMgr, nil
}

// resizeRootfsImage copies the root filesystem image to a per-VM location and
// expands it to diskSize bytes. The original image is never modified. The
// copy is placed under workDir/vmID/ so it is cleaned up when the VM is
// destroyed. Returns the path to the resized copy.
func resizeRootfsImage(rootfsPath string, diskSize int64, workDir, vmID string) (string, error) {
	vmDir := filepath.Join(workDir, vmID)
	if err := os.MkdirAll(vmDir, 0o700); err != nil {
		return "", fmt.Errorf("create VM directory: %w", err)
	}

	copyPath := filepath.Join(vmDir, "rootfs.ext4")

	// Copy the base image so the shared/cached rootfs is never modified.
	if err := copyFile(rootfsPath, copyPath); err != nil {
		return "", fmt.Errorf("copy rootfs image: %w", err)
	}

	// Extend the container file to the requested size.
	if err := os.Truncate(copyPath, diskSize); err != nil {
		return "", fmt.Errorf("truncate rootfs image: %w", err)
	}

	// Check the filesystem before resizing.
	if out, err := exec.Command("e2fsck", "-f", "-y", copyPath).CombinedOutput(); err != nil {
		return "", fmt.Errorf("check filesystem: %w\noutput: %s", err, string(out))
	}

	// Expand the ext4 filesystem to fill the resized container.
	if out, err := exec.Command("resize2fs", copyPath).CombinedOutput(); err != nil {
		return "", fmt.Errorf("expand filesystem: %w\noutput: %s", err, string(out))
	}

	return copyPath, nil
}

// copyFile copies src to dst, preserving permissions.
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	info, err := in.Stat()
	if err != nil {
		return err
	}

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode())
	if err != nil {
		return err
	}
	defer out.Close()

	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Sync()
}

// resolveVolume parses a --volume spec and returns a VolumeRef for attachment.
// The spec is either "volume-id" (attach existing) or "volume-id:size" (create
// new with size, then attach). Existing volumes are never resized or modified.
func resolveVolume(volMgr *storage.VolumeManager, volSpec, vmID string) (storage.VolumeRef, error) {
	volID, sizeStr, hasSize := strings.Cut(volSpec, ":")
	if volID == "" {
		return storage.VolumeRef{}, fmt.Errorf("invalid --volume %q: volume ID is required", volSpec)
	}
	if err := storage.ValidateVolumeID(volID); err != nil {
		return storage.VolumeRef{}, fmt.Errorf("invalid --volume %q: %w", volSpec, err)
	}

	// Check whether the volume already exists.
	existing, err := volMgr.InspectVolume(volID)
	if err != nil {
		return storage.VolumeRef{}, fmt.Errorf("inspect volume %q: %w", volID, err)
	}

	if hasSize && sizeStr != "" {
		// Case: new volume with explicit size.
		if existing != nil {
			return storage.VolumeRef{}, fmt.Errorf("volume %q already exists; do not specify a size for an existing volume", volID)
		}
		sizeBytes, err := disksize.ParseDiskSize(sizeStr)
		if err != nil {
			return storage.VolumeRef{}, fmt.Errorf("invalid volume size %q for %q: %w", sizeStr, volID, err)
		}
		if _, err := volMgr.CreateVolume(volID, sizeBytes, nil, nil); err != nil {
			return storage.VolumeRef{}, fmt.Errorf("create volume %q: %w", volID, err)
		}
		return storage.VolumeRef{VolumeID: volID}, nil
	}

	// Case: no size specified. Volume must already exist.
	if existing == nil {
		return storage.VolumeRef{}, fmt.Errorf("volume %q does not exist; create it first with --volume %q:<size>", volID, volID)
	}
	return storage.VolumeRef{VolumeID: volID}, nil
}
