package storage

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Omkar-Ugal/bunn-burrow/internal/template"
)

// nbdAvailable reports whether qemu-nbd can open /dev/nbd devices.
// Requires root/CAP_SYS_ADMIN in most environments.
func nbdAvailable() bool {
	if _, err := os.Stat("/dev/nbd0"); err != nil {
		return false
	}
	tmpFile, err := os.CreateTemp("", "nbd-test-*.qcow2")
	if err != nil {
		return false
	}
	tmpFile.Close()
	defer os.Remove(tmpFile.Name())
	if err := exec.Command("qemu-img", "create", "-f", "qcow2", tmpFile.Name(), "1M").Run(); err != nil {
		return false
	}

	cmd := exec.Command("qemu-nbd", "-f", "qcow2", "-c", "/dev/nbd0", tmpFile.Name())
	if err := cmd.Start(); err != nil {
		return false
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err == nil
	case <-time.After(500 * time.Millisecond):
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return true
	}
}

func TestValidateVolumeID(t *testing.T) {
	tests := []struct {
		name string
		id   string
		want error
	}{
		{"valid", "my-volume", nil},
		{"valid with dashes", "vol-1", nil},
		{"empty", "", errors.New("volume id is required")},
		{"path separator", "a/b", errors.New("volume id \"a/b\" must not contain path separators")},
		{"dot", ".", errors.New("volume id \".\" is reserved")},
		{"dotdot", "..", errors.New("volume id \"..\" is reserved")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateVolumeID(tt.id)
			if tt.want == nil {
				if err != nil {
					t.Errorf("ValidateVolumeID(%q) = %v, want nil", tt.id, err)
				}
				return
			}
			if err == nil {
				t.Errorf("ValidateVolumeID(%q) = nil, want error", tt.id)
				return
			}
			if err.Error() != tt.want.Error() {
				t.Errorf("ValidateVolumeID(%q) = %v, want %v", tt.id, err, tt.want)
			}
		})
	}
}

func TestVolumeCreateInspectListDelete(t *testing.T) {
	dir := t.TempDir()
	metaStore := NewMetadataStore(dir)
	tmplStore := template.New(dir)
	layerMgr := NewLayerManager(dir, tmplStore)
	nbdMgr := NewNBDManager(0, 16, "/dev", filepath.Join(dir, "locks"))

	volMgr := NewVolumeManager(DefaultVolumeConfig(dir), layerMgr, nbdMgr, metaStore)
	if err := volMgr.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}

	vol, err := volMgr.CreateVolume("test-vol", 1024*1024*1024, nil, nil)
	if err != nil {
		t.Fatalf("CreateVolume: %v", err)
	}
	if vol.ID != "test-vol" {
		t.Errorf("CreateVolume ID = %q, want %q", vol.ID, "test-vol")
	}
	if vol.SizeBytes != 1024*1024*1024 {
		t.Errorf("CreateVolume SizeBytes = %d, want %d", vol.SizeBytes, 1024*1024*1024)
	}
	if vol.State != VolumeStateActive {
		t.Errorf("CreateVolume State = %q, want %q", vol.State, VolumeStateActive)
	}

	got, err := volMgr.InspectVolume("test-vol")
	if err != nil {
		t.Fatalf("InspectVolume: %v", err)
	}
	if got == nil {
		t.Fatal("InspectVolume returned nil")
	}
	if got.ID != "test-vol" {
		t.Errorf("InspectVolume ID = %q, want %q", got.ID, "test-vol")
	}

	list, err := volMgr.ListVolumes()
	if err != nil {
		t.Fatalf("ListVolumes: %v", err)
	}
	if len(list) != 1 {
		t.Errorf("ListVolumes returned %d volumes, want 1", len(list))
	}

	if err := volMgr.DeleteVolume("test-vol"); err != nil {
		t.Fatalf("DeleteVolume: %v", err)
	}

	got, err = volMgr.InspectVolume("test-vol")
	if err != nil {
		t.Fatalf("InspectVolume after delete: %v", err)
	}
	if got != nil {
		t.Errorf("InspectVolume after delete = %v, want nil", got)
	}
}

func TestCreateVolumeDuplicate(t *testing.T) {
	dir := t.TempDir()
	metaStore := NewMetadataStore(dir)
	tmplStore := template.New(dir)
	layerMgr := NewLayerManager(dir, tmplStore)
	nbdMgr := NewNBDManager(0, 16, "/dev", filepath.Join(dir, "locks"))

	volMgr := NewVolumeManager(DefaultVolumeConfig(dir), layerMgr, nbdMgr, metaStore)
	if err := volMgr.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}

	if _, err := volMgr.CreateVolume("dup-vol", 1024*1024*1024, nil, nil); err != nil {
		t.Fatalf("first CreateVolume: %v", err)
	}
	if _, err := volMgr.CreateVolume("dup-vol", 1024*1024*1024, nil, nil); err == nil {
		t.Error("expected error for duplicate volume creation")
	}
}

func TestAttachDetachVolume(t *testing.T) {
	if !nbdAvailable() {
		t.Skip("qemu-nbd /dev/nbd access not available (requires root)")
	}
	dir := t.TempDir()
	metaStore := NewMetadataStore(dir)
	tmplStore := template.New(dir)
	layerMgr := NewLayerManager(dir, tmplStore)
	nbdMgr := NewNBDManager(0, 16, "/dev", filepath.Join(dir, "locks"))

	volMgr := NewVolumeManager(DefaultVolumeConfig(dir), layerMgr, nbdMgr, metaStore)
	if err := volMgr.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}

	if _, err := volMgr.CreateVolume("attach-vol", 1024*1024*1024, nil, nil); err != nil {
		t.Fatalf("CreateVolume: %v", err)
	}

	devicePath, err := volMgr.AttachVolume(context.Background(), "attach-vol", "vm-1")
	if err != nil {
		t.Fatalf("AttachVolume: %v", err)
	}
	if devicePath == "" {
		t.Error("AttachVolume returned empty device path")
	}

	if err := volMgr.DetachVolume("attach-vol"); err != nil {
		t.Fatalf("DetachVolume: %v", err)
	}

	vol, err := volMgr.InspectVolume("attach-vol")
	if err != nil {
		t.Fatalf("InspectVolume after detach: %v", err)
	}
	if vol.State != VolumeStateActive {
		t.Errorf("State after detach = %q, want %q", vol.State, VolumeStateActive)
	}
}

func TestVolumeRecover(t *testing.T) {
	dir := t.TempDir()

	// Create a volume with the first manager.
	metaStore1 := NewMetadataStore(dir)
	tmplStore1 := template.New(dir)
	layerMgr1 := NewLayerManager(dir, tmplStore1)
	nbdMgr1 := NewNBDManager(0, 16, "/dev", filepath.Join(dir, "locks"))
	volMgr1 := NewVolumeManager(DefaultVolumeConfig(dir), layerMgr1, nbdMgr1, metaStore1)
	if err := volMgr1.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}

	if _, err := volMgr1.CreateVolume("persisted-vol", 1024*1024*1024, nil, nil); err != nil {
		t.Fatalf("CreateVolume: %v", err)
	}

	// Create a second manager and recover. Simulates process restart.
	metaStore2 := NewMetadataStore(dir)
	tmplStore2 := template.New(dir)
	layerMgr2 := NewLayerManager(dir, tmplStore2)
	nbdMgr2 := NewNBDManager(0, 16, "/dev", filepath.Join(dir, "locks"))
	volMgr2 := NewVolumeManager(DefaultVolumeConfig(dir), layerMgr2, nbdMgr2, metaStore2)
	if err := volMgr2.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}
	if err := volMgr2.Recover(); err != nil {
		t.Fatalf("Recover: %v", err)
	}

	vol, err := volMgr2.InspectVolume("persisted-vol")
	if err != nil {
		t.Fatalf("InspectVolume after recover: %v", err)
	}
	if vol == nil {
		t.Fatal("InspectVolume after recover returned nil")
	}
	if vol.ID != "persisted-vol" {
		t.Errorf("Recovered volume ID = %q, want %q", vol.ID, "persisted-vol")
	}

	list, err := volMgr2.ListVolumes()
	if err != nil {
		t.Fatalf("ListVolumes after recover: %v", err)
	}
	if len(list) != 1 {
		t.Errorf("ListVolumes after recover returned %d volumes, want 1", len(list))
	}
}

func TestDeleteVolumeAttached(t *testing.T) {
	if !nbdAvailable() {
		t.Skip("qemu-nbd /dev/nbd access not available (requires root)")
	}
	dir := t.TempDir()
	metaStore := NewMetadataStore(dir)
	tmplStore := template.New(dir)
	layerMgr := NewLayerManager(dir, tmplStore)
	nbdMgr := NewNBDManager(0, 16, "/dev", filepath.Join(dir, "locks"))

	volMgr := NewVolumeManager(DefaultVolumeConfig(dir), layerMgr, nbdMgr, metaStore)
	if err := volMgr.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}

	if _, err := volMgr.CreateVolume("attached-vol", 1024*1024*1024, nil, nil); err != nil {
		t.Fatalf("CreateVolume: %v", err)
	}
	if _, err := volMgr.AttachVolume(context.Background(), "attached-vol", "vm-1"); err != nil {
		t.Fatalf("AttachVolume: %v", err)
	}

	if err := volMgr.DeleteVolume("attached-vol"); err == nil {
		t.Error("expected error when deleting attached volume")
	}

	if _, err := os.Stat(volMgr.volumePath("attached-vol")); err != nil {
		t.Errorf("volume file should still exist after failed delete: %v", err)
	}
}
