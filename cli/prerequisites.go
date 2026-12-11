package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/Omkar-Ugal/bunn-burrow/internal/network"
	"github.com/Omkar-Ugal/bunn-burrow/vmm"
)

type prerequisiteStatus string

const (
	prerequisiteOK         prerequisiteStatus = "OK"
	prerequisiteWarning    prerequisiteStatus = "WARNING"
	prerequisiteError      prerequisiteStatus = "ERROR"
	prerequisiteNotChecked prerequisiteStatus = "NOT CHECKED"
	netAdminCapability                        = 12
)

type prerequisiteResult struct {
	Check      string
	Status     prerequisiteStatus
	Checked    string
	Why        string
	Resolution string
}

type prerequisiteOptions struct {
	firecrackerPath string
	kernelPath      string
	rootfsPath      string
	image           string
	guestAgentPath  string
	diskSize        string
	volumes         []string
	networkEnabled  bool
	firewallEnabled bool
	imageMode       bool
}

type prerequisiteProbes struct {
	goos                  string
	goarch                string
	effectiveUID          func() int
	lookPath              func(string) (string, error)
	stat                  func(string) (os.FileInfo, error)
	openDevice            func(string) error
	hasCapability         func(uint) (bool, error)
	networkHelperPath     string
	validateNetworkHelper func() error
	guestAgentPath        func(string) string
	nbdDevicePath         string
}

func defaultPrerequisiteProbes() prerequisiteProbes {
	return prerequisiteProbes{
		goos:         runtime.GOOS,
		goarch:       runtime.GOARCH,
		effectiveUID: os.Geteuid,
		lookPath:     exec.LookPath,
		stat:         os.Stat,
		openDevice: func(path string) error {
			file, err := os.OpenFile(path, os.O_RDWR|syscall.O_NONBLOCK, 0)
			if err != nil {
				return err
			}
			return file.Close()
		},
		hasCapability:     hasEffectiveCapability,
		networkHelperPath: network.NetworkHelperPath(),
		validateNetworkHelper: func() error {
			return network.ValidateNetworkHelper()
		},
		guestAgentPath: terminalGuestAgentPath,
		nbdDevicePath:  "/dev/nbd0",
	}
}

func checkRuntimePrerequisites(options prerequisiteOptions, probes prerequisiteProbes) []prerequisiteResult {
	var results []prerequisiteResult

	switch {
	case probes.goos != "linux":
		results = append(results, prerequisiteResult{
			Check:      "Host platform",
			Status:     prerequisiteError,
			Checked:    probes.goos + "/" + probes.goarch,
			Why:        "Bunn's supported runtime target requires Linux and Firecracker/KVM.",
			Resolution: "Run Bunn on a supported Linux host.",
		})
	case probes.goarch != "amd64":
		results = append(results, prerequisiteResult{
			Check:      "Host platform",
			Status:     prerequisiteWarning,
			Checked:    probes.goos + "/" + probes.goarch,
			Why:        "The initial published Bunn runtime target is Linux/amd64; other architectures are not validated.",
			Resolution: "Use a Linux/amd64 release or verify all runtime artifacts and KVM support for this architecture.",
		})
	default:
		results = append(results, prerequisiteResult{
			Check:   "Host platform",
			Status:  prerequisiteOK,
			Checked: probes.goos + "/" + probes.goarch,
			Why:     "The host matches the initial supported release target.",
		})
	}

	if probes.goos != "linux" {
		results = append(results, prerequisiteResult{
			Check:   "KVM device",
			Status:  prerequisiteNotChecked,
			Checked: "Linux /dev/kvm access",
			Why:     "KVM is only used on Linux.",
		})
	} else if err := checkDevice("/dev/kvm", os.ModeCharDevice, probes); err != nil {
		results = append(results, prerequisiteResult{
			Check:      "KVM device",
			Status:     prerequisiteError,
			Checked:    "/dev/kvm is a character device and can be opened read/write",
			Why:        "Firecracker requires access to KVM to create a microVM.",
			Resolution: fmt.Sprintf("Ensure /dev/kvm exists and grant this user access through the system's KVM device group. Bunn does not change device permissions. Details: %v", err),
		})
	} else {
		results = append(results, prerequisiteResult{
			Check:   "KVM device",
			Status:  prerequisiteOK,
			Checked: "/dev/kvm is a character device and can be opened read/write",
			Why:     "Firecracker needs KVM device access to start a microVM.",
		})
	}

	checkFirecracker(&results, options.firecrackerPath, probes)
	checkReadableFile(&results, "Guest kernel", options.kernelPath,
		"Firecracker needs a readable uncompressed ELF kernel to boot the guest.",
		"Set runtime.kernel_path or pass --kernel with a readable kernel image.")

	if options.imageMode {
		results = append(results, prerequisiteResult{
			Check:      "OCI root filesystem",
			Status:     prerequisiteNotChecked,
			Checked:    options.image,
			Why:        "OCI registry access is checked during image preparation; this preflight does not contact registries or download images.",
			Resolution: "Verify registry access and credentials separately, or run terminal with this image to resolve it.",
		})
		checkGuestAgent(&results, options.guestAgentPath, probes)
		checkExecutable(&results, probes, "mkfs.ext4",
			"OCI image preparation builds the guest ext4 root filesystem with mkfs.ext4.",
			"Install the e2fsprogs package from your Linux distribution.")
	} else {
		checkReadableFile(&results, "Guest root filesystem", options.rootfsPath,
			"Firecracker needs a readable root filesystem image.",
			"Set runtime.rootfs_path or pass --rootfs with a readable image.")
		results = append(results, prerequisiteResult{
			Check:      "Embedded Guest Agent",
			Status:     prerequisiteNotChecked,
			Checked:    "Contents of the selected root filesystem image",
			Why:        "A direct rootfs is not mounted or modified during preflight; it must already contain /sbin/bunn-agent.",
			Resolution: "Use a rootfs containing a compatible /sbin/bunn-agent, or use --image with a host Guest Agent binary.",
		})
		results = append(results, prerequisiteResult{
			Check:   "mkfs.ext4",
			Status:  prerequisiteNotChecked,
			Checked: "Not required for the selected direct-rootfs mode.",
			Why:     "mkfs.ext4 is only used when preparing OCI images.",
		})
	}

	if options.diskSize != "" {
		checkExecutable(&results, probes, "e2fsck",
			"--disk-size checks and repairs the copied ext4 filesystem before expansion.",
			"Install e2fsprogs from your Linux distribution.")
		checkExecutable(&results, probes, "resize2fs",
			"--disk-size expands the copied ext4 filesystem to the requested capacity.",
			"Install e2fsprogs from your Linux distribution.")
	} else {
		addNotChecked(&results, "e2fsck", "No --disk-size was selected; filesystem checking is not needed.")
		addNotChecked(&results, "resize2fs", "No --disk-size was selected; filesystem expansion is not needed.")
	}

	hasVolumes := len(options.volumes) > 0
	needsQEMUImg := hasNewVolume(options.volumes)
	if needsQEMUImg {
		checkExecutable(&results, probes, "qemu-img",
			"Creating a new --volume with a size creates a qcow2 image.",
			"Install QEMU's qemu-img utility from your Linux distribution.")
	} else {
		addNotChecked(&results, "qemu-img", "No new sized volume was selected.")
	}
	if hasVolumes {
		checkExecutable(&results, probes, "qemu-nbd",
			"Attaching a qcow2 --volume maps it through qemu-nbd as a raw block device for Firecracker.",
			"Install QEMU's qemu-nbd utility from your Linux distribution.")
		checkNBDDevice(&results, probes)
	} else {
		addNotChecked(&results, "qemu-nbd", "No --volume was selected.")
		addNotChecked(&results, "NBD device", "No --volume was selected.")
	}

	checkNetworking(&results, options, probes)
	return results
}

func checkFirecracker(results *[]prerequisiteResult, configured string, probes prerequisiteProbes) {
	candidate := vmm.ResolveFirecrackerBin(configured)
	path, err := probes.lookPath(candidate)
	if err != nil {
		resolution := "Install Firecracker or put an executable named firecracker on PATH; the default fallback is ~/.local/bin/firecracker."
		if configured != "" {
			resolution = fmt.Sprintf("Set runtime.firecracker_bin to an executable Firecracker path or install Firecracker. Details: %v", err)
		}
		*results = append(*results, prerequisiteResult{
			Check:      "Firecracker binary",
			Status:     prerequisiteError,
			Checked:    candidate,
			Why:        "The Firecracker VMM process is required to create and run a VM.",
			Resolution: resolution,
		})
		return
	}

	absolutePath, absErr := filepath.Abs(path)
	if absErr == nil {
		path = absolutePath
	}
	*results = append(*results, prerequisiteResult{
		Check:   "Firecracker binary",
		Status:  prerequisiteOK,
		Checked: path + " is executable",
		Why:     "The Firecracker VMM process is required to create and run a VM.",
	})
}

func checkGuestAgent(results *[]prerequisiteResult, configured string, probes prerequisiteProbes) {
	path := probes.guestAgentPath(configured)
	info, err := os.Stat(path)
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%q is not a regular file", path)
	}
	if err == nil {
		var file *os.File
		file, err = os.Open(path)
		if err == nil {
			err = file.Close()
		}
	}
	if err != nil {
		*results = append(*results, prerequisiteResult{
			Check:      "Guest Agent binary",
			Status:     prerequisiteError,
			Checked:    path,
			Why:        "OCI image preparation injects this binary as /sbin/bunn-agent, the guest's PID 1.",
			Resolution: fmt.Sprintf("Place a readable Guest Agent at %q or set --guest-agent/BUNN_GUEST_AGENT to its path. Lookup order is executable directory, bin/guest-agent-static, then ../bin/guest-agent-static. Details: %v", path, err),
		})
		return
	}
	*results = append(*results, prerequisiteResult{
		Check:   "Guest Agent binary",
		Status:  prerequisiteOK,
		Checked: path + " is a readable regular file",
		Why:     "OCI image preparation injects this binary as /sbin/bunn-agent, the guest's PID 1.",
	})
}

func checkReadableFile(results *[]prerequisiteResult, name, path, why, resolution string) {
	if path == "" {
		*results = append(*results, prerequisiteResult{
			Check:      name,
			Status:     prerequisiteError,
			Checked:    "No path configured (expected a readable file).",
			Why:        why,
			Resolution: resolution,
		})
		return
	}
	info, err := os.Stat(path)
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%q is not a regular file", path)
	}
	if err == nil {
		var file *os.File
		file, err = os.Open(path)
		if err == nil {
			err = file.Close()
		}
	}
	if err != nil {
		*results = append(*results, prerequisiteResult{
			Check:      name,
			Status:     prerequisiteError,
			Checked:    path,
			Why:        why,
			Resolution: fmt.Sprintf("%s Details: %v", resolution, err),
		})
		return
	}
	*results = append(*results, prerequisiteResult{
		Check:   name,
		Status:  prerequisiteOK,
		Checked: path + " is a readable regular file",
		Why:     why,
	})
}

func checkExecutable(results *[]prerequisiteResult, probes prerequisiteProbes, name, why, resolution string) {
	path, err := probes.lookPath(name)
	if err != nil {
		*results = append(*results, prerequisiteResult{
			Check:      name,
			Status:     prerequisiteError,
			Checked:    fmt.Sprintf("%s (expected as an executable on PATH)", name),
			Why:        why,
			Resolution: fmt.Sprintf("%s Details: %v", resolution, err),
		})
		return
	}
	*results = append(*results, prerequisiteResult{
		Check:   name,
		Status:  prerequisiteOK,
		Checked: path,
		Why:     why,
	})
}

func checkNBDDevice(results *[]prerequisiteResult, probes prerequisiteProbes) {
	if err := checkDevice(probes.nbdDevicePath, 0, probes); err != nil {
		*results = append(*results, prerequisiteResult{
			Check:      "NBD device",
			Status:     prerequisiteError,
			Checked:    probes.nbdDevicePath + " is a block device and can be opened read/write",
			Why:        "The current terminal storage manager starts allocation at /dev/nbd0 for qcow2 volumes.",
			Resolution: fmt.Sprintf("Load/configure the NBD device and grant the current user suitable access (or run with the required capability). Bunn does not attach or modify NBD devices during this check. Details: %v", err),
		})
		return
	}
	*results = append(*results, prerequisiteResult{
		Check:   "NBD device",
		Status:  prerequisiteOK,
		Checked: probes.nbdDevicePath + " is a block device and can be opened read/write",
		Why:     "The current terminal storage manager starts allocation at /dev/nbd0 for qcow2 volumes; preflight does not attach it or test NBD ioctls.",
	})
}

func checkDevice(path string, deviceMode os.FileMode, probes prerequisiteProbes) error {
	info, err := probes.stat(path)
	if err != nil {
		return err
	}
	mode := info.Mode()
	if mode&os.ModeDevice == 0 || mode&os.ModeCharDevice != deviceMode {
		if deviceMode == os.ModeCharDevice {
			return fmt.Errorf("%q is not a character device", path)
		}
		return fmt.Errorf("%q is not a block device", path)
	}
	return probes.openDevice(path)
}

func checkNetworking(results *[]prerequisiteResult, options prerequisiteOptions, probes prerequisiteProbes) {
	if !options.networkEnabled {
		addNotChecked(results, "Networking", "Networking is disabled for the selected run.")
		addNotChecked(results, "sudo", "Networking is disabled for the selected run.")
		addNotChecked(results, "Network helper", "Networking is disabled for the selected run.")
		addNotChecked(results, "nft", "Networking is disabled for the selected run.")
		addNotChecked(results, "iptables", "Networking is disabled for the selected run.")
		return
	}

	if probes.goos != "linux" {
		*results = append(*results, prerequisiteResult{
			Check:      "Networking",
			Status:     prerequisiteError,
			Checked:    "Linux bridge/TAP networking",
			Why:        "Bunn's host networking implementation uses Linux network interfaces and firewall APIs.",
			Resolution: "Run on Linux or disable VM networking.",
		})
		return
	}

	if probes.effectiveUID() == 0 {
		addNotChecked(results, "sudo", "Bunn runs host networking directly as root; sudo is not used.")
		addNotChecked(results, "Network helper", "Bunn runs host networking directly as root; the helper is not used.")
		capable, err := probes.hasCapability(netAdminCapability)
		if err != nil {
			*results = append(*results, prerequisiteResult{
				Check:      "CAP_NET_ADMIN",
				Status:     prerequisiteWarning,
				Checked:    "Effective capabilities in /proc/self/status",
				Why:        "Host networking needs CAP_NET_ADMIN; the effective capability could not be verified.",
				Resolution: fmt.Sprintf("Verify the process has CAP_NET_ADMIN. Details: %v", err),
			})
		} else if !capable {
			*results = append(*results, prerequisiteResult{
				Check:      "CAP_NET_ADMIN",
				Status:     prerequisiteError,
				Checked:    "CAP_NET_ADMIN is absent from the effective capability set",
				Why:        "Root UID alone does not guarantee permission to create bridges and TAP devices.",
				Resolution: "Run with CAP_NET_ADMIN or disable VM networking.",
			})
		} else {
			*results = append(*results, prerequisiteResult{
				Check:   "CAP_NET_ADMIN",
				Status:  prerequisiteOK,
				Checked: "CAP_NET_ADMIN is effective",
				Why:     "Creating bridges and TAP devices requires network-administration capability.",
			})
		}
	} else {
		addNotChecked(results, "CAP_NET_ADMIN", "Privileged networking is delegated to the root-owned helper.")
		sudoPath, err := probes.lookPath("sudo")
		if err != nil {
			*results = append(*results, prerequisiteResult{
				Check:      "sudo",
				Status:     prerequisiteError,
				Checked:    "sudo on PATH",
				Why:        "Non-root host networking delegates privileged operations through sudo.",
				Resolution: fmt.Sprintf("Install sudo or run with the required network privileges. Details: %v", err),
			})
		} else {
			*results = append(*results, prerequisiteResult{
				Check:      "sudo",
				Status:     prerequisiteOK,
				Checked:    sudoPath + " is available",
				Why:        "Non-root host networking delegates privileged operations through sudo.",
				Resolution: "Bunn does not invoke sudo during preflight; authorization and prompting behavior are not tested.",
			})
		}

		if err := probes.validateNetworkHelper(); err != nil {
			*results = append(*results, prerequisiteResult{
				Check:      "Network helper",
				Status:     prerequisiteError,
				Checked:    probes.networkHelperPath + " ownership and permissions",
				Why:        "Non-root host networking requires the trusted root-owned helper.",
				Resolution: fmt.Sprintf("Install the approved helper as a root-owned, non-group/world-writable regular file with secure parent directories. Details: %v", err),
			})
		} else {
			*results = append(*results, prerequisiteResult{
				Check:   "Network helper",
				Status:  prerequisiteOK,
				Checked: probes.networkHelperPath + " passes the existing ownership and permissions checks",
				Why:     "Non-root host networking delegates privileged operations to this helper.",
			})
		}
	}

	if options.firewallEnabled {
		checkExecutable(results, probes, "nft",
			"Networking with the firewall enabled installs the Bunn NAT ruleset using nftables.",
			"Install nftables from your Linux distribution.")
		checkExecutable(results, probes, "iptables",
			"Networking with the firewall enabled installs forwarding rules using iptables.",
			"Install iptables from your Linux distribution.")
	} else {
		addNotChecked(results, "nft", "The firewall is disabled for the selected run.")
		addNotChecked(results, "iptables", "The firewall is disabled for the selected run.")
	}
}

func hasNewVolume(volumes []string) bool {
	for _, spec := range volumes {
		_, size, hasSeparator := strings.Cut(spec, ":")
		if hasSeparator && size != "" {
			return true
		}
	}
	return false
}

func addNotChecked(results *[]prerequisiteResult, name, reason string) {
	*results = append(*results, prerequisiteResult{
		Check:   name,
		Status:  prerequisiteNotChecked,
		Checked: reason,
		Why:     "This prerequisite is only relevant when the corresponding feature is selected.",
	})
}

func hasEffectiveCapability(capability uint) (bool, error) {
	content, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return false, err
	}
	for _, line := range strings.Split(string(content), "\n") {
		if !strings.HasPrefix(line, "CapEff:") {
			continue
		}
		value := strings.TrimSpace(strings.TrimPrefix(line, "CapEff:"))
		caps, err := strconv.ParseUint(value, 16, 64)
		if err != nil {
			return false, fmt.Errorf("parse CapEff value %q: %w", value, err)
		}
		return caps&(uint64(1)<<capability) != 0, nil
	}
	return false, errors.New("CapEff not found in /proc/self/status")
}

// terminalPrerequisiteError reports only failed checks so normal runs stay quiet when ready.
func terminalPrerequisiteError(options prerequisiteOptions) error {
	return runtimePrerequisiteError(options, defaultPrerequisiteProbes())
}

func runtimePrerequisiteError(options prerequisiteOptions, probes prerequisiteProbes) error {
	results := checkRuntimePrerequisites(options, probes)
	return missingPrerequisitesError(results)
}

func missingPrerequisitesError(results []prerequisiteResult) error {
	var failures []prerequisiteResult
	for _, result := range results {
		if result.Status == prerequisiteError {
			failures = append(failures, result)
		}
	}
	if len(failures) == 0 {
		return nil
	}

	var message strings.Builder
	message.WriteString("missing runtime prerequisites:")
	for _, failure := range failures {
		fmt.Fprintf(&message, "\n  - %s: %s", failure.Check, failure.Checked)
		if failure.Why != "" {
			fmt.Fprintf(&message, "\n    Why: %s", failure.Why)
		}
		if failure.Resolution != "" {
			fmt.Fprintf(&message, "\n    Fix: %s", failure.Resolution)
		}
	}
	return errors.New(message.String())
}
