package cli

import (
	"bytes"
	"testing"

	"github.com/Omkar-Ugal/bunn-burrow/cli/helpers"
	"github.com/Omkar-Ugal/bunn-burrow/config"
	"github.com/Omkar-Ugal/bunn-burrow/internal/observability"
)

func TestRootObservabilityFlagsValidation(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr bool
	}{
		{"valid defaults", []string{"terminal", "--help"}, false},
		{"valid json debug", []string{"--log-level", "debug", "--log-format", "json", "terminal", "--help"}, false},
		{"invalid log level", []string{"--log-level", "trace", "terminal", "run"}, true},
		{"invalid log format", []string{"--log-format", "yaml", "terminal", "run"}, true},
		{"invalid tracing exporter", []string{"--tracing-exporter", "jaeger", "terminal", "run"}, true},
		{"file exporter missing file", []string{"--tracing-exporter", "file", "terminal", "run"}, true},
		{"invalid sample rate", []string{"--tracing-sample-rate", "1.5", "terminal", "run"}, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := NewRootCommand()
			cmd.SetArgs(tt.args)
			err := cmd.Execute()
			if tt.wantErr && err == nil {
				t.Fatalf("expected error for args %v, got nil", tt.args)
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("unexpected error for args %v: %v", tt.args, err)
			}
		})
	}
}

func TestResolveObservabilityConfigImpliedEnablement(t *testing.T) {
	loader := config.NewLoader()
	loader.Viper().Set(config.KeyMetricsFile, "/tmp/metrics.prom")
	loader.Viper().Set(config.KeyTracingExporter, "stderr")

	obs := helpers.ResolveObservabilityConfig(loader)
	if !obs.Metrics.Enabled {
		t.Error("expected metrics.enabled=true when metrics.file is set")
	}
	if !obs.Tracing.Enabled {
		t.Error("expected tracing.enabled=true when tracing.exporter is stderr")
	}
}

func TestResolveObservabilityConfigMetricsHTTPOptIn(t *testing.T) {
	loader := config.NewLoader()
	obs := helpers.ResolveObservabilityConfig(loader)
	if obs.Metrics.Enabled || obs.Metrics.HTTP.Enabled {
		t.Fatalf("metrics should remain disabled by default: %+v", obs.Metrics)
	}

	disabledTelemetry, err := observability.New(t.Context(), obs, &bytes.Buffer{})
	if err != nil {
		t.Fatalf("observability.New with metrics disabled: %v", err)
	}
	if disabledTelemetry.Metrics != nil {
		t.Fatal("disabled metrics should not initialize a registry")
	}
	if err := disabledTelemetry.Shutdown(t.Context()); err != nil {
		t.Fatalf("disabled Telemetry.Shutdown: %v", err)
	}

	loader.Viper().Set(config.KeyMetricsHTTPEnabled, true)
	loader.Viper().Set(config.KeyMetricsHTTPAddress, "127.0.0.1:19464")
	obs = helpers.ResolveObservabilityConfig(loader)
	if !obs.Metrics.Enabled || !obs.Metrics.HTTP.Enabled {
		t.Fatalf("HTTP endpoint should imply metrics collection: %+v", obs.Metrics)
	}
	if obs.Metrics.HTTP.Address != "127.0.0.1:19464" {
		t.Errorf("metrics HTTP address = %q, want 127.0.0.1:19464", obs.Metrics.HTTP.Address)
	}

	tel, err := observability.New(t.Context(), obs, &bytes.Buffer{})
	if err != nil {
		t.Fatalf("observability.New: %v", err)
	}
	if tel.Metrics == nil {
		t.Fatal("metrics should be initialized when HTTP endpoint is enabled")
	}
	if err := tel.Shutdown(t.Context()); err != nil {
		t.Fatalf("Telemetry.Shutdown: %v", err)
	}
}
