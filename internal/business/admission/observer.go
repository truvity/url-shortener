package admission

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/truvity/quota"
)

// DecisionMetric is the counter of what the quota block came to. A
// Prometheus-compatible store sees it as url_shortener_admission_decisions_total.
const DecisionMetric = "url_shortener.admission.decisions"

// logEvery is how often one kind of failure is logged. An outage gives one
// event for each create; the counter has every one of them.
const logEvery = time.Minute

// The values of the `store` attribute of [DecisionMetric].
const (
	storeAnswered    = "answered"
	storeUnavailable = "unavailable"
	// storeInvalid is a call the store refused as malformed: a bug, not an outage.
	storeInvalid = "invalid"
)

// outcomeError is the `outcome` of a call that the caller got an error for.
const outcomeError = "error"

type logKey struct {
	call    quota.Call
	outcome string
	store   string
}

// observer is told of every decision of Admit, and of every call for which a
// store gave no answer (quota.WithObserver). It is the one place where the
// cause of an outage is seen. The cause is for the log and never for a caller.
//
// It is called in the goroutine of the call, by several goroutines at once.
type observer struct {
	log       *slog.Logger
	decisions metric.Int64Counter

	mu sync.Mutex
	// last is when each kind of failure was logged. Its keys are made of
	// fixed sets of values, so it stays small.
	last map[logKey]time.Time
}

func newObserver(log *slog.Logger, provider metric.MeterProvider) (*observer, error) {
	if log == nil {
		log = slog.Default()
	}
	if provider == nil {
		provider = otel.GetMeterProvider()
	}
	decisions, err := provider.Meter("github.com/truvity/url-shortener").Int64Counter(DecisionMetric,
		metric.WithUnit("{decision}"),
		metric.WithDescription("Decisions of the quota block, and calls of it for which a store gave no answer, by call, outcome and store."))
	if err != nil {
		return nil, fmt.Errorf("admission counter: %w", err)
	}
	return &observer{log: log, decisions: decisions, last: map[logKey]time.Time{}}, nil
}

func (o *observer) observe(ctx context.Context, e quota.Event) {
	k := logKey{call: e.Call, outcome: string(e.Outcome), store: storeAnswered}
	if k.outcome == "" {
		k.outcome = outcomeError
	}
	switch {
	case errors.Is(e.Err, quota.ErrInvalid):
		k.store = storeInvalid
	case e.Err != nil:
		k.store = storeUnavailable
	}
	o.decisions.Add(ctx, 1, metric.WithAttributes(
		attribute.String("url_shortener.component", "urls"),
		attribute.String("call", string(k.call)),
		attribute.String("outcome", k.outcome),
		attribute.String("store", k.store)))

	if e.Err == nil || !o.due(k) {
		return
	}
	attrs := []slog.Attr{
		slog.String("call", string(k.call)), slog.String("meter", e.Meter),
		slog.String("outcome", k.outcome), slog.String("error", e.Err.Error()),
	}
	if k.store == storeInvalid {
		o.log.LogAttrs(ctx, slog.LevelError, "quota: a store refused a call as malformed", attrs...)
		return
	}
	o.log.LogAttrs(ctx, slog.LevelWarn, "quota: a store gave no answer", attrs...)
}

// due reports whether a failure of this kind is to be logged now.
func (o *observer) due(k logKey) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	now := time.Now()
	if at, seen := o.last[k]; seen && now.Sub(at) < logEvery {
		return false
	}
	o.last[k] = now
	return true
}
