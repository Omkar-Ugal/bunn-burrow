package prepare

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Omkar-Ugal/bunn-burrow/internal/envcache"
	"github.com/Omkar-Ugal/bunn-burrow/internal/image"
	"github.com/Omkar-Ugal/bunn-burrow/internal/image/cache"
	"github.com/Omkar-Ugal/bunn-burrow/internal/observability"
	"github.com/Omkar-Ugal/bunn-burrow/internal/rootfs"
	"github.com/Omkar-Ugal/bunn-burrow/internal/storage"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"go.opentelemetry.io/otel/attribute"
)

// Preparer orchestrates OCI image environment preparation: pulling, caching,
// extracting, building rootfs images, and preparing environments for Firecracker.
type Preparer struct {
	imageMgr   *image.Manager
	layerCache *cache.LayerCache
	envCache   *envcache.EnvironmentCache
	storage    *storage.Manager
	rootfsDir  string
	guestAgent string // path to guest agent binary to inject
	logger     *slog.Logger
	metrics    *observability.Metrics
	tracing    *observability.TracingProvider
}

// Config holds configuration for the Preparer.
type Config struct {
	CacheDir    string
	RootfsDir   string
	GuestAgent  string
	OverlaySize int64
	Logger      *slog.Logger
	Metrics     *observability.Metrics
	Tracing     *observability.TracingProvider
}

// defaultBootArgs are the default kernel command-line arguments used to boot
// a prepared Linux rootfs. The Guest Agent runs as PID 1 (init=/sbin/bunn-agent).
const defaultBootArgs = "console=ttyS0 reboot=k panic=1 pci=off root=/dev/vda rootfstype=ext4 rootwait rw init=/sbin/bunn-agent"

// New creates a new Preparer.
func New(cfg Config) (*Preparer, error) {
	if err := os.MkdirAll(cfg.CacheDir, 0o750); err != nil {
		return nil, fmt.Errorf("create cache dir: %w", err)
	}
	if err := os.MkdirAll(cfg.RootfsDir, 0o750); err != nil {
		return nil, fmt.Errorf("create rootfs dir: %w", err)
	}

	imgMgr := image.NewManager(cfg.CacheDir)
	layerCache := cache.New(filepath.Join(cfg.CacheDir, "layers"))
	if err := layerCache.EnsureDir(); err != nil {
		return nil, err
	}

	envCache := envcache.New(filepath.Join(cfg.CacheDir, "environments"))
	if err := envCache.EnsureDir(); err != nil {
		return nil, err
	}

	storageMgr := storage.New(
		filepath.Join(cfg.CacheDir, "base"),
		filepath.Join(cfg.CacheDir, "overlays"),
		cfg.OverlaySize,
	)
	if err := storageMgr.EnsureDirs(); err != nil {
		return nil, err
	}

	logger := cfg.Logger
	if logger == nil {
		logger = observability.NopLogger()
	}

	return &Preparer{
		imageMgr:   imgMgr,
		layerCache: layerCache,
		envCache:   envCache,
		storage:    storageMgr,
		rootfsDir:  cfg.RootfsDir,
		guestAgent: cfg.GuestAgent,
		logger:     logger.With("component", "prepare"),
		metrics:    cfg.Metrics,
		tracing:    cfg.Tracing,
	}, nil
}

// Prepare resolves an OCI image, downloads and caches its layers, extracts
// them into a rootfs, injects the Guest Agent, builds an ext4 image, and
// caches the prepared environment.
func (p *Preparer) Prepare(ctx context.Context, ref *image.Reference, guestAgentVersion string) (_ *envcache.Environment, retErr error) {
	start := time.Now()
	ctx, span := p.tracing.StartSpan(ctx, "prepare.image")
	span.SetAttributes(attribute.String("image.reference", ref.String()))
	defer func() {
		d := time.Since(start)
		p.metrics.ObserveImagePreparation(d, retErr)
		if retErr != nil {
			observability.RecordError(span, retErr)
			p.logger.ErrorContext(ctx, "image preparation failed", "image", ref.String(), "duration", d, "error", retErr)
		}
		span.End()
	}()

	// Resolve image first so we have the immutable digest for cache identity.
	img, err := p.imageMgr.Resolve(ctx, ref)
	if err != nil {
		return nil, fmt.Errorf("resolve image: %w", err)
	}

	// Get image digest for cache identity (uses resolved digest, not the tag).
	imageDigest, err := img.Digest()
	if err != nil {
		return nil, fmt.Errorf("image digest: %w", err)
	}

	// Get the image manifest for platform information and the image
	// configuration for boot behavior.
	manifest, err := image.Manifest(img)
	if err != nil {
		return nil, fmt.Errorf("read manifest: %w", err)
	}
	configFile, err := image.Config(img)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}

	// Determine the actual resolved platform from the manifest config
	// descriptor, falling back to the image configuration. The empty OS or
	// architecture is an error rather than a silent substitution of the host
	// platform, because KVM requires the guest and host architectures to match.
	platform, err := resolvedPlatform(manifest, configFile)
	if err != nil {
		return nil, fmt.Errorf("resolve image platform: %w", err)
	}

	// Cache key is based on resolved digest, actual platform, and Guest Agent
	// version. Using the resolved platform (not a hardcoded default) prevents
	// images built for different architectures from colliding in the cache.
	cacheKey := envcache.CacheKey(imageDigest.String(), platform.String(), guestAgentVersion)
	span.SetAttributes(
		attribute.String("image.digest", imageDigest.String()),
		attribute.String("image.platform", platform.String()),
	)

	// Check cache first.
	if cached := p.envCache.Get(cacheKey); cached != nil {
		p.metrics.RecordImageCache("env", true)
		span.SetAttributes(attribute.Bool("cache.hit", true))
		p.logger.InfoContext(ctx, "environment cache hit",
			"image", ref.String(), "digest", imageDigest.String(), "platform", platform.String())
		return cached, nil
	}
	p.metrics.RecordImageCache("env", false)
	span.SetAttributes(attribute.Bool("cache.hit", false))
	p.logger.InfoContext(ctx, "environment cache miss; preparing rootfs",
		"image", ref.String(), "digest", imageDigest.String(), "platform", platform.String())

	// Begin build (handles concurrent deduplication).
	shouldBuild, finish := p.envCache.BeginBuild(cacheKey)
	if !shouldBuild {
		// Another caller is building; wait for result.
		_ = finish
		cached := p.envCache.Get(cacheKey)
		if cached != nil {
			return cached, nil
		}
		return nil, fmt.Errorf("environment build failed for %s", cacheKey)
	}

	finished := false
	var complete func(error, *envcache.Environment)
	complete = func(err error, env *envcache.Environment) {
		if finished {
			return
		}
		finished = true
		finish(err, env)
	}
	defer complete(nil, nil)

	// Get config digest for cache identity.
	configRaw, err := json.Marshal(configFile)
	if err != nil {
		complete(fmt.Errorf("marshal config: %w", err), nil)
		return nil, err
	}

	// Validate guest compatibility against the resolved image platform before
	// downloading layers.
	if err := validateCompatibility(platform); err != nil {
		complete(fmt.Errorf("image compatibility: %w", err), nil)
		return nil, err
	}

	// Guest operating system and architecture, derived from the resolved image
	// platform.
	guestOS := platform.OS
	architecture := platform.Architecture

	// Apply OCI image configuration. The Guest Agent runs as PID 1 regardless
	// of OCI ENTRYPOINT/CMD, so those are recorded but never substituted for
	// the agent. ENV variables are carried in the environment (Environment.Env)
	// and applied to guest sessions, not appended to kernel boot arguments.
	bootArgs := bootArgsFromConfig(configFile)

	// Download and cache layers.
	layers, err := image.Layers(img)
	if err != nil {
		complete(fmt.Errorf("list layers: %w", err), nil)
		return nil, err
	}

	layerDigests := make([]string, 0, len(layers))
	for _, layer := range layers {
		digest, err := image.LayerDigest(layer)
		if err != nil {
			complete(fmt.Errorf("layer digest: %w", err), nil)
			return nil, err
		}
		layerDigests = append(layerDigests, digest)

		if p.layerCache.Has(digest) {
			p.metrics.RecordImageCache("layer", true)
			p.logger.DebugContext(ctx, "layer cache hit", "digest", digest)
			continue // already cached
		}
		p.metrics.RecordImageCache("layer", false)
		p.logger.DebugContext(ctx, "downloading image layer", "digest", digest)

		// Download layer to temp file.
		tmpFile := filepath.Join(p.rootfsDir, "tmp", digest+".tar")
		if err := os.MkdirAll(filepath.Dir(tmpFile), 0o750); err != nil {
			complete(fmt.Errorf("create tmp dir: %w", err), nil)
			return nil, err
		}

		out, err := os.OpenFile(tmpFile, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			complete(fmt.Errorf("create layer temp: %w", err), nil)
			return nil, err
		}

		if err := image.DownloadLayer(ctx, layer, out); err != nil {
			out.Close()
			os.Remove(tmpFile)
			complete(fmt.Errorf("download layer: %w", err), nil)
			return nil, err
		}
		out.Close()

		// Store in content-addressed cache.
		rc, err := os.Open(tmpFile)
		if err != nil {
			os.Remove(tmpFile)
			complete(fmt.Errorf("open layer temp: %w", err), nil)
			return nil, err
		}

		if err := p.layerCache.Store(digest, rc); err != nil {
			rc.Close()
			os.Remove(tmpFile)
			complete(fmt.Errorf("cache layer: %w", err), nil)
			return nil, err
		}
		rc.Close()
		os.Remove(tmpFile)
	}

	// Extract layers into rootfs directory.
	extractDir := filepath.Join(p.rootfsDir, "extract", cacheKey)
	if err := os.RemoveAll(extractDir); err != nil {
		complete(fmt.Errorf("clean extract dir: %w", err), nil)
		return nil, err
	}
	if err := os.MkdirAll(extractDir, 0o755); err != nil {
		complete(fmt.Errorf("create extract dir: %w", err), nil)
		return nil, err
	}

	builder := rootfs.New(extractDir)
	if err := builder.PrepareDir(); err != nil {
		complete(fmt.Errorf("prepare rootfs dir: %w", err), nil)
		return nil, err
	}

	for _, digest := range layerDigests {
		rc, err := p.layerCache.Get(digest)
		if err != nil {
			complete(fmt.Errorf("get cached layer: %w", err), nil)
			return nil, err
		}

		tmpFile := filepath.Join(p.rootfsDir, "tmp", digest+".extracted")
		out, err := os.OpenFile(tmpFile, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			rc.Close()
			complete(fmt.Errorf("create extraction temp: %w", err), nil)
			return nil, err
		}
		if _, err := io.Copy(out, rc); err != nil {
			rc.Close()
			out.Close()
			os.Remove(tmpFile)
			complete(fmt.Errorf("copy layer: %w", err), nil)
			return nil, err
		}
		rc.Close()
		out.Close()

		if err := builder.ApplyLayer(tmpFile); err != nil {
			os.Remove(tmpFile)
			complete(fmt.Errorf("apply layer: %w", err), nil)
			return nil, err
		}
		os.Remove(tmpFile)
	}

	// Prepare required runtime mount points so the guest can mount proc/sys/dev
	// at boot. These directories are included in the rootfs but left empty; the
	// kernel/init mounts the actual filesystems over them.
	if err := ensureMountDirs(extractDir); err != nil {
		complete(fmt.Errorf("prepare mount points: %w", err), nil)
		return nil, err
	}

	// Inject Guest Agent into /sbin/bunn-agent.
	if p.guestAgent != "" {
		if err := injectGuestAgent(extractDir, p.guestAgent); err != nil {
			complete(fmt.Errorf("inject guest agent: %w", err), nil)
			return nil, err
		}
	}
	if err := builder.Finalize(); err != nil {
		complete(fmt.Errorf("finalize rootfs permissions: %w", err), nil)
		return nil, err
	}

	// Build ext4 image from the extracted rootfs.
	safeKey := envcache.SafeCacheKey(cacheKey)
	envDir := filepath.Join(p.storage.BaseDir(), safeKey)
	if err := os.MkdirAll(envDir, 0o750); err != nil {
		complete(fmt.Errorf("create env dir: %w", err), nil)
		return nil, err
	}

	ext4Path := filepath.Join(envDir, "rootfs.ext4")
	_, ext4Span := p.tracing.StartSpan(ctx, "rootfs.build_ext4")
	ext4Err := buildExt4Image(extractDir, ext4Path)
	if ext4Err != nil {
		observability.RecordError(ext4Span, ext4Err)
		ext4Span.End()
		complete(fmt.Errorf("build ext4 image: %w", ext4Err), nil)
		return nil, ext4Err
	}
	ext4Span.End()

	// Compute size.
	fi, err := os.Stat(ext4Path)
	if err != nil {
		complete(fmt.Errorf("stat ext4: %w", err), nil)
		return nil, err
	}

	env := &envcache.Environment{
		CacheKey:          cacheKey,
		ImageReference:    ref.String(),
		ImageDigest:       imageDigest.String(),
		Platform:          platform.String(),
		RootfsPath:        ext4Path,
		GuestAgentVersion: guestAgentVersion,
		RootfsFormat:      "ext4",
		ConfigDigest:      fmt.Sprintf("%x", configRaw),
		CreatedAt:         time.Now(),
		SizeBytes:         fi.Size(),
		GuestOS:           guestOS,
		Architecture:      architecture,
		KernelImage:       "",
		BootArgs:          bootArgs,
		Env:               configFile.Config.Env,
		Entrypoint:        configFile.Config.Entrypoint,
		Cmd:               configFile.Config.Cmd,
		User:              configFile.Config.User,
		WorkDir:           configFile.Config.WorkingDir,
	}

	// Store before signaling completion so waiters can read from disk immediately.
	if err := p.envCache.Store(env); err != nil {
		complete(fmt.Errorf("store environment: %w", err), nil)
		return nil, err
	}

	complete(nil, env)
	p.logger.InfoContext(ctx, "image prepared",
		"image", ref.String(), "digest", imageDigest.String(), "size_bytes", fi.Size(), "duration", time.Since(start))
	return env, nil
}

// BaseDir returns the base directory for prepared environments.
func (p *Preparer) BaseDir() string {
	return filepath.Join(p.storage.BasePath())
}

// CreateSandboxStorage creates independent writable storage for a sandbox.
// Returns the path to the overlay ext4 file.
func (p *Preparer) CreateSandboxStorage(sandboxID string) (string, error) {
	return p.storage.CreateOverlay(sandboxID)
}

// RemoveSandboxStorage removes a sandbox's writable storage.
func (p *Preparer) RemoveSandboxStorage(sandboxID string) error {
	return p.storage.RemoveOverlay(sandboxID)
}

// ListEnvironments returns all cached prepared environments.
func (p *Preparer) ListEnvironments() ([]*envcache.Environment, error) {
	return p.envCache.List()
}

// RemoveEnvironment removes a prepared environment from the cache.
func (p *Preparer) RemoveEnvironment(cacheKey string) error {
	return p.envCache.Remove(cacheKey)
}

// injectGuestAgent copies the guest agent binary into the rootfs at /sbin/bunn-agent.
// If /sbin is a symlink (common in usr-merged images such as Kali, Debian, Ubuntu),
// the symlink is preserved and the agent is installed at the resolved target path.
// The boot argument init=/sbin/bunn-agent resolves through the symlink at boot time.
func injectGuestAgent(rootDir, agentPath string) error {
	sbinDir := filepath.Join(rootDir, "sbin")

	// Resolve /sbin if it is a symlink, preventing escape from the rootfs.
	resolved, err := resolveSbinTarget(rootDir, sbinDir)
	if err != nil {
		return err
	}

	if resolved != "" {
		// /sbin is a symlink; install at the resolved target path.
		dst := filepath.Join(resolved, "bunn-agent")
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return fmt.Errorf("create agent directory: %w", err)
		}
		return installAgent(dst, agentPath)
	}

	// /sbin is absent or a real directory; ensure it exists as a directory.
	if err := os.MkdirAll(sbinDir, 0o755); err != nil {
		return fmt.Errorf("create sbin: %w", err)
	}

	dst := filepath.Join(sbinDir, "bunn-agent")
	return installAgent(dst, agentPath)
}

// installAgent copies the guest agent binary to dst.
func installAgent(dst, agentPath string) error {
	in, err := os.Open(agentPath)
	if err != nil {
		return fmt.Errorf("open guest agent: %w", err)
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return fmt.Errorf("create guest agent in rootfs: %w", err)
	}
	defer out.Close()

	if _, err := io.Copy(out, in); err != nil {
		return fmt.Errorf("copy guest agent: %w", err)
	}
	return nil
}

// resolveSbinTarget resolves the /sbin symlink target within rootDir.
// Returns "" if /sbin is not a symlink or does not exist.
// Returns an error if the symlink chain is broken or escapes rootDir.
func resolveSbinTarget(rootDir, sbinDir string) (string, error) {
	fi, err := os.Lstat(sbinDir)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", fmt.Errorf("stat /sbin: %w", err)
	}

	if fi.Mode()&os.ModeSymlink == 0 {
		// Not a symlink: a real directory (or absent, handled above).
		return "", nil
	}

	// Resolve the symlink chain, preventing escape from rootDir.
	target, err := resolveSymlinkChain(rootDir, sbinDir)
	if err != nil {
		return "", err
	}

	// The resolved path must be within rootDir.
	if target != rootDir && !strings.HasPrefix(target, rootDir+string(os.PathSeparator)) {
		return "", fmt.Errorf("/sbin symlink target %q escapes rootfs", target)
	}

	return target, nil
}

// resolveSymlinkChain follows a symlink chain starting at linkPath.
// It returns the final target path (absolute, within rootDir semantics).
func resolveSymlinkChain(rootDir, linkPath string) (string, error) {
	visited := make(map[string]bool)
	current := linkPath

	for i := 0; i < 40; i++ {
		if visited[current] {
			return "", fmt.Errorf("symlink loop at %q", current)
		}
		visited[current] = true

		target, err := os.Readlink(current)
		if err != nil {
			if os.IsNotExist(err) {
				return "", fmt.Errorf("broken symlink at %q", current)
			}
			return "", fmt.Errorf("read symlink %q: %w", current, err)
		}

		// Resolve relative targets against the directory containing the link.
		// Absolute targets are treated as relative to rootDir for safety.
		if filepath.IsAbs(target) {
			target = filepath.Join(rootDir, strings.TrimPrefix(target, "/"))
		} else {
			target = filepath.Join(filepath.Dir(current), target)
		}
		target = filepath.Clean(target)

		// Check if target is itself a symlink.
		fi, err := os.Lstat(target)
		if err != nil {
			if os.IsNotExist(err) {
				// Broken symlink: target does not exist.
				return "", fmt.Errorf("symlink target %q does not exist", target)
			}
			return "", fmt.Errorf("stat symlink target %q: %w", target, err)
		}

		if fi.Mode()&os.ModeSymlink == 0 {
			// Final target reached - not a symlink.
			return target, nil
		}

		// Target is another symlink; continue resolving.
		current = target
	}

	return "", fmt.Errorf("too many symlink levels")
}

// buildExt4Image creates an ext4 filesystem image from a directory tree.
func buildExt4Image(srcDir, dstPath string) error {
	// Estimate required size: walk directory and sum file sizes, add 50% headroom.
	var totalSize int64
	err := filepath.Walk(srcDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() {
			totalSize += info.Size()
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("walk source dir: %w", err)
	}
	// Add 50% headroom + 64MB for filesystem overhead.
	imageSize := totalSize*3/2 + 64*1024*1024
	if imageSize < 64*1024*1024 {
		imageSize = 64 * 1024 * 1024 // minimum 64MB
	}
	// Convert to 1K blocks for mkfs.ext4.
	sizeKB := imageSize / 1024

	// Populate directly from the directory tree so names and symlink targets
	// never become commands in a debugfs script.
	cmd := exec.Command("mkfs.ext4", "-q", "-F", "-O", "^has_journal", "-d", srcDir, dstPath, fmt.Sprintf("%d", sizeKB))
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("mkfs.ext4: %w\noutput: %s", err, string(output))
	}
	return nil
}

// validateCompatibility checks that the resolved image platform describes a
// guest that can boot under the host KVM/Firecracker. It returns a clear error
// for unsupported operating systems or architectures. The operating system and
// architecture must already be known; missing values are rejected by
// resolvedPlatform before this function is called.
func validateCompatibility(platform v1.Platform) error {
	if platform.OS != "linux" {
		return fmt.Errorf("unsupported guest OS %q; only linux is supported", platform.OS)
	}
	if platform.Architecture != runtime.GOARCH {
		return fmt.Errorf("unsupported architecture %q for host %q; KVM requires the guest and host architectures to match", platform.Architecture, runtime.GOARCH)
	}
	return nil
}

// resolvedPlatform determines the image's platform from the OCI manifest config
// descriptor, falling back to the image configuration. It returns an error if
// the operating system or architecture cannot be determined from either source,
// rather than silently substituting the host platform.
func resolvedPlatform(manifest *v1.Manifest, cfg *v1.ConfigFile) (v1.Platform, error) {
	platform := v1.Platform{}
	if manifest != nil && manifest.Config.Platform != nil {
		platform = *manifest.Config.Platform
	}
	if platform.OS == "" {
		platform.OS = cfg.OS
	}
	if platform.Architecture == "" {
		platform.Architecture = cfg.Architecture
	}
	if platform.OS == "" {
		return v1.Platform{}, fmt.Errorf("image operating system is not specified")
	}
	if platform.Architecture == "" {
		return v1.Platform{}, fmt.Errorf("image architecture is not specified")
	}
	return platform, nil
}

// bootArgsFromConfig returns the kernel command line used to boot a prepared
// Linux rootfs. It contains only legitimate kernel boot arguments; OCI image
// environment variables (ENV) are process environment variables, not kernel
// parameters, and are therefore kept out of the boot command line. They are
// carried separately in Environment.Env and applied to guest sessions.
func bootArgsFromConfig(cfg *v1.ConfigFile) string {
	return defaultBootArgs
}

// ensureMountDirs creates the runtime mount point directories (/proc, /sys,
// /dev, /run, /tmp) in the rootfs if they are not already present. The kernel
// or init mounts the actual filesystems over these empty directories at boot.
func ensureMountDirs(rootDir string) error {
	mountDirs := []string{"proc", "sys", "dev", "run", "tmp"}
	for _, dir := range mountDirs {
		path := filepath.Join(rootDir, dir)
		if _, err := os.Lstat(path); err == nil {
			continue
		} else if !os.IsNotExist(err) {
			return err
		}
		if err := os.MkdirAll(path, 0o755); err != nil {
			return fmt.Errorf("create mount point %s: %w", dir, err)
		}
	}
	return nil
}
