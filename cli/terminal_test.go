package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/Omkar-Ugal/bunn-burrow/internal/storage"
	"github.com/Omkar-Ugal/bunn-burrow/internal/template"
)

func TestResolveVolumeNewWithSize(t *testing.T) {
	dir := t.TempDir()
	volMgr := newTestVolumeManager(t, dir)

	ref, err := resolveVolume(volMgr, "workspace:10G", "vm-1")
	if err != nil {
		t.Fatalf("resolveVolume new with size: %v", err)
	}
	if ref.VolumeID != "workspace" {
		t.Errorf("VolumeID = %q, want %q", ref.VolumeID, "workspace")
	}

	vol, err := volMgr.InspectVolume("workspace")
	if err != nil {
		t.Fatalf("InspectVolume: %v", err)
	}
	if vol == nil {
		t.Fatal("volume was not created")
	}
	if vol.SizeBytes != 10*1024*1024*1024 {
		t.Errorf("volume size = %d, want %d", vol.SizeBytes, 10*1024*1024*1024)
	}
}

func TestResolveVolumeAttachExisting(t *testing.T) {
	dir := t.TempDir()
	volMgr := newTestVolumeManager(t, dir)

	if _, err := volMgr.CreateVolume("existing-vol", 5*1024*1024*1024, nil, nil); err != nil {
		t.Fatalf("CreateVolume: %v", err)
	}

	ref, err := resolveVolume(volMgr, "existing-vol", "vm-1")
	if err != nil {
		t.Fatalf("resolveVolume attach existing: %v", err)
	}
	if ref.VolumeID != "existing-vol" {
		t.Errorf("VolumeID = %q, want %q", ref.VolumeID, "existing-vol")
	}
}

func TestResolveVolumeNonexistentWithoutSize(t *testing.T) {
	dir := t.TempDir()
	volMgr := newTestVolumeManager(t, dir)

	_, err := resolveVolume(volMgr, "missing", "vm-1")
	if err == nil {
		t.Fatal("expected error for nonexistent volume without size")
	}
}

func TestResolveVolumeExistingWithSize(t *testing.T) {
	dir := t.TempDir()
	volMgr := newTestVolumeManager(t, dir)

	if _, err := volMgr.CreateVolume("existing-vol", 5*1024*1024*1024, nil, nil); err != nil {
		t.Fatalf("CreateVolume: %v", err)
	}

	_, err := resolveVolume(volMgr, "existing-vol:10G", "vm-1")
	if err == nil {
		t.Fatal("expected error for existing volume with size")
	}
}

func TestResolveVolumeInvalidID(t *testing.T) {
	dir := t.TempDir()
	volMgr := newTestVolumeManager(t, dir)

	_, err := resolveVolume(volMgr, "a/b", "vm-1")
	if err == nil {
		t.Fatal("expected error for invalid volume ID")
	}
}

func TestResolveVolumeInvalidSize(t *testing.T) {
	dir := t.TempDir()
	volMgr := newTestVolumeManager(t, dir)

	_, err := resolveVolume(volMgr, "workspace:not-a-size", "vm-1")
	if err == nil {
		t.Fatal("expected error for invalid size")
	}
}

func TestResolveVolumeEmptyID(t *testing.T) {
	dir := t.TempDir()
	volMgr := newTestVolumeManager(t, dir)

	_, err := resolveVolume(volMgr, ":10G", "vm-1")
	if err == nil {
		t.Fatal("expected error for empty volume ID")
	}
}

func TestResizeRootfsImage(t *testing.T) {
	dir := t.TempDir()
	workDir := filepath.Join(dir, "work")

	// Create a small ext4 image to use as the base rootfs.
	baseImage := filepath.Join(dir, "base.ext4")
	if err := exec.Command("mkfs.ext4", "-q", "-F", "-O", "^has_journal", baseImage, "65536").Run(); err != nil {
		t.Fatalf("mkfs.ext4: %v", err)
	}

	baseInfo, err := os.Stat(baseImage)
	if err != nil {
		t.Fatalf("stat base image: %v", err)
	}

	resizedPath, err := resizeRootfsImage(baseImage, 20*1024*1024*1024, workDir, "vm-1")
	if err != nil {
		t.Fatalf("resizeRootfsImage: %v", err)
	}

	if resizedPath == "" {
		t.Fatal("resizeRootfsImage returned empty path")
	}

	// Verify the resized file exists and is at least the requested size.
	info, err := os.Stat(resizedPath)
	if err != nil {
		t.Fatalf("stat resized image: %v", err)
	}
	if info.Size() < 20*1024*1024*1024 {
		t.Errorf("resized image size = %d, want at least %d", info.Size(), 20*1024*1024*1024)
	}

	// Verify the base image was not modified.
	baseInfo2, err := os.Stat(baseImage)
	if err != nil {
		t.Fatalf("stat base image after resize: %v", err)
	}
	if baseInfo2.Size() != baseInfo.Size() {
		t.Errorf("base image was modified: size changed from %d to %d", baseInfo.Size(), baseInfo2.Size())
	}

	// Verify the filesystem is still valid.
	if out, err := exec.Command("e2fsck", "-f", "-n", resizedPath).CombinedOutput(); err != nil {
		t.Errorf("e2fsck on resized image: %v\noutput: %s", err, string(out))
	}
}

func newTestVolumeManager(t *testing.T, dir string) *storage.VolumeManager {
	t.Helper()
	metaStore := storage.NewMetadataStore(dir)
	tmplStore := template.New(dir)
	layerMgr := storage.NewLayerManager(dir, tmplStore)
	nbdMgr := storage.NewNBDManager(0, 16, "/dev", filepath.Join(dir, "locks"))
	volMgr := storage.NewVolumeManager(storage.DefaultVolumeConfig(dir), layerMgr, nbdMgr, metaStore)
	if err := volMgr.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}
	return volMgr
}
