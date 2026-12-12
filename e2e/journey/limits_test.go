package journey_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/truvity/url-shortener/e2e/journey"
	"github.com/truvity/url-shortener/internal/business/admission"
)

// The journey's meter is the service's: a copy of a name that drifted would
// ask the front end about a meter it refuses.
func TestTheMeterIsTheServices(t *testing.T) {
	if journey.MeterLinksCreated != admission.MeterLinksCreated {
		t.Errorf("journey meter %q, service meter %q", journey.MeterLinksCreated, admission.MeterLinksCreated)
	}
}

// The three calls ask the admin endpoint with the right method, query and
// body, and set NO route marker: the gateway's admin rule is the only thing
// that may.
func TestTheLimitCallsAreTheEndpointsAndSetNoMarker(t *testing.T) {
	var seen []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen = append(seen, r.Method+" "+r.URL.RequestURI()+" "+string(body))

		if got := r.Header.Get("x-urlshortener-route"); got != "" {
			t.Errorf("%s carried the route marker %q", r.Method, got)
		}

		switch r.Method {
		case http.MethodGet:
			_, _ = io.WriteString(w, `{"meter":"m","used":3,"ceiling":4,"source":"stored","limit":{"ceiling":4}}`)
		case http.MethodPut:
			if r.Header.Get("Content-Type") != "application/json" {
				t.Errorf("PUT content type %q", r.Header.Get("Content-Type"))
			}

			_, _ = io.WriteString(w, `{"limit":{"ceiling":4}}`)
		case http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()

	ctx := t.Context()

	got, err := journey.GetLimitViaWeb(ctx, srv.Client(), srv.URL, "m")
	if err != nil || got.Used != 3 || got.Ceiling != 4 || got.Source != "stored" || got.Stored == nil || got.Stored.Ceiling != 4 {
		t.Fatalf("get: %+v %v", got, err)
	}

	if err := journey.SetLimitViaWeb(ctx, srv.Client(), srv.URL, "m", 4); err != nil {
		t.Fatalf("set: %v", err)
	}

	if err := journey.DeleteLimitViaWeb(ctx, srv.Client(), srv.URL, "m"); err != nil {
		t.Fatalf("delete: %v", err)
	}

	want := []string{
		"GET /api/admin/quota?meter=m ",
		`PUT /api/admin/quota {"ceiling":4,"meter":"m"}`,
		"DELETE /api/admin/quota?meter=m ",
	}

	if len(seen) != len(want) {
		t.Fatalf("calls %q, want %q", seen, want)
	}

	for i := range want {
		if seen[i] != want[i] {
			t.Errorf("call %d = %q, want %q", i, seen[i], want[i])
		}
	}
}

// A refusal keeps its status and Retry-After for the caller that asks, and
// reads as before for the one that does not.
func TestARefusedCreateKeepsItsStatusAndRetryAfter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "Fri, 01 Jan 2027 00:00:00 GMT")
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = io.WriteString(w, `{"error":"over the limit"}`)
	}))
	defer srv.Close()

	_, err := journey.CreateViaWeb(t.Context(), srv.Client(), srv.URL, "https://example.com/x")

	se, ok := journey.IsStatus(err, http.StatusPaymentRequired)
	if !ok || se.RetryAfter != "Fri, 01 Jan 2027 00:00:00 GMT" || se.Want != http.StatusCreated {
		t.Fatalf("%+v %v", se, err)
	}

	if want := `the front end answered 402 to a create, wanted 201: {"error":"over the limit"}`; err.Error() != want {
		t.Errorf("message %q, want %q", err, want)
	}

	if _, ok := journey.IsStatus(err, http.StatusForbidden); ok {
		t.Error("another status matched")
	}
}

func TestARefusedLimitCallIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()

	ctx := t.Context()

	if _, err := journey.GetLimitViaWeb(ctx, srv.Client(), srv.URL, "m"); err == nil {
		t.Error("get: a 403 was not an error")
	}

	if err := journey.SetLimitViaWeb(ctx, srv.Client(), srv.URL, "m", 1); err == nil {
		t.Error("set: a 403 was not an error")
	}

	if err := journey.DeleteLimitViaWeb(ctx, srv.Client(), srv.URL, "m"); err == nil {
		t.Error("delete: a 403 was not an error")
	}
}
