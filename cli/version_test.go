package cli

import (
	"bytes"
	"testing"

	"github.com/Omkar-Ugal/bunn-burrow/internal/version"
)

func TestRootVersionFlag(t *testing.T) {
	var out bytes.Buffer
	cmd := NewRootCommand()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--version"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute --version: %v", err)
	}
	want := "bunn version " + version.String() + "\n"
	if got := out.String(); got != want {
		t.Errorf("--version output = %q, want %q", got, want)
	}
}
