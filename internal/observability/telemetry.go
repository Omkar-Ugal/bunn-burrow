package observability

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"time"
)

// Telemetry bundles structured logging, metrics, and tracing for a runtime or
// CLI invocation. Every field is safe to use through its helpers even if a
// component is disabled.
type Telemetry struct {
	Logger  *slog.Logger
	Metrics *Metrics
	Tracing *TracingProvider
	cfg     Config
}

// New initializes logging, optional metrics, and optional tracing. If metrics
// or tracing export cannot be initialized, callers may log the returned error
// or run with telemetry disabled depending on configuration strictness.
func New(ctx context.Context, cfg Config, errOut io.Writer) (*Telemetry, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	logger, err := NewLogger(cfg.Logging, errOut)
	if err != nil {
		return nil, err
	}

	var metrics *Metrics
	if cfg.Metrics.Enabled || cfg.Metrics.File != "" || cfg.Metrics.HTTP.Enabled {
		metrics = NewMetrics()
	}

	tracing, err := NewTracingProvider(ctx, cfg.Tracing, cfg.ServiceName, errOut)
	if err != nil {
		return nil, err
	}

	return &Telemetry{
		Logger:  logger,
		Metrics: metrics,
		Tracing: tracing,
		cfg:     cfg,
	}, nil
}

// Shutdown flushes tracing spans and writes metrics to cfg.Metrics.File if
// configured. A bounded timeout is applied if ctx has no deadline.
func (t *Telemetry) Shutdown(ctx context.Context) error {
	if t == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
	}

	var errs []error
	if t.Tracing != nil {
		if err := t.Tracing.Shutdown(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	if t.Metrics != nil && t.cfg.Metrics.File != "" {
		if err := t.Metrics.FlushFile(t.cfg.Metrics.File); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
