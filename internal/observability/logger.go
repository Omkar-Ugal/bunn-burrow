package observability

import (
	"context"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/sirupsen/logrus"
	"go.opentelemetry.io/otel/trace"
)

// NewLogger constructs a structured *slog.Logger writing to w (defaulting to
// os.Stderr). When a valid OpenTelemetry span is present in a log call's
// context, trace_id and span_id attributes are added automatically.
func NewLogger(cfg LoggingConfig, w io.Writer) (*slog.Logger, error) {
	level, err := ParseLogLevel(cfg.Level)
	if err != nil {
		return nil, err
	}
	if err := ValidateLogFormat(cfg.Format); err != nil {
		return nil, err
	}
	if w == nil {
		w = os.Stderr
	}

	opts := &slog.HandlerOptions{Level: level}
	var base slog.Handler
	switch strings.ToLower(strings.TrimSpace(cfg.Format)) {
	case "json":
		base = slog.NewJSONHandler(w, opts)
	default:
		base = slog.NewTextHandler(w, opts)
	}

	return slog.New(&traceContextHandler{next: base}), nil
}

// NopLogger returns a logger that discards all records.
func NopLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError + 100}))
}

// traceContextHandler enriches log records with trace_id and span_id whenever
// the context carries a valid span context.
type traceContextHandler struct {
	next slog.Handler
}

func (h *traceContextHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *traceContextHandler) Handle(ctx context.Context, r slog.Record) error {
	if ctx != nil {
		if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
			r = r.Clone()
			r.AddAttrs(
				slog.String("trace_id", sc.TraceID().String()),
				slog.String("span_id", sc.SpanID().String()),
			)
		}
	}
	return h.next.Handle(ctx, r)
}

func (h *traceContextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &traceContextHandler{next: h.next.WithAttrs(attrs)}
}

func (h *traceContextHandler) WithGroup(name string) slog.Handler {
	return &traceContextHandler{next: h.next.WithGroup(name)}
}

// NewLogrusBridge returns a *logrus.Entry (for dependencies such as
// firecracker-go-sdk that require logrus) whose log entries are forwarded to
// the provided *slog.Logger without writing duplicate output directly.
func NewLogrusBridge(logger *slog.Logger, levelStr string) *logrus.Entry {
	l := logrus.New()
	l.SetOutput(io.Discard)
	l.SetLevel(slogLevelToLogrus(levelStr))
	if logger != nil {
		l.AddHook(&logrusToSlogHook{logger: logger})
	}
	return logrus.NewEntry(l)
}

type logrusToSlogHook struct {
	logger *slog.Logger
}

func (h *logrusToSlogHook) Levels() []logrus.Level {
	return logrus.AllLevels
}

func (h *logrusToSlogHook) Fire(entry *logrus.Entry) error {
	if h.logger == nil || entry == nil {
		return nil
	}
	lvl := logrusLevelToSlog(entry.Level)
	ctx := entry.Context
	if ctx == nil {
		ctx = context.Background()
	}
	if !h.logger.Enabled(ctx, lvl) {
		return nil
	}
	attrs := make([]slog.Attr, 0, len(entry.Data))
	for k, v := range entry.Data {
		attrs = append(attrs, slog.Any(k, v))
	}
	h.logger.LogAttrs(ctx, lvl, entry.Message, attrs...)
	return nil
}

// NewSlogFromLogrus adapts an existing *logrus.Entry to an *slog.Logger so
// legacy callers passing a custom logrus entry still receive structured logs.
func NewSlogFromLogrus(entry *logrus.Entry) *slog.Logger {
	if entry == nil {
		l, _ := NewLogger(LoggingConfig{}, os.Stderr)
		return l
	}
	return slog.New(&logrusSlogHandler{entry: entry})
}

type logrusSlogHandler struct {
	entry *logrus.Entry
	attrs []slog.Attr
	group string
}

func (h *logrusSlogHandler) Enabled(_ context.Context, level slog.Level) bool {
	if h.entry == nil || h.entry.Logger == nil {
		return false
	}
	return h.entry.Logger.IsLevelEnabled(slogLevelToLogrusLevel(level))
}

func (h *logrusSlogHandler) Handle(_ context.Context, r slog.Record) error {
	fields := logrus.Fields{}
	for _, a := range h.attrs {
		addAttrToFields(fields, h.group, a)
	}
	r.Attrs(func(a slog.Attr) bool {
		addAttrToFields(fields, h.group, a)
		return true
	})
	e := h.entry.WithFields(fields)
	switch {
	case r.Level >= slog.LevelError:
		e.Error(r.Message)
	case r.Level >= slog.LevelWarn:
		e.Warn(r.Message)
	case r.Level >= slog.LevelInfo:
		e.Info(r.Message)
	default:
		e.Debug(r.Message)
	}
	return nil
}

func (h *logrusSlogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	merged := make([]slog.Attr, len(h.attrs)+len(attrs))
	copy(merged, h.attrs)
	copy(merged[len(h.attrs):], attrs)
	return &logrusSlogHandler{entry: h.entry, attrs: merged, group: h.group}
}

func (h *logrusSlogHandler) WithGroup(name string) slog.Handler {
	grp := name
	if h.group != "" && name != "" {
		grp = h.group + "." + name
	}
	return &logrusSlogHandler{entry: h.entry, attrs: h.attrs, group: grp}
}

func addAttrToFields(fields logrus.Fields, group string, a slog.Attr) {
	a.Value = a.Value.Resolve()
	if a.Equal(slog.Attr{}) {
		return
	}
	key := a.Key
	if group != "" {
		key = group + "." + key
	}
	if a.Value.Kind() == slog.KindGroup {
		for _, sub := range a.Value.Group() {
			addAttrToFields(fields, key, sub)
		}
		return
	}
	fields[key] = a.Value.Any()
}

func slogLevelToLogrus(level string) logrus.Level {
	lvl, err := ParseLogLevel(level)
	if err != nil {
		return logrus.InfoLevel
	}
	return slogLevelToLogrusLevel(lvl)
}

func slogLevelToLogrusLevel(level slog.Level) logrus.Level {
	switch {
	case level <= slog.LevelDebug:
		return logrus.DebugLevel
	case level < slog.LevelWarn:
		return logrus.InfoLevel
	case level < slog.LevelError:
		return logrus.WarnLevel
	default:
		return logrus.ErrorLevel
	}
}

func logrusLevelToSlog(level logrus.Level) slog.Level {
	switch level {
	case logrus.TraceLevel, logrus.DebugLevel:
		return slog.LevelDebug
	case logrus.InfoLevel:
		return slog.LevelInfo
	case logrus.WarnLevel:
		return slog.LevelWarn
	default:
		return slog.LevelError
	}
}

// StorageLogger adapts *slog.Logger to the internal/storage.Logger interface
// without importing internal/storage (preventing import cycles).
type StorageLogger struct {
	Logger *slog.Logger
}

func (s StorageLogger) Info(msg string, fields map[string]any) {
	if s.Logger != nil {
		s.Logger.Info(msg, mapToSlogArgs(fields)...)
	}
}

func (s StorageLogger) Warn(msg string, fields map[string]any) {
	if s.Logger != nil {
		s.Logger.Warn(msg, mapToSlogArgs(fields)...)
	}
}

func (s StorageLogger) Error(msg string, fields map[string]any) {
	if s.Logger != nil {
		s.Logger.Error(msg, mapToSlogArgs(fields)...)
	}
}

func mapToSlogArgs(fields map[string]any) []any {
	if len(fields) == 0 {
		return nil
	}
	args := make([]any, 0, len(fields)*2)
	for k, v := range fields {
		args = append(args, k, v)
	}
	return args
}
