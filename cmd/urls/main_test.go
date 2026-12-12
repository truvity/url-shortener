package main

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/truvity/quota"

	"github.com/truvity/url-shortener/internal/business/admission"
	"github.com/truvity/url-shortener/internal/business/urls"
	v1 "github.com/truvity/url-shortener/internal/gen/urlshortener/v1"
	"github.com/truvity/url-shortener/internal/gen/urlshortener/v1/urlshortenerv1connect"
)

// A panic reaches the caller as an ordinary error with a code, not as a
// closed stream, and the panic itself stays out of the answer.
//
// What arrived before this existed was `Stream closed with error code
// NGHTTP2_INTERNAL_ERROR`: a transport failure naming nothing, for a request
// that had already written its row.
func TestAPanicIsAnOrdinaryErrorAndNotAnAnswer(t *testing.T) {
	var logged strings.Builder
	log := slog.New(slog.NewTextHandler(&logged, nil))

	err := recoverToError(log)(context.Background(), connect.Spec{Procedure: "/x.Y/Z"}, http.Header{}, "secret detail: db password is hunter2")

	if got := connect.CodeOf(err); got != connect.CodeInternal {
		t.Errorf("code = %v, want internal", got)
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Errorf("the panic value reached the CALLER: %v", err)
	}
	// Loud where it is useful: the operator has the procedure and the
	// value, or a bug fixed by the net's existence would go unseen.
	for _, want := range []string{"handler panicked", "/x.Y/Z", "hunter2"} {
		if !strings.Contains(logged.String(), want) {
			t.Errorf("the log does not carry %q:\n%s", want, logged.String())
		}
	}
}

// The mux serves LimitsService in every mode. With quota off every call says
// so (failed_precondition), and the other services answer as they did.
func TestTheMuxServesLimitsAndSaysWhenQuotaIsOff(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	handler := urls.New(log, nil, "urls", func() (string, string) { return "v0", "abc" })
	srv := httptest.NewServer(newMux(log, handler, urls.NewLimits(log, admission.Off(), admission.ModeOff)))
	t.Cleanup(srv.Close)
	ctx := context.Background()

	limits := urlshortenerv1connect.NewLimitsServiceClient(srv.Client(), srv.URL)
	_, err := limits.GetUsage(ctx, connect.NewRequest(&v1.GetUsageRequest{Meter: admission.MeterLinksCreated}))
	if got := connect.CodeOf(err); got != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "quota is off") {
		t.Errorf("GetUsage with quota off = %v, want failed_precondition \"quota is off\"", err)
	}

	// The services that were there still are.
	meta := urlshortenerv1connect.NewMetaServiceClient(srv.Client(), srv.URL)
	res, err := meta.GetVersion(ctx, connect.NewRequest(&v1.GetVersionRequest{}))
	if err != nil || res.Msg.GetComponent() != "urls" {
		t.Errorf("GetVersion = %v, %v, want the component", res, err)
	}
}

// With quota on the same mount reaches the real admin path.
func TestTheMuxReachesTheAdminPathWhenQuotaIsOn(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	a, err := admission.New(quota.NewMemory(), quota.NewMemoryLimits(), admission.Options{Mode: admission.ModeAdmin})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	handler := urls.New(log, nil, "urls", func() (string, string) { return "v0", "abc" })
	srv := httptest.NewServer(newMux(log, handler, urls.NewLimits(log, a, admission.ModeAdmin)))
	t.Cleanup(srv.Close)

	limits := urlshortenerv1connect.NewLimitsServiceClient(srv.Client(), srv.URL)
	res, err := limits.GetUsage(context.Background(), connect.NewRequest(&v1.GetUsageRequest{Meter: admission.MeterLinksCreated}))
	if err != nil {
		t.Fatal(err)
	}
	if res.Msg.GetCeiling() != 100 || res.Msg.GetMode() != "admin" {
		t.Errorf("usage = %v, want the plan's 100 in mode admin", res.Msg)
	}
}
