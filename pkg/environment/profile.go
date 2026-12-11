package environment

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Omkar-Ugal/bunn-burrow/internal/observability"
	"github.com/Omkar-Ugal/bunn-burrow/vmm"
	"go.opentelemetry.io/otel/attribute"
)

const fullstackProfileVersion = "fullstack-v1"

// packageManager defines how to install packages for a specific distribution.
type packageManager struct {
	name     string
	binary   string
	update   []string
	install  []string
	clean    []string
	packages []string
	env      []string
}

// debPackages is the default package set for apt-get based distributions
// (Debian, Ubuntu, Kali).
var debPackages = []string{
	"bash-completion",
	"build-essential",
	"ca-certificates",
	"curl",
	"dnsutils",
	"file",
	"git",
	"golang-go",
	"jq",
	"less",
	"make",
	"nodejs",
	"npm",
	"openssh-client",
	"pkg-config",
	"python3",
	"python3-dev",
	"python3-pip",
	"python3-venv",
	"ripgrep",
	"rsync",
	"rustc",
	"cargo",
	"tmux",
	"unzip",
	"vim-tiny",
	"wget",
	"xz-utils",
	"zip",
	"zsh",
}

// alpinePackages is the package set for apk based distributions (Alpine Linux).
var alpinePackages = []string{
	"bash",
	"bash-completion",
	"build-base",
	"ca-certificates",
	"curl",
	"file",
	"git",
	"go",
	"jq",
	"less",
	"make",
	"nodejs",
	"npm",
	"openssh-client",
	"pkgconfig",
	"python3",
	"py3-pip",
	"py3-venv",
	"ripgrep",
	"rsync",
	"rust",
	"cargo",
	"tmux",
	"unzip",
	"vim",
	"wget",
	"xz",
	"zip",
	"zsh",
}

// dnfPackages is the package set for dnf based distributions (Fedora, RHEL).
var dnfPackages = []string{
	"bash-completion",
	"ca-certificates",
	"curl",
	"file",
	"git",
	"golang",
	"jq",
	"less",
	"make",
	"nodejs",
	"npm",
	"openssh-clients",
	"pkgconfig",
	"python3",
	"python3-devel",
	"python3-pip",
	"python3-venv",
	"ripgrep",
	"rsync",
	"rust",
	"cargo",
	"tmux",
	"unzip",
	"vim-minimal",
	"wget",
	"xz",
	"zip",
	"zsh",
	"bind-utils",
	"gcc",
	"gcc-c++",
}

// packageManagers lists known package managers with their install commands
// and default package sets.
var packageManagers = []packageManager{
	{
		name:     "apt-get",
		binary:   "/usr/bin/apt-get",
		update:   []string{"update"},
		install:  []string{"install", "-y", "--no-install-recommends"},
		clean:    []string{"clean"},
		packages: debPackages,
		env:      []string{"DEBIAN_FRONTEND=noninteractive"},
	},
	{
		name:     "apk",
		binary:   "/sbin/apk",
		update:   []string{"update"},
		install:  []string{"add", "--no-cache"},
		clean:    []string{"cache", "clean"},
		packages: alpinePackages,
		env:      nil,
	},
	{
		name:     "dnf",
		binary:   "/usr/bin/dnf",
		update:   []string{"makecache"},
		install:  []string{"install", "-y"},
		clean:    []string{"clean", "all"},
		packages: dnfPackages,
		env:      nil,
	},
}

// detectPackageManagerWorkload returns a workload that detects which package
// manager is available inside the guest.
func detectPackageManagerWorkload() vmm.Workload {
	return vmm.Workload{
		ID:      "fullstack-detect-pkg-mgr",
		Cmd:     "sh",
		Args:    []string{"-c", "command -v apt-get apk dnf yum 2>/dev/null || true"},
		Env:     []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"},
		Dir:     "/",
		Timeout: 30 * time.Second,
	}
}

// selectPackageManager chooses the first package manager whose binary exists
// in the detection output.
func selectPackageManager(output string) *packageManager {
	lines := strings.Fields(output)
	available := make(map[string]bool)
	for _, line := range lines {
		available[line] = true
	}
	for _, pm := range packageManagers {
		if available[pm.binary] {
			return &pm
		}
	}
	return nil
}

// BuildFullstack derives a cached developer image from a prepared base.
// The base OCI rootfs is never modified; package installation runs in a VM
// backed by a private copy and the result is cached separately.
// The package manager is detected automatically based on what is available
// inside the guest rootfs.
func (p *Preparer) BuildFullstack(ctx context.Context, base *Prepared, config vmm.Config, output io.Writer) (_ *Prepared, resultErr error) {
	if p == nil || p.cacheDir == "" {
		return nil, fmt.Errorf("environment preparer is required")
	}
	if base == nil || base.RootfsPath == "" || base.CacheKey == "" {
		return nil, fmt.Errorf("prepared base image is required")
	}
	if output == nil {
		output = io.Discard
	}

	ctx, span := p.tracing.StartSpan(ctx, "environment.build_fullstack")
	span.SetAttributes(attribute.String("image.base_digest", base.ImageDigest))
	defer func() {
		if resultErr != nil {
			observability.RecordError(span, resultErr)
			p.logger.ErrorContext(ctx, "fullstack profile build failed", "error", resultErr)
		}
		span.End()
	}()

	profileDir := filepath.Join(p.cacheDir, "profiles", fullstackProfileKey(base.CacheKey))
	if err := os.MkdirAll(profileDir, 0o750); err != nil {
		return nil, fmt.Errorf("create fullstack profile directory: %w", err)
	}
	lock, err := acquireProfileLock(ctx, filepath.Join(profileDir, "build.lock"))
	if err != nil {
		return nil, fmt.Errorf("lock fullstack profile cache: %w", err)
	}
	defer func() {
		if err := releaseProfileLock(lock); err != nil {
			resultErr = errors.Join(resultErr, fmt.Errorf("release fullstack profile lock: %w", err))
		}
	}()

	rootfsPath := filepath.Join(profileDir, "rootfs.ext4")
	if info, err := os.Stat(rootfsPath); err == nil {
		if !info.Mode().IsRegular() || info.Size() == 0 {
			return nil, fmt.Errorf("cached fullstack rootfs %q is not a non-empty regular file", rootfsPath)
		}
		p.metrics.RecordImageCache("profile", true)
		span.SetAttributes(attribute.Bool("cache.hit", true))
		p.logger.InfoContext(ctx, "fullstack profile cache hit", "cache_key", fullstackProfileKey(base.CacheKey))
		return &Prepared{
			CacheKey:       fullstackProfileKey(base.CacheKey),
			RootfsPath:     rootfsPath,
			ImageReference: "bunn/fullstack:latest",
			ImageDigest:    base.ImageDigest,
		}, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("inspect cached fullstack rootfs: %w", err)
	}
	p.metrics.RecordImageCache("profile", false)
	span.SetAttributes(attribute.Bool("cache.hit", false))
	p.logger.InfoContext(ctx, "fullstack profile cache miss; provisioning VM", "base_digest", base.ImageDigest)
	if config.Network == nil || !config.Network.Enabled {
		return nil, fmt.Errorf("fullstack image provisioning requires guest networking")
	}

	tempPath := filepath.Join(profileDir, "rootfs.building.ext4")
	if err := os.Remove(tempPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("remove stale fullstack build: %w", err)
	}
	defer func() {
		if err := os.Remove(tempPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			resultErr = errors.Join(resultErr, fmt.Errorf("remove incomplete fullstack rootfs: %w", err))
		}
	}()

	copyCmd := exec.CommandContext(ctx, "cp", "--reflink=auto", "--sparse=always", "--preserve=mode", "--", base.RootfsPath, tempPath)
	if outputBytes, err := copyCmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("copy rootfs for fullstack profile: %w: %s", err, string(outputBytes))
	}

	config.RootFS = tempPath
	config.RootFSReadOnly = false
	config.ID = ""
	if config.Logger == nil {
		config.Logger = p.logger
	}
	if config.Metrics == nil {
		config.Metrics = p.metrics
	}
	if config.Tracing == nil {
		config.Tracing = p.tracing
	}
	sandbox, err := vmm.NewSandboxWithContext(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("create fullstack provisioning VM: %w", err)
	}
	closed := false
	defer func() {
		if closed {
			return
		}
		closeCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := sandbox.Close(closeCtx); err != nil {
			resultErr = errors.Join(resultErr, fmt.Errorf("close fullstack provisioning VM: %w", err))
		}
	}()

	if err := sandbox.Start(ctx); err != nil {
		return nil, fmt.Errorf("start fullstack provisioning VM: %w", err)
	}

	// Step 1: Detect the package manager inside the guest.
	detect := detectPackageManagerWorkload()
	var detectOutput strings.Builder
	exitCode, err := sandbox.Execute(ctx, detect, &detectOutput, &detectOutput)
	if err != nil {
		return nil, fmt.Errorf("detect package manager: %w", err)
	}
	if exitCode != 0 {
		return nil, fmt.Errorf("package manager detection exited with status %d", exitCode)
	}

	pm := selectPackageManager(detectOutput.String())
	if pm == nil {
		return nil, fmt.Errorf("no supported package manager found in guest (checked: apt-get, apk, dnf, yum)")
	}

	// Step 2: Update package index.
	updateEnv := append([]string{}, pm.env...)
	updateEnv = append(updateEnv, "HOME=/root", "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
	workloads := []vmm.Workload{
		{
			ID:      "fullstack-pkg-update",
			Cmd:     pm.binary,
			Args:    pm.update,
			Env:     updateEnv,
			Dir:     "/",
			Timeout: 15 * time.Minute,
		},
		{
			ID:      "fullstack-pkg-install",
			Cmd:     pm.binary,
			Args:    append(append([]string{}, pm.install...), pm.packages...),
			Env:     updateEnv,
			Dir:     "/",
			Timeout: 30 * time.Minute,
		},
		{
			ID:      "fullstack-pkg-clean",
			Cmd:     pm.binary,
			Args:    pm.clean,
			Env:     updateEnv,
			Dir:     "/",
			Timeout: 2 * time.Minute,
		},
	}
	for _, workload := range workloads {
		exitCode, err := sandbox.Execute(ctx, workload, output, output)
		if err != nil {
			return nil, fmt.Errorf("run %s in fullstack VM: %w", workload.ID, err)
		}
		if exitCode != 0 {
			return nil, fmt.Errorf("%s in fullstack VM exited with status %d", workload.ID, exitCode)
		}
	}

	closeCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	closeErr := sandbox.Close(closeCtx)
	cancel()
	if closeErr != nil {
		return nil, fmt.Errorf("close fullstack provisioning VM: %w", closeErr)
	}
	closed = true

	if err := os.Rename(tempPath, rootfsPath); err != nil {
		return nil, fmt.Errorf("publish fullstack rootfs: %w", err)
	}

	return &Prepared{
		CacheKey:       fullstackProfileKey(base.CacheKey),
		RootfsPath:     rootfsPath,
		ImageReference: "bunn/fullstack:latest",
		ImageDigest:    base.ImageDigest,
	}, nil
}

func fullstackProfileKey(baseCacheKey string) string {
	material := baseCacheKey + "\x00" + fullstackProfileVersion
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte(material)))
	return "fullstack-" + sum
}

func acquireProfileLock(ctx context.Context, path string) (*os.File, error) {
	lock, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return lock, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			return nil, errors.Join(err, lock.Close())
		}
		select {
		case <-ctx.Done():
			return nil, errors.Join(ctx.Err(), lock.Close())
		case <-ticker.C:
		}
	}
}

func releaseProfileLock(lock *os.File) error {
	unlockErr := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	closeErr := lock.Close()
	return errors.Join(unlockErr, closeErr)
}
