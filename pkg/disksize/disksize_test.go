package disksize

import (
	"testing"
)

func TestParseDiskSize(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want int64
		err  bool
	}{
		{"empty", "", 0, false},
		{"bytes below min", "1024", 0, true},
		{"kilobytes below min", "1K", 0, true},
		{"megabytes below min", "256M", 0, true},
		{"gigabytes", "20G", 20 * 1024 * 1024 * 1024, false},
		{"terabytes", "1T", 1024 * 1024 * 1024 * 1024, false},
		{"lowercase g", "20g", 20 * 1024 * 1024 * 1024, false},
		{"lowercase t", "1t", 1024 * 1024 * 1024 * 1024, false},
		{"negative", "-1G", 0, true},
		{"zero", "0", 0, true},
		{"invalid suffix", "10X", 0, true},
		{"not a number", "abc", 0, true},
		{"below minimum", "512M", 0, true},
		{"at minimum", "1G", 1024 * 1024 * 1024, false},
		{"exceeds maximum", "9T", 0, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseDiskSize(tt.in)
			if tt.err {
				if err == nil {
					t.Fatalf("ParseDiskSize(%q) expected error, got %d", tt.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseDiskSize(%q) unexpected error: %v", tt.in, err)
			}
			if got != tt.want {
				t.Errorf("ParseDiskSize(%q) = %d, want %d", tt.in, got, tt.want)
			}
		})
	}
}

func TestValidateDiskSize(t *testing.T) {
	tests := []struct {
		name      string
		size      int64
		wantErr   bool
	}{
		{"zero", 0, true},
		{"negative", -1, true},
		{"below minimum", MinDiskSize - 1, true},
		{"at minimum", MinDiskSize, false},
		{"valid", 10 * 1024 * 1024 * 1024, false},
		{"at maximum", MaxDiskSize, false},
		{"above maximum", MaxDiskSize + 1, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateDiskSize(tt.size)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("ValidateDiskSize(%d) expected error, got nil", tt.size)
				}
			} else {
				if err != nil {
					t.Fatalf("ValidateDiskSize(%d) unexpected error: %v", tt.size, err)
				}
			}
		})
	}
}
