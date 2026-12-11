package version

import "testing"

func TestMetadataDefaults(t *testing.T) {
	if Version != "dev" {
		t.Errorf("Version = %q, want dev", Version)
	}
	if GitCommit != "unknown" {
		t.Errorf("GitCommit = %q, want unknown", GitCommit)
	}
	if BuildDate != "unknown" {
		t.Errorf("BuildDate = %q, want unknown", BuildDate)
	}
}

func TestStringIncludesBuildMetadata(t *testing.T) {
	originalVersion, originalCommit, originalBuildDate := Version, GitCommit, BuildDate
	t.Cleanup(func() {
		Version, GitCommit, BuildDate = originalVersion, originalCommit, originalBuildDate
	})

	Version = "v1.2.3"
	GitCommit = "abc1234"
	BuildDate = "2026-12-10T00:00:00Z"

	const want = "v1.2.3 (commit: abc1234, built: 2026-12-10T00:00:00Z)"
	if got := String(); got != want {
		t.Errorf("String() = %q, want %q", got, want)
	}
}
