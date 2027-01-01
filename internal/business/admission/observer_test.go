package admission_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/truvity/quota"

	"github.com/truvity/url-shortener/internal/business/admission"
)

// watched is an Admission in mode on, with its log and its counter to read back.
func watched(t *testing.T, counter quota.Counter) (*admission.Admission, *bytes.Buffer, func() map[string]int64) {
	t.Helper()
	var out bytes.Buffer
	reader := sdkmetric.NewManualReader()
	a, err := admission.New(counter, quota.NewMemoryLimits(), admission.Options{
		Mode:          admission.ModeOn,
		Log:           slog.New(slog.NewJSONHandler(&out, nil)),
		MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	return a, &out, func() map[string]int64 {
		var data metricdata.ResourceMetrics
		if err := reader.Collect(context.Background(), &data); err != nil {
			t.Fatal(err)
		}
		counts := map[string]int64{}
		for _, scope := range data.ScopeMetrics {
			for _, m := range scope.Metrics {
				sum, ok := m.Data.(metricdata.Sum[int64])
				if m.Name != admission.DecisionMetric || !ok {
					continue
				}
				for _, p := range sum.DataPoints {
					value := func(k string) string { v, _ := p.Attributes.Value(attribute.Key(k)); return v.AsString() }
					counts[value("call")+" "+value("outcome")+" "+value("store")] += p.Value
				}
			}
		}
		return counts
	}
}

func lines(t *testing.T, out *bytes.Buffer) []map[string]any {
	t.Helper()
	var all []map[string]any
	for _, raw := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if raw == "" {
			continue
		}
		line := map[string]any{}
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatalf("log line %q: %v", raw, err)
		}
		all = append(all, line)
	}
	return all
}

// invalidCounter is a store that refuses the call as malformed.
type invalidCounter struct{ quota.Counter }

func (invalidCounter) Add(context.Context, string, int64, int64, time.Time, string) (quota.AddResult, error) {
	return quota.AddResult{}, fmt.Errorf("%w: a bad key", quota.ErrInvalid)
}

// An outage answers the caller as before, and its cause is in the log and the
// outage in the counter. A second create in the same minute counts and does not
// log again.
func TestTheCauseOfAnOutageIsLoggedAndCounted(t *testing.T) {
	a, out, counts := watched(t, brokenCounter{quota.NewMemory()})
	for range 2 {
		d, err := a.Admit(context.Background(), operationID(t))
		if err != nil {
			t.Fatal(err)
		}
		if d.Outcome != admission.Unavailable || d.HTTPStatus != 503 {
			t.Fatalf("got %+v, want unavailable (503)", d)
		}
	}

	got := lines(t, out)
	if len(got) != 1 {
		t.Fatalf("log lines = %v, want one", got)
	}
	for k, want := range map[string]any{
		"level": "WARN", "msg": "quota: a store gave no answer", "call": "admit",
		"meter": admission.MeterLinksCreated, "outcome": "unavailable", "error": "the store is away",
	} {
		if got[0][k] != want {
			t.Errorf("%s = %v, want %v", k, got[0][k], want)
		}
	}
	if n := counts()["admit unavailable unavailable"]; n != 2 {
		t.Errorf("counter = %v, want 2 unavailable", counts())
	}
}

// A store that refuses a call as malformed is a bug: it is logged as an error,
// and the caller's answer is the same error as before, without the log's words
// being added to it.
func TestAMalformedCallIsLoggedAsAnError(t *testing.T) {
	a, out, counts := watched(t, invalidCounter{quota.NewMemory()})
	if _, err := a.Admit(context.Background(), operationID(t)); err == nil {
		t.Fatal("got no error")
	}
	got := lines(t, out)
	if len(got) != 1 || got[0]["level"] != "ERROR" || got[0]["outcome"] != "error" {
		t.Fatalf("log lines = %v, want one error line", got)
	}
	if cause, _ := got[0]["error"].(string); !strings.Contains(cause, "a bad key") {
		t.Errorf("error = %q, want the cause", cause)
	}
	if n := counts()["admit error invalid"]; n != 1 {
		t.Errorf("counter = %v, want 1 invalid", counts())
	}
}

// An ordinary create, admitted or refused, writes no line: it is only counted.
func TestAnOrdinaryDecisionIsCountedAndNotLogged(t *testing.T) {
	a, out, counts := watched(t, quota.NewMemory())
	for range 101 {
		if _, err := a.Admit(context.Background(), operationID(t)); err != nil {
			t.Fatal(err)
		}
	}
	if out.Len() != 0 {
		t.Errorf("log = %s, want nothing", out)
	}
	got := counts()
	if got["admit admitted answered"] != 100 || got["admit exhausted answered"] != 1 {
		t.Errorf("counter = %v, want 100 admitted and 1 exhausted", got)
	}
}
