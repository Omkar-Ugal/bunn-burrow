package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestObservabilityConfigDefaultsAndEnvOverride(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	yamlContent := `
logging:
  level: warn
  format: json
metrics:
  enabled: true
  file: /tmp/from-file.prom
  http:
    enabled: true
    address: 127.0.0.1:19464
tracing:
  enabled: true
  exporter: file
  file: /tmp/from-file-traces.json
  sample_rate: 0.5
`
	if err := os.WriteFile(cfgPath, []byte(yamlContent), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	t.Setenv("BUNN_BURROW_LOGGING_LEVEL", "debug")
	t.Setenv("BUNN_BURROW_TRACING_EXPORTER", "otlp")
	t.Setenv("BUNN_BURROW_TRACING_ENDPOINT", "http://127.0.0.1:4318")

	loader := NewLoader()
	cfg, err := loader.Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.Logging.Level != "debug" {
		t.Errorf("Logging.Level = %q, want debug (env override)", cfg.Logging.Level)
	}
	if cfg.Logging.Format != "json" {
		t.Errorf("Logging.Format = %q, want json", cfg.Logging.Format)
	}
	if !cfg.Metrics.Enabled || cfg.Metrics.File != "/tmp/from-file.prom" {
		t.Errorf("Metrics = %+v, want enabled with /tmp/from-file.prom", cfg.Metrics)
	}
	if !cfg.Metrics.HTTP.Enabled || cfg.Metrics.HTTP.Address != "127.0.0.1:19464" {
		t.Errorf("Metrics.HTTP = %+v, want enabled at 127.0.0.1:19464", cfg.Metrics.HTTP)
	}
	if !cfg.Tracing.Enabled || cfg.Tracing.Exporter != "otlp" || cfg.Tracing.Endpoint != "http://127.0.0.1:4318" {
		t.Errorf("Tracing = %+v, unexpected", cfg.Tracing)
	}

	if cfg.Tracing.SampleRate != 0.5 {
		t.Errorf("Tracing.SampleRate = %v, want 0.5", cfg.Tracing.SampleRate)
	}
}

func TestMetricsHTTPDefaultsAndEnvironment(t *testing.T) {
	t.Setenv("BUNN_BURROW_METRICS_HTTP_ENABLED", "true")
	t.Setenv("BUNN_BURROW_METRICS_HTTP_ADDRESS", "127.0.0.1:19465")

	cfg, err := NewLoader().Load(filepath.Join(t.TempDir(), "missing.yaml"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.Metrics.HTTP.Enabled || cfg.Metrics.HTTP.Address != "127.0.0.1:19465" {
		t.Fatalf("Metrics.HTTP = %+v, want enabled at environment address", cfg.Metrics.HTTP)
	}

	defaults := Defaults()
	if defaults.Metrics.HTTP.Enabled {
		t.Error("metrics HTTP endpoint should be disabled by default")
	}
	if defaults.Metrics.HTTP.Address != "127.0.0.1:9464" {
		t.Errorf("default metrics HTTP address = %q, want 127.0.0.1:9464", defaults.Metrics.HTTP.Address)
	}
}
