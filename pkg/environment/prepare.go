package environment

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/Omkar-Ugal/bunn-burrow/internal/image"
	"github.com/Omkar-Ugal/bunn-burrow/internal/observability"
	internalprepare "github.com/Omkar-Ugal/bunn-burrow/internal/prepare"
)

// GuestOS identifies the guest operating system family. Only "linux" is
// implemented; FreeBSD, OpenBSD, and Windows are future extension points.
type GuestOS string

const (
	// GuestOSLinux is the Linux guest operating system.
	GuestOSLinux GuestOS = "linux"
)

// ImageFormat identifies the on-disk root filesystem image format.
type ImageFormat string

const (
	// ImageFormatExt4 is an ext4 filesystem image, bootable by Firecracker.
	ImageFormatExt4 ImageFormat = "ext4"
)

// ImagePreparer prepares a root filesystem from an image reference. It is
// intentionally free of OCI-specific types so that non-OCI formats (raw,
// QCOW2) can be added later without changing the VM lifecycle or VMM config.
// OCI is the initial implementation. The produced root filesystem is not
// tied to any particular VMM backend; the caller is responsible for selecting
// a compatible kernel and boot configuration.
type ImagePreparer interface {
	// Prepare resolves and prepares an image reference into a root filesystem.
	// guestAgentVersion is a content hash of the Guest Agent binary used to
	// invalidate prepared artifacts when the agent changes.
	Prepare(ctx context.Context, ref string, guestAgentVersion string) (*Prepared, error)
}

// Config contains the storage and Guest Agent settings for OCI preparation.
type Config struct {
	CacheDir    string
	GuestAgent  string
	OverlaySize int64
	Logger      *slog.Logger
	Metrics     *observability.Metrics
	Tracing     *observability.TracingProvider
}

// Prepared describes a rootfs produced by a preparation pipeline. The fields
// distinguish the operating system, kernel, root filesystem, image format,
// and guest initialization from the virtual machine backend.
type Prepared struct {
	CacheKey       string
	RootfsPath     string
	ImageReference string
	ImageDigest    string

	// GuestOS is the guest operating system family (e.g. "linux"). It is
	// informational metadata describing the image; the OCI preparation path
	// only supports linux and rejects other operating systems during
	// validation.
	GuestOS GuestOS
	// Architecture is the guest architecture (e.g. "amd64", "arm64"). It is
	// informational metadata describing the image; KVM requires it to match
	// the host architecture and validation rejects mismatches.
	Architecture string
	// KernelImage is the recommended kernel image path for booting this image.
	// The VMM boot configuration supplies the actual kernel; this is a hint
	// recorded at preparation time and is not applied by the preparer.
	KernelImage string
	// RootfsFormat is the on-disk root filesystem image format (e.g. "ext4").
	// It is informational metadata; the OCI preparation path always produces
	// an ext4 image.
	RootfsFormat ImageFormat
	// BootArgs are the kernel command-line arguments used to boot the rootfs.
	// They contain only legitimate kernel parameters (the default boot args).
	// OCI image ENV variables are process environment variables and are NOT
	// appended here; they are carried in Env and applied to guest sessions.
	BootArgs string
	// Env are the OCI image environment variables (ENV) applied to guest
	// sessions. They are passed to the guest process environment, not to the
	// kernel command line. The agent runs as PID 1 regardless of these values.
	Env []string
	// OCI image configuration recorded for reference. These fields are
	// informational only: the Guest Agent runs as PID 1 and is not overridden
	// by OCI ENTRYPOINT/CMD, and USER is not applied to guest sessions.
	Entrypoint []string
	Cmd        []string
	User       string
	// WorkDir is the OCI image working directory. The terminal CLI honors it
	// as the guest working directory when the user has not explicitly supplied
	// --workdir.
	WorkDir string
}

// Preparer exposes the shared OCI preparation pipeline to external Go modules.
type Preparer struct {
	inner    *internalprepare.Preparer
	cacheDir string
	logger   *slog.Logger
	metrics  *observability.Metrics
	tracing  *observability.TracingProvider
}

// Compile-time check that *Preparer satisfies ImagePreparer.
var _ ImagePreparer = (*Preparer)(nil)

// NewPreparer creates a preparer backed by Bunn's existing OCI and layer caches.
func NewPreparer(cfg Config) (*Preparer, error) {
	if cfg.CacheDir == "" {
		return nil, fmt.Errorf("cache directory is required")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = observability.NopLogger()
	}
	inner, err := internalprepare.New(internalprepare.Config{
		CacheDir:    cfg.CacheDir,
		RootfsDir:   filepath.Join(cfg.CacheDir, "rootfs"),
		GuestAgent:  cfg.GuestAgent,
		OverlaySize: cfg.OverlaySize,
		Logger:      logger,
		Metrics:     cfg.Metrics,
		Tracing:     cfg.Tracing,
	})
	if err != nil {
		return nil, err
	}
	return &Preparer{
		inner:    inner,
		cacheDir: cfg.CacheDir,
		logger:   logger.With("component", "environment"),
		metrics:  cfg.Metrics,
		tracing:  cfg.Tracing,
	}, nil
}

// Prepare resolves an OCI reference or local preset and prepares it through the
// existing Bunn image, layer, and environment caches.
func (p *Preparer) Prepare(ctx context.Context, reference, guestAgentVersion string) (*Prepared, error) {
	resolved, err := ResolveImageReference(reference)
	if err != nil {
		return nil, err
	}
	ref, err := image.Parse(resolved)
	if err != nil {
		return nil, fmt.Errorf("parse image reference: %w", err)
	}
	env, err := p.inner.Prepare(ctx, ref, guestAgentVersion)
	if err != nil {
		return nil, err
	}
	return &Prepared{
		CacheKey:       env.CacheKey,
		RootfsPath:     env.RootfsPath,
		ImageReference: env.ImageReference,
		ImageDigest:    env.ImageDigest,
		GuestOS:        GuestOS(env.GuestOS),
		Architecture:   env.Architecture,
		KernelImage:    env.KernelImage,
		RootfsFormat:   ImageFormat(env.RootfsFormat),
		BootArgs:       env.BootArgs,
		Env:            env.Env,
		Entrypoint:     env.Entrypoint,
		Cmd:            env.Cmd,
		User:           env.User,
		WorkDir:        env.WorkDir,
	}, nil
}

// ResolveImageReference maps Bunn workstation presets to OCI references.
// Unrecognized references are passed through to the OCI image pipeline.
func ResolveImageReference(reference string) (string, error) {
	switch reference {
	case "bunn/ubuntu", "bunn/ubuntu:latest", "bunn/ubuntu:24.04":
		return "ubuntu:24.04", nil
	case "bunn/alpine", "bunn/alpine:latest", "bunn/alpine:3.24":
		return "alpine:3.24", nil
	case "bunn/debian", "bunn/debian:latest", "bunn/debian:12":
		return "debian:12", nil
	case "bunn/kali", "bunn/kali:latest", "bunn/kali-rolling":
		return "kali-rolling", nil
	case "bunn/python:3.12":
		return "python:3.12-alpine", nil
	case "bunn/node:20":
		return "node:20-alpine", nil
	case "bunn/go:1.26":
		return "golang:1.26-alpine", nil
	case "bunn/fullstack", "bunn/fullstack:latest":
		return "ubuntu:24.04", nil
	default:
		if reference == "" {
			return "", fmt.Errorf("image reference is required")
		}
		return reference, nil
	}
}

// GuestAgentVersion returns a content-based cache version for a Guest Agent
// binary so rebuilt agents do not reuse rootfs images containing older binaries.
func GuestAgentVersion(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open Guest Agent binary: %w", err)
	}

	hash := sha256.New()
	_, copyErr := io.Copy(hash, file)
	closeErr := file.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		return "", fmt.Errorf("hash Guest Agent binary: %w", err)
	}
	return fmt.Sprintf("sha256:%x", hash.Sum(nil)), nil
}
