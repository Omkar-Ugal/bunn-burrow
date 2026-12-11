package vmm

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestConfigValidateDiskSize(t *testing.T) {
	dir := t.TempDir()
	kernelPath := filepath.Join(dir, "kernel")
	if err := os.WriteFile(kernelPath, []byte("fake"), 0o644); err != nil {
		t.Fatalf("write kernel: %v", err)
	}
	rootfsPath := filepath.Join(dir, "rootfs")
	if err := os.WriteFile(rootfsPath, []byte("fake"), 0o644); err != nil {
		t.Fatalf("write rootfs: %v", err)
	}

	tests := []struct {
		name     string
		diskSize int64
		wantErr  bool
	}{
		{"zero disk size (unset)", 0, false},
		{"minimum valid size", 1 * 1024 * 1024 * 1024, false},
		{"default size", 10 * 1024 * 1024 * 1024, false},
		{"large valid size", 50 * 1024 * 1024 * 1024, false},
		{"below minimum", 1*1024*1024*1024 - 1, true},
		{"exceeds maximum", 9 * 1024 * 1024 * 1024 * 1024, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := Config{
				KernelImage:   kernelPath,
				RootFS:        rootfsPath,
				DiskSize:      tt.diskSize,
				VCPU:          2,
				MemSizeMiB:    1024,
				VsockCID:      3,
				VsockPort:     8080,
				StartTimeout:  10 * time.Second,
				StopTimeout:   15 * time.Second,
				StopGraceTimeout: 5 * time.Second,
			}
			err := cfg.Validate()
			if tt.wantErr {
				if err == nil {
					t.Fatalf("Validate() with DiskSize=%d expected error, got nil", tt.diskSize)
				}
			} else {
				if err != nil {
					t.Fatalf("Validate() with DiskSize=%d unexpected error: %v", tt.diskSize, err)
				}
			}
		})
	}
}
