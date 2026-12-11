package policy

import (
	"context"
	"log/slog"
	"slices"
)

// DefaultLogFields are the attribute keys that may appear in logs with their values.
var DefaultLogFields = []string{
	"operation_id", "command", "phase", "resource", "adapter", "code", "status", "duration_ms", "size_bytes", "error",
}

type logHandler struct {
	next     slog.Handler
	allowed  []string
	redactor *Redactor
}

// NewLogHandler wraps next so that only allowed attribute keys keep their
// values. Other values, and whole groups, are replaced with Redacted. The
// message and allowed string values still pass through the redactor.
func NewLogHandler(next slog.Handler, allowed []string, r *Redactor) slog.Handler {
	return &logHandler{next: next, allowed: slices.Clone(allowed), redactor: r}
}

func (h *logHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return h.next.Enabled(ctx, l)
}

func (h *logHandler) Handle(ctx context.Context, rec slog.Record) error {
	out := slog.NewRecord(rec.Time, rec.Level, h.redactor.Redact(rec.Message), rec.PC)
	rec.Attrs(func(a slog.Attr) bool {
		out.AddAttrs(h.filter(a))
		return true
	})
	return h.next.Handle(ctx, out)
}

func (h *logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	filtered := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		filtered[i] = h.filter(a)
	}
	return &logHandler{next: h.next.WithAttrs(filtered), allowed: h.allowed, redactor: h.redactor}
}

func (h *logHandler) WithGroup(name string) slog.Handler {
	return &logHandler{next: h.next.WithGroup(name), allowed: h.allowed, redactor: h.redactor}
}

func (h *logHandler) filter(a slog.Attr) slog.Attr {
	v := a.Value.Resolve()
	if v.Kind() == slog.KindGroup || !slices.Contains(h.allowed, a.Key) {
		return slog.String(a.Key, Redacted)
	}
	if v.Kind() == slog.KindString {
		return slog.String(a.Key, h.redactor.Redact(v.String()))
	}
	if v.Kind() == slog.KindAny {
		if err, ok := v.Any().(error); ok {
			return slog.String(a.Key, h.redactor.Redact(err.Error()))
		}
		return slog.String(a.Key, Redacted)
	}
	return slog.Attr{Key: a.Key, Value: v}
}
