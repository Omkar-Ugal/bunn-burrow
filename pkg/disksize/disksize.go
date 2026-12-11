package disksize

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// MinDiskSize is the minimum guest disk size (1 GiB).
const MinDiskSize = int64(1 * 1024 * 1024 * 1024)

// MaxDiskSize is the maximum guest disk size (8 TiB).
const MaxDiskSize = int64(8 * 1024 * 1024 * 1024 * 1024)

// DefaultDiskSize is the default guest disk size when --disk-size is not specified.
const DefaultDiskSize = int64(10 * 1024 * 1024 * 1024) // 10 GiB

// ParseDiskSize parses a human-readable disk size string into bytes.
// Supported suffixes (case-insensitive): K, M, G, T.
// If no suffix is given, the value is interpreted as bytes.
// An empty string returns 0, nil (meaning "use default").
func ParseDiskSize(s string) (int64, error) {
	if s == "" {
		return 0, nil
	}

	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}

	suffix := ""
	numStr := s
	if len(s) > 1 {
		last := s[len(s)-1]
		if last == 'K' || last == 'k' || last == 'M' || last == 'm' ||
			last == 'G' || last == 'g' || last == 'T' || last == 't' {
			suffix = string(last)
			numStr = s[:len(s)-1]
		}
	}

	num, err := strconv.ParseInt(numStr, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid disk size %q: %w", s, err)
	}
	if num <= 0 {
		return 0, fmt.Errorf("disk size %q must be positive", s)
	}

	multiplier := int64(1)
	switch strings.ToUpper(suffix) {
	case "K":
		multiplier = 1024
	case "M":
		multiplier = 1024 * 1024
	case "G":
		multiplier = 1024 * 1024 * 1024
	case "T":
		multiplier = 1024 * 1024 * 1024 * 1024
	}

	size := num * multiplier
	if size < MinDiskSize {
		return 0, fmt.Errorf("disk size %q (%d bytes) is below minimum %d bytes", s, size, MinDiskSize)
	}
	if size > MaxDiskSize {
		return 0, fmt.Errorf("disk size %q (%d bytes) exceeds maximum %d bytes", s, size, MaxDiskSize)
	}

	return size, nil
}

// ValidateDiskSize checks that a disk size in bytes is within the allowed
// range [MinDiskSize, MaxDiskSize].
func ValidateDiskSize(sizeBytes int64) error {
	if sizeBytes <= 0 {
		return errors.New("disk size must be positive")
	}
	if sizeBytes < MinDiskSize {
		return fmt.Errorf("disk size %d bytes is below minimum %d bytes", sizeBytes, MinDiskSize)
	}
	if sizeBytes > MaxDiskSize {
		return fmt.Errorf("disk size %d bytes exceeds maximum %d bytes", sizeBytes, MaxDiskSize)
	}
	return nil
}
