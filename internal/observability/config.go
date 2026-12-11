// Package observability provides structured logging, Prometheus-compatible
// metrics, and optional OpenTelemetry tracing for the Bunn terminal runtime.
package observability

import (
	"fmt"
	"log/slog"
	"strings"
)

// DefaultServiceName is the default service identifier used in telemetry.
const DefaultServiceName = "bunn-terminal-runtime"

// Config holds observability configuration across logging, metrics, and tracing.
type Config struct {
	ServiceName string
	Logging     LoggingConfig
	Metrics     MetricsConfig
	Tracing     TracingConfig
}

// LoggingConfig configures structured logging.
type LoggingConfig struct {
	Level  string
	Format string
}

// MetricsConfig configures Prometheus-compatible metrics collection, file-based
// exposition, and an optional HTTP endpoint.
type MetricsConfig struct {
	Enabled bool
	File    string
	HTTP    MetricsHTTPConfig
}

// MetricsHTTPConfig configures the optional Prometheus HTTP endpoint.
type MetricsHTTPConfig struct {
	Enabled bool
	Address string
}

// TracingConfig configures optional OpenTelemetry tracing.
type TracingConfig struct {
	Enabled    bool
	Exporter   string
	Endpoint   string
	File       string
	SampleRate float64
	Insecure   bool
}

// ParseLogLevel parses a log level string into an slog.Level.
// Empty string defaults to slog.LevelInfo.
func ParseLogLevel(level string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "", "info":
		return slog.LevelInfo, nil
	case "debug":
		return slog.LevelDebug, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return slog.LevelInfo, fmt.Errorf("invalid log level %q: must be debug, info, warn, or error", level)
	}
}

// ValidateLogFormat checks that format is empty, "text", or "json".
func ValidateLogFormat(format string) error {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "text", "json":
		return nil
	default:
		return fmt.Errorf("invalid log format %q: must be text or json", format)
	}
}

// ValidateTracingExporter checks that exporter is supported.
func ValidateTracingExporter(exporter string) error {
	switch strings.ToLower(strings.TrimSpace(exporter)) {
	case "", "none", "file", "stderr", "otlp":
		return nil
	default:
		return fmt.Errorf("invalid tracing exporter %q: must be none, file, stderr, or otlp", exporter)
	}
}

// Validate checks all observability settings.
func (c Config) Validate() error {
	if _, err := ParseLogLevel(c.Logging.Level); err != nil {
		return err
	}
	if err := ValidateLogFormat(c.Logging.Format); err != nil {
		return err
	}
	if err := ValidateTracingExporter(c.Tracing.Exporter); err != nil {
		return err
	}
	if c.Tracing.SampleRate < 0 || c.Tracing.SampleRate > 1 {
		return fmt.Errorf("invalid tracing sample rate %v: must be between 0.0 and 1.0", c.Tracing.SampleRate)
	}
	if c.Tracing.Enabled {
		exp := strings.ToLower(strings.TrimSpace(c.Tracing.Exporter))
		if exp == "file" && strings.TrimSpace(c.Tracing.File) == "" {
			return fmt.Errorf("tracing.file is required when tracing exporter is %q", exp)
		}
	}
	return nil
}
