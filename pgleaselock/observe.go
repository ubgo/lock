package pgleaselock

import (
	"context"
	"log/slog"
	"time"

	"github.com/ubgo/lock"
)

// MetricsRecorder is an alias for [lock.MetricsRecorder].
type MetricsRecorder = lock.MetricsRecorder

// SpanStarter is an alias for [lock.SpanStarter].
type SpanStarter = lock.SpanStarter

// TraceIDExtractor is an alias for [lock.TraceIDExtractor].
type TraceIDExtractor = lock.TraceIDExtractor

// Outcome* — re-exported aliases of the root constants.
const (
	OutcomeAcquired  = lock.OutcomeAcquired
	OutcomeErrLocked = lock.OutcomeErrLocked
	OutcomeError     = lock.OutcomeError
)

// observeOptions carries every observability hook configured.
type observeOptions struct {
	metrics MetricsRecorder
	span    SpanStarter
	logger  *slog.Logger
	traceID TraceIDExtractor
}

// WithMetrics installs a [MetricsRecorder].
func WithMetrics(r MetricsRecorder) Option {
	return func(c *config) { c.observe.metrics = r }
}

// WithSpanStarter installs a [SpanStarter] for tracing.
func WithSpanStarter(s SpanStarter) Option {
	return func(c *config) { c.observe.span = s }
}

// WithLogger installs an slog.Logger for Acquire / Release / renew
// events.
func WithLogger(l *slog.Logger) Option {
	return func(c *config) { c.observe.logger = l }
}

// WithTraceIDExtractor installs a function that pulls a TraceID out
// of the acquire context. A non-empty ID is appended to the owner
// column ("<owner>|trace:<id>") so operators reading the table see
// the trace that took each lease.
func WithTraceIDExtractor(ext TraceIDExtractor) Option {
	return func(c *config) { c.observe.traceID = ext }
}

func (o observeOptions) startSpan(ctx context.Context, op string) (context.Context, func(error)) {
	if o.span == nil {
		return ctx, func(error) {}
	}
	return o.span(ctx, op)
}

func (o observeOptions) recordAcquire(name, outcome string, duration time.Duration, traceID string, err error) {
	if o.metrics != nil {
		o.metrics.AcquireAttempt(name, outcome, duration)
	}
	if o.logger != nil {
		attrs := []slog.Attr{
			slog.String("name", name),
			slog.String("outcome", outcome),
			slog.Duration("duration", duration),
			slog.Any("error", err),
		}
		if traceID != "" {
			attrs = append(attrs, slog.String("trace_id", traceID))
		}
		o.logger.LogAttrs(context.Background(), slog.LevelInfo, "pgleaselock acquire", attrs...)
	}
}

func (o observeOptions) recordActive(name string, delta int) {
	if o.metrics != nil {
		o.metrics.ActiveLocksDelta(name, delta)
	}
}

func (o observeOptions) recordHold(name string, duration time.Duration) {
	if o.metrics != nil {
		o.metrics.HoldDuration(name, duration)
	}
	if o.logger != nil {
		o.logger.LogAttrs(context.Background(), slog.LevelInfo, "pgleaselock release",
			slog.String("name", name),
			slog.Duration("hold", duration),
		)
	}
}

func (o observeOptions) logRenewError(name string, err error) {
	if o.logger != nil {
		o.logger.LogAttrs(context.Background(), slog.LevelWarn, "pgleaselock renew",
			slog.String("name", name),
			slog.Any("error", err),
		)
	}
}

func (o observeOptions) extractTraceID(ctx context.Context) string {
	if o.traceID == nil {
		return ""
	}
	return o.traceID(ctx)
}

// outcomeFor maps an Acquire error into the stable Outcome string.
func outcomeFor(err error) string {
	switch {
	case err == nil:
		return OutcomeAcquired
	case isLocked(err):
		return OutcomeErrLocked
	default:
		return OutcomeError
	}
}
