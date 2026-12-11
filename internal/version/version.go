// Package version contains application version and build metadata.
package version

import "fmt"

// These variables can be overridden at link time for release builds.
var (
	Version   = "dev"
	GitCommit = "unknown"
	BuildDate = "unknown"
)

// String returns the version and build metadata for CLI display.
func String() string {
	return fmt.Sprintf("%s (commit: %s, built: %s)", Version, GitCommit, BuildDate)
}
