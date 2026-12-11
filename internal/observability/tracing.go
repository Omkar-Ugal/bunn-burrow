package observability

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/exporters/stdout/stdouttrace"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// TracingProvider manages an optional OpenTelemetry TracerProvider and its
// underlying exporter resources. When disabled, it wraps a no-op provider.
type TracingProvider struct {
	provider trace.TracerProvider
	sdk      *sdktrace.TracerProvider
	tracer   trace.Tracer
	closer   io.Closer
}

// NewTracingProvider creates a TracingProvider from cfg. When tracing is
// disabled or exporter is "none", a zero-overhead no-op provider is returned.
func NewTracingProvider(ctx context.Context, cfg TracingConfig, serviceName string, errOut io.Writer) (*TracingProvider, error) {
	if serviceName == "" {
		serviceName = DefaultServiceName
	}
	if err := ValidateTracingExporter(cfg.Exporter); err != nil {
		return nil, err
	}
	if cfg.SampleRate < 0 || cfg.SampleRate > 1 {
		return nil, fmt.Errorf("invalid tracing sample rate %v: must be between 0.0 and 1.0", cfg.SampleRate)
	}

	exporter := strings.ToLower(strings.TrimSpace(cfg.Exporter))
	if !cfg.Enabled || exporter == "" || exporter == "none" {
		np := noop.NewTracerProvider()
		return &TracingProvider{
			provider: np,
			tracer:   np.Tracer(serviceName),
		}, nil
	}

	var (
		spanExp sdktrace.SpanExporter
		closer  io.Closer
		err     error
	)

	switch exporter {
	case "stderr":
		if errOut == nil {
			errOut = os.Stderr
		}
		spanExp, err = stdouttrace.New(stdouttrace.WithWriter(errOut))
	case "file":
		if strings.TrimSpace(cfg.File) == "" {
			return nil, fmt.Errorf("tracing.file is required when exporter is %q", exporter)
		}
		if err := os.MkdirAll(filepath.Dir(cfg.File), 0o750); err != nil {
			return nil, fmt.Errorf("create trace output dir: %w", err)
		}
		f, openErr := os.OpenFile(cfg.File, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if openErr != nil {
			return nil, fmt.Errorf("open trace output file %q: %w", cfg.File, openErr)
		}
		closer = f
		spanExp, err = stdouttrace.New(stdouttrace.WithWriter(f))
		if err != nil {
			_ = f.Close()
		}
	case "otlp":
		spanExp, err = newOTLPHTTPExporter(ctx, cfg)
	default:
		return nil, fmt.Errorf("unsupported tracing exporter %q", cfg.Exporter)
	}
	if err != nil {
		return nil, fmt.Errorf("initialize %s trace exporter: %w", exporter, err)
	}

	sampleRate := cfg.SampleRate
	if sampleRate == 0 && cfg.Enabled {
		// Default sample rate in Config when omitted is 1.0 unless explicitly
		// set; if caller constructed TracingConfig directly with zero value,
		// sample everything so enabling tracing works out of the box.
		sampleRate = 1.0
	}

	res := resource.NewWithAttributes("", attribute.String("service.name", serviceName))
	opts := []sdktrace.TracerProviderOption{
		sdktrace.WithResource(res),
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(sampleRate))),
	}
	if exporter == "otlp" {
		opts = append(opts, sdktrace.WithBatcher(spanExp, sdktrace.WithExportTimeout(3*time.Second)))
	} else {
		opts = append(opts, sdktrace.WithSyncer(spanExp))
	}

	tp := sdktrace.NewTracerProvider(opts...)
	return &TracingProvider{
		provider: tp,
		sdk:      tp,
		tracer:   tp.Tracer(serviceName),
		closer:   closer,
	}, nil
}

// NewTracingProviderFromSDK wraps an externally constructed *sdktrace.TracerProvider
// (useful in unit tests with an in-memory span exporter).
func NewTracingProviderFromSDK(tp *sdktrace.TracerProvider, serviceName string) *TracingProvider {
	if serviceName == "" {
		serviceName = DefaultServiceName
	}
	if tp == nil {
		np := noop.NewTracerProvider()
		return &TracingProvider{provider: np, tracer: np.Tracer(serviceName)}
	}
	return &TracingProvider{
		provider: tp,
		sdk:      tp,
		tracer:   tp.Tracer(serviceName),
	}
}

func newOTLPHTTPExporter(ctx context.Context, cfg TracingConfig) (sdktrace.SpanExporter, error) {
	opts := []otlptracehttp.Option{
		otlptracehttp.WithTimeout(3 * time.Second),
		otlptracehttp.WithRetry(otlptracehttp.RetryConfig{Enabled: false}),
	}
	ep := strings.TrimSpace(cfg.Endpoint)
	if ep != "" {
		if strings.Contains(ep, "://") {
			u, err := url.Parse(ep)
			if err != nil {
				return nil, fmt.Errorf("parse OTLP endpoint %q: %w", ep, err)
			}
			opts = append(opts, otlptracehttp.WithEndpointURL(ep))
			if u.Scheme == "http" || cfg.Insecure {
				opts = append(opts, otlptracehttp.WithInsecure())
			}
		} else {
			opts = append(opts, otlptracehttp.WithEndpoint(ep))
			if cfg.Insecure {
				opts = append(opts, otlptracehttp.WithInsecure())
			}
		}
	} else if cfg.Insecure {
		opts = append(opts, otlptracehttp.WithInsecure())
	}
	return otlptracehttp.New(ctx, opts...)
}

// Tracer returns the underlying OpenTelemetry tracer.
func (t *TracingProvider) Tracer() trace.Tracer {
	if t == nil || t.tracer == nil {
		return noop.NewTracerProvider().Tracer(DefaultServiceName)
	}
	return t.tracer
}

// StartSpan starts a span using this provider, returning ctx unchanged and a
// non-recording span if t is nil.
func (t *TracingProvider) StartSpan(ctx context.Context, name string, opts ...trace.SpanStartOption) (context.Context, trace.Span) {
	if t == nil || t.tracer == nil {
		return ctx, trace.SpanFromContext(ctx)
	}
	return t.tracer.Start(ctx, name, opts...)
}

// RecordError records err on span and marks span status as Error when err != nil.
func RecordError(span trace.Span, err error) {
	if span == nil || err == nil {
		return
	}
	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
}

// Shutdown flushes pending spans and releases any open exporter resources.
func (t *TracingProvider) Shutdown(ctx context.Context) error {
	if t == nil {
		return nil
	}
	var errs []error
	if t.sdk != nil {
		if err := t.sdk.Shutdown(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	if t.closer != nil {
		if err := t.closer.Close(); err != nil {
			errs = append(errs, err)
		}
		t.closer = nil
	}
	return errors.Join(errs...)
}
