package main

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/truvity/quota"

	"github.com/truvity/url-shortener/internal/business/admission"
	"github.com/truvity/url-shortener/internal/business/urls"
	v1 "github.com/truvity/url-shortener/internal/gen/urlshortener/v1"
	"github.com/truvity/url-shortener/internal/gen/urlshortener/v1/urlshortenerv1connect"
	"github.com/truvity/url-shortener/internal/peerauth"
	"github.com/truvity/url-shortener/internal/peerauth/peerauthtest"
)

// The accounts of a release named "shop": the ones `tls.peers` admits to the
// listener, and the one of them that `limits.peers` admits to LimitsService.
const ns = "shop"

var access = limitsAccess{
	trustDomain: peerauthtest.TrustDomain,
	peers:       []peerauth.Peer{{Namespace: ns, ServiceAccount: "shop-web"}},
}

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

// The mux serves LimitsService in every mode, to the web. With quota off every
// admitted call says so (failed_precondition), and the other services answer as
// they did.
func TestTheMuxServesLimitsAndSaysWhenQuotaIsOff(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	handler := urls.New(log, nil, "urls", func() (string, string) { return "v0", "abc" })
	ca := peerauthtest.New(t)
	srv := ca.Server(newMux(log, handler, urls.NewLimits(log, admission.Off(), admission.ModeOff), access))
	ctx := context.Background()

	limits := urlshortenerv1connect.NewLimitsServiceClient(ca.Client(ca.Identity(ns, "shop-web")), srv.URL)
	_, err := limits.GetUsage(ctx, connect.NewRequest(&v1.GetUsageRequest{Meter: admission.MeterLinksCreated}))
	if got := connect.CodeOf(err); got != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "quota is off") {
		t.Errorf("GetUsage with quota off = %v, want failed_precondition \"quota is off\"", err)
	}

	// The services that were there still are.
	meta := urlshortenerv1connect.NewMetaServiceClient(ca.Client(ca.Identity(ns, "shop-web")), srv.URL)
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
	ca := peerauthtest.New(t)
	srv := ca.Server(newMux(log, handler, urls.NewLimits(log, a, admission.ModeAdmin), access))

	limits := urlshortenerv1connect.NewLimitsServiceClient(ca.Client(ca.Identity(ns, "shop-web")), srv.URL)
	res, err := limits.GetUsage(context.Background(), connect.NewRequest(&v1.GetUsageRequest{Meter: admission.MeterLinksCreated}))
	if err != nil {
		t.Fatal(err)
	}
	if res.Msg.GetCeiling() != 100 || res.Msg.GetMode() != "admin" {
		t.Errorf("usage = %v, want the plan's 100 in mode admin", res.Msg)
	}
}

// Only the web may call LimitsService. The stat component and the prober pass
// the listener's own check (their certificates are verified and they are in
// `tls.peers`) and are still refused, on every method, and a refused SetLimit
// changes nothing.
func TestOnlyTheWebMayCallLimitsAndTheOtherServicesAreUnchanged(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	a, err := admission.New(quota.NewMemory(), quota.NewMemoryLimits(), admission.Options{Mode: admission.ModeOn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	handler := urls.New(log, nil, "urls", func() (string, string) { return "v0", "abc" })
	ca := peerauthtest.New(t)
	srv := ca.Server(newMux(log, handler, urls.NewLimits(log, a, admission.ModeOn), access))
	ctx := context.Background()
	meter := admission.MeterLinksCreated
	limitsAs := func(sa string) urlshortenerv1connect.LimitsServiceClient {
		return urlshortenerv1connect.NewLimitsServiceClient(ca.Client(ca.Identity(ns, sa)), srv.URL)
	}

	for _, sa := range []string{"shop-stat", "shop-prober"} {
		l := limitsAs(sa)
		calls := map[string]error{}
		_, calls["GetLimit"] = l.GetLimit(ctx, connect.NewRequest(&v1.GetLimitRequest{Meter: meter}))
		_, calls["SetLimit"] = l.SetLimit(ctx, connect.NewRequest(&v1.SetLimitRequest{Meter: meter, Ceiling: 1000000}))
		_, calls["DeleteLimit"] = l.DeleteLimit(ctx, connect.NewRequest(&v1.DeleteLimitRequest{Meter: meter}))
		_, calls["GetUsage"] = l.GetUsage(ctx, connect.NewRequest(&v1.GetUsageRequest{Meter: meter}))
		for name, err := range calls {
			if got := connect.CodeOf(err); got != connect.CodePermissionDenied {
				t.Errorf("%s %s = %v, want permission_denied", sa, name, err)
			}
		}
	}

	// Nothing was written by the refused calls, and the web is admitted.
	res, err := limitsAs("shop-web").GetUsage(ctx, connect.NewRequest(&v1.GetUsageRequest{Meter: meter}))
	if err != nil {
		t.Fatalf("web GetUsage = %v, want it admitted", err)
	}
	if res.Msg.GetCeiling() != 100 || res.Msg.GetSource() != v1.LimitSource_LIMIT_SOURCE_DEFAULT {
		t.Errorf("usage after the refused SetLimit = %v, want the plan's 100 still in force", res.Msg)
	}
	if _, err := limitsAs("shop-web").SetLimit(ctx, connect.NewRequest(&v1.SetLimitRequest{Meter: meter, Ceiling: 7})); err != nil {
		t.Errorf("web SetLimit = %v, want it admitted", err)
	}

	// UrlsService and MetaService are as open as they were: stat reaches both.
	stat := ca.Client(ca.Identity(ns, "shop-stat"))
	if _, err := urlshortenerv1connect.NewMetaServiceClient(stat, srv.URL).GetVersion(ctx, connect.NewRequest(&v1.GetVersionRequest{})); err != nil {
		t.Errorf("stat GetVersion = %v, want it admitted", err)
	}
	_, err = urlshortenerv1connect.NewUrlsServiceClient(stat, srv.URL).Get(ctx, connect.NewRequest(&v1.GetRequest{}))
	if got := connect.CodeOf(err); got == connect.CodePermissionDenied {
		t.Errorf("stat Get = %v, UrlsService must not be narrowed", err)
	}
}

// With no `limits.peers` the service admits no one: not even the web.
func TestLimitsIsClosedUntilAPeerIsGranted(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	handler := urls.New(log, nil, "urls", func() (string, string) { return "v0", "abc" })
	ca := peerauthtest.New(t)
	srv := ca.Server(newMux(log, handler, urls.NewLimits(log, admission.Off(), admission.ModeOff),
		limitsAccess{trustDomain: peerauthtest.TrustDomain}))

	l := urlshortenerv1connect.NewLimitsServiceClient(ca.Client(ca.Identity(ns, "shop-web")), srv.URL)
	_, err := l.GetUsage(context.Background(), connect.NewRequest(&v1.GetUsageRequest{Meter: admission.MeterLinksCreated}))
	if got := connect.CodeOf(err); got != connect.CodePermissionDenied {
		t.Errorf("web with no grant = %v, want permission_denied", err)
	}
}
