package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRuntimePrerequisitesReportMissingFirecrackerAndKernel(t *testing.T) {
	dir := t.TempDir()
	rootfs := writePrerequisiteFile(t, dir, "rootfs.ext4")
	probes := testPrerequisiteProbes()
	probes.lookPath = func(name string) (string, error) {
		return "", errors.New("not found")
	}

	results := checkRuntimePrerequisites(prerequisiteOptions{
		firecrackerPath: "missing-firecracker",
		rootfsPath:      rootfs,
	}, probes)

	assertPrerequisiteStatus(t, results, "Firecracker binary", prerequisiteError)
	assertPrerequisiteStatus(t, results, "Guest kernel", prerequisiteError)
}

func TestRuntimePrerequisitesReportMissingGuestAgentAndHostUtilities(t *testing.T) {
	dir := t.TempDir()
	kernel := writePrerequisiteFile(t, dir, "vmlinux")
	probes := testPrerequisiteProbes()
	probes.guestAgentPath = func(string) string {
		return filepath.Join(dir, "missing-agent")
	}
	probes.lookPath = func(name string) (string, error) {
		if name == "firecracker" {
			return "/usr/bin/firecracker", nil
		}
		return "", errors.New("not found")
	}

	results := checkRuntimePrerequisites(prerequisiteOptions{
		firecrackerPath: "firecracker",
		kernelPath:      kernel,
		image:           "ubuntu:24.04",
		imageMode:       true,
		diskSize:        "20G",
		volumes:         []string{"workspace:10G"},
	}, probes)

	assertPrerequisiteStatus(t, results, "Guest Agent binary", prerequisiteError)
	assertPrerequisiteStatus(t, results, "mkfs.ext4", prerequisiteError)
	assertPrerequisiteStatus(t, results, "e2fsck", prerequisiteError)
	assertPrerequisiteStatus(t, results, "resize2fs", prerequisiteError)
	assertPrerequisiteStatus(t, results, "qemu-img", prerequisiteError)
	assertPrerequisiteStatus(t, results, "qemu-nbd", prerequisiteError)
}

func TestRuntimePrerequisitesReportInaccessibleKVM(t *testing.T) {
	dir := t.TempDir()
	kernel := writePrerequisiteFile(t, dir, "vmlinux")
	rootfs := writePrerequisiteFile(t, dir, "rootfs.ext4")
	probes := testPrerequisiteProbes()
	probes.openDevice = func(path string) error {
		if path == "/dev/kvm" {
			return os.ErrPermission
		}
		return nil
	}

	results := checkRuntimePrerequisites(prerequisiteOptions{
		firecrackerPath: "firecracker",
		kernelPath:      kernel,
		rootfsPath:      rootfs,
	}, probes)

	assertPrerequisiteStatus(t, results, "KVM device", prerequisiteError)
}

func TestRuntimePrerequisitesReportUnavailableNBDDevice(t *testing.T) {
	dir := t.TempDir()
	kernel := writePrerequisiteFile(t, dir, "vmlinux")
	rootfs := writePrerequisiteFile(t, dir, "rootfs.ext4")
	probes := testPrerequisiteProbes()
	probes.openDevice = func(path string) error {
		if path == "/dev/nbd0" {
			return os.ErrPermission
		}
		return nil
	}

	results := checkRuntimePrerequisites(prerequisiteOptions{
		firecrackerPath: "firecracker",
		kernelPath:      kernel,
		rootfsPath:      rootfs,
		volumes:         []string{"workspace"},
	}, probes)

	assertPrerequisiteStatus(t, results, "NBD device", prerequisiteError)
}

func TestRuntimePrerequisitesCheckNetworkByPrivilegeMode(t *testing.T) {
	tests := []struct {
		name         string
		euid         int
		wantHelper   prerequisiteStatus
		wantSudo     prerequisiteStatus
		wantNetAdmin prerequisiteStatus
	}{
		{
			name:         "root",
			euid:         0,
			wantHelper:   prerequisiteNotChecked,
			wantSudo:     prerequisiteNotChecked,
			wantNetAdmin: prerequisiteOK,
		},
		{
			name:         "non-root",
			euid:         1000,
			wantHelper:   prerequisiteOK,
			wantSudo:     prerequisiteOK,
			wantNetAdmin: prerequisiteNotChecked,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			kernel := writePrerequisiteFile(t, dir, "vmlinux")
			rootfs := writePrerequisiteFile(t, dir, "rootfs.ext4")
			probes := testPrerequisiteProbes()
			probes.effectiveUID = func() int { return tt.euid }
			probes.hasCapability = func(capability uint) (bool, error) {
				if capability != netAdminCapability {
					t.Fatalf("unexpected capability check: %d", capability)
				}
				return true, nil
			}
			helperChecks := 0
			probes.validateNetworkHelper = func() error {
				helperChecks++
				return nil
			}

			results := checkRuntimePrerequisites(prerequisiteOptions{
				firecrackerPath: "firecracker",
				kernelPath:      kernel,
				rootfsPath:      rootfs,
				networkEnabled:  true,
				firewallEnabled: true,
			}, probes)

			assertPrerequisiteStatus(t, results, "Network helper", tt.wantHelper)
			assertPrerequisiteStatus(t, results, "sudo", tt.wantSudo)
			if tt.wantNetAdmin == prerequisiteNotChecked {
				assertPrerequisiteStatus(t, results, "CAP_NET_ADMIN", prerequisiteNotChecked)
			} else {
				assertPrerequisiteStatus(t, results, "CAP_NET_ADMIN", tt.wantNetAdmin)
			}
			assertPrerequisiteStatus(t, results, "nft", prerequisiteOK)
			assertPrerequisiteStatus(t, results, "iptables", prerequisiteOK)
			if (tt.euid == 0 && helperChecks != 0) || (tt.euid != 0 && helperChecks != 1) {
				t.Fatalf("helper validation calls = %d for euid %d", helperChecks, tt.euid)
			}
		})
	}
}

func TestRuntimePrerequisitesRespectFeatureSelection(t *testing.T) {
	dir := t.TempDir()
	kernel := writePrerequisiteFile(t, dir, "vmlinux")
	rootfs := writePrerequisiteFile(t, dir, "rootfs.ext4")
	probes := testPrerequisiteProbes()

	results := checkRuntimePrerequisites(prerequisiteOptions{
		firecrackerPath: "firecracker",
		kernelPath:      kernel,
		rootfsPath:      rootfs,
		firewallEnabled: true,
	}, probes)

	assertPrerequisiteStatus(t, results, "Embedded Guest Agent", prerequisiteNotChecked)
	assertPrerequisiteStatus(t, results, "mkfs.ext4", prerequisiteNotChecked)
	assertPrerequisiteStatus(t, results, "e2fsck", prerequisiteNotChecked)
	assertPrerequisiteStatus(t, results, "resize2fs", prerequisiteNotChecked)
	assertPrerequisiteStatus(t, results, "qemu-img", prerequisiteNotChecked)
	assertPrerequisiteStatus(t, results, "qemu-nbd", prerequisiteNotChecked)
	assertPrerequisiteStatus(t, results, "NBD device", prerequisiteNotChecked)
	assertPrerequisiteStatus(t, results, "Networking", prerequisiteNotChecked)
	assertPrerequisiteStatus(t, results, "nft", prerequisiteNotChecked)
	assertPrerequisiteStatus(t, results, "iptables", prerequisiteNotChecked)
}

func TestRuntimePrerequisitesReportTrustedHelperFailureForNonRoot(t *testing.T) {
	dir := t.TempDir()
	kernel := writePrerequisiteFile(t, dir, "vmlinux")
	rootfs := writePrerequisiteFile(t, dir, "rootfs.ext4")
	probes := testPrerequisiteProbes()
	probes.validateNetworkHelper = func() error {
		return errors.New("helper is not root-owned")
	}

	results := checkRuntimePrerequisites(prerequisiteOptions{
		firecrackerPath: "firecracker",
		kernelPath:      kernel,
		rootfsPath:      rootfs,
		networkEnabled:  true,
		firewallEnabled: false,
	}, probes)

	assertPrerequisiteStatus(t, results, "Network helper", prerequisiteError)
	assertPrerequisiteStatus(t, results, "sudo", prerequisiteOK)
	assertPrerequisiteStatus(t, results, "nft", prerequisiteNotChecked)
	assertPrerequisiteStatus(t, results, "iptables", prerequisiteNotChecked)
}

func TestRuntimePrerequisiteErrorIncludesNetworkHelperLocation(t *testing.T) {
	dir := t.TempDir()
	kernel := writePrerequisiteFile(t, dir, "vmlinux")
	rootfs := writePrerequisiteFile(t, dir, "rootfs.ext4")
	probes := testPrerequisiteProbes()
	probes.validateNetworkHelper = func() error {
		return errors.New("helper is not root-owned")
	}

	err := runtimePrerequisiteError(prerequisiteOptions{
		firecrackerPath: "firecracker",
		kernelPath:      kernel,
		rootfsPath:      rootfs,
		networkEnabled:  true,
	}, probes)
	if err == nil {
		t.Fatal("expected network helper prerequisite error")
	}
	for _, expected := range []string{
		"/usr/local/libexec/bunn-burrow/bunn-network-helper",
		"root-owned",
		"helper is not root-owned",
	} {
		if !strings.Contains(err.Error(), expected) {
			t.Errorf("diagnostic %q does not contain %q", err, expected)
		}
	}
}

func TestMissingPrerequisitesErrorOnlyReportsFailures(t *testing.T) {
	err := missingPrerequisitesError([]prerequisiteResult{
		{
			Check:   "Firecracker binary",
			Status:  prerequisiteOK,
			Checked: "/usr/bin/firecracker",
		},
		{
			Check:      "Guest kernel",
			Status:     prerequisiteError,
			Checked:    "No path configured (expected a readable file).",
			Why:        "Firecracker requires a kernel.",
			Resolution: "Set runtime.kernel_path or pass --kernel.",
		},
	})
	if err == nil {
		t.Fatal("expected missing prerequisite error")
	}
	message := err.Error()
	for _, expected := range []string{
		"missing runtime prerequisites:",
		"Guest kernel",
		"runtime.kernel_path",
	} {
		if !strings.Contains(message, expected) {
			t.Errorf("diagnostic %q does not contain %q", message, expected)
		}
	}
	if strings.Contains(message, "Firecracker binary") {
		t.Fatalf("successful prerequisite was reported: %s", message)
	}
}

func TestMissingPrerequisitesErrorIsNilWhenNothingIsMissing(t *testing.T) {
	if err := missingPrerequisitesError(nil); err != nil {
		t.Fatalf("missingPrerequisitesError(nil) = %v, want nil", err)
	}
}

func TestRuntimePrerequisiteErrorIncludesExpectedLocationsAndFixes(t *testing.T) {
	dir := t.TempDir()
	probes := testPrerequisiteProbes()
	probes.guestAgentPath = func(string) string {
		return filepath.Join(dir, "guest-agent-static")
	}
	probes.lookPath = func(name string) (string, error) {
		return "", errors.New("not found")
	}

	err := runtimePrerequisiteError(prerequisiteOptions{
		firecrackerPath: "/opt/firecracker",
		kernelPath:      "/opt/vmlinux",
		image:           "ubuntu:24.04",
		imageMode:       true,
	}, probes)
	if err == nil {
		t.Fatal("expected missing prerequisite error")
	}
	message := err.Error()
	for _, expected := range []string{
		"/opt/firecracker",
		"/opt/vmlinux",
		"runtime.kernel_path",
		filepath.Join(dir, "guest-agent-static"),
		"--guest-agent/BUNN_GUEST_AGENT",
		"mkfs.ext4 (expected as an executable on PATH)",
		"e2fsprogs",
	} {
		if !strings.Contains(message, expected) {
			t.Errorf("diagnostic %q does not contain %q", message, expected)
		}
	}
}

func TestRootCommandDoesNotRegisterDoctorCommand(t *testing.T) {
	cmd := NewRootCommand()
	for _, child := range cmd.Commands() {
		if child.Name() == "doctor" {
			t.Fatal("standalone doctor command should not be registered")
		}
	}
}

func testPrerequisiteProbes() prerequisiteProbes {
	return prerequisiteProbes{
		goos:         "linux",
		goarch:       "amd64",
		effectiveUID: func() int { return 1000 },
		lookPath: func(name string) (string, error) {
			return "/usr/bin/" + name, nil
		},
		stat: func(path string) (os.FileInfo, error) {
			switch path {
			case "/dev/kvm":
				return prerequisiteTestFileInfo{mode: os.ModeDevice | os.ModeCharDevice | 0o600}, nil
			case "/dev/nbd0":
				return prerequisiteTestFileInfo{mode: os.ModeDevice | 0o600}, nil
			default:
				return os.Stat(path)
			}
		},
		openDevice: func(string) error {
			return nil
		},
		hasCapability: func(uint) (bool, error) {
			return false, nil
		},
		networkHelperPath: "/usr/local/libexec/bunn-burrow/bunn-network-helper",
		validateNetworkHelper: func() error {
			return nil
		},
		guestAgentPath: func(configured string) string {
			if configured != "" {
				return configured
			}
			return "/tmp/unused-guest-agent"
		},
		nbdDevicePath: "/dev/nbd0",
	}
}

type prerequisiteTestFileInfo struct {
	mode os.FileMode
}

func (i prerequisiteTestFileInfo) Name() string       { return "device" }
func (i prerequisiteTestFileInfo) Size() int64        { return 0 }
func (i prerequisiteTestFileInfo) Mode() os.FileMode  { return i.mode }
func (i prerequisiteTestFileInfo) ModTime() time.Time { return time.Time{} }
func (i prerequisiteTestFileInfo) IsDir() bool        { return false }
func (i prerequisiteTestFileInfo) Sys() any           { return nil }

func writePrerequisiteFile(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("test"), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

func assertPrerequisiteStatus(t *testing.T, results []prerequisiteResult, check string, want prerequisiteStatus) {
	t.Helper()
	for _, result := range results {
		if result.Check == check {
			if result.Status != want {
				t.Fatalf("%s status = %q, want %q; result: %+v", check, result.Status, want, result)
			}
			if result.Why == "" {
				t.Fatalf("%s result has no explanation: %+v", check, result)
			}
			if (result.Status == prerequisiteError || result.Status == prerequisiteWarning) && result.Resolution == "" {
				t.Fatalf("%s result has no resolution: %+v", check, result)
			}
			return
		}
	}
	t.Fatalf("no result for check %q in %+v", check, results)
}
