package cli

import (
	"fmt"
)

// Default Unix socket path retained for compatibility but no longer used
// by the daemon-independent terminal runtime.
const defaultSocketPath = "/tmp/bunn-burrowd.sock"

// strVal extracts a string value from a map, returning "" if not present or
// not a string.
func strVal(m map[string]interface{}, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

// intVal extracts an int value from a map, returning 0 if not present or
// not a float64 (JSON decodes numbers as float64).
func intVal(m map[string]interface{}, key string) int {
	if v, ok := m[key].(float64); ok {
		return int(v)
	}
	return 0
}

// uintVal extracts a uint32 value from a map, returning 0 if not present or
// not a float64.
func uintVal(m map[string]interface{}, key string) uint32 {
	if v, ok := m[key].(float64); ok {
		return uint32(v)
	}
	return 0
}

var _ = fmt.Sprintf
