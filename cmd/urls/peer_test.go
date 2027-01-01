package main

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/truvity/policy/transport"

	"github.com/truvity/url-shortener/internal/audit"
	"github.com/truvity/url-shortener/internal/business/admission"
	"github.com/truvity/url-shortener/internal/business/urls"
	"github.com/truvity/url-shortener/internal/config"
	v1 "github.com/truvity/url-shortener/internal/gen/urlshortener/v1"
	"github.com/truvity/url-shortener/internal/gen/urlshortener/v1/urlshortenerv1connect"
	"github.com/truvity/url-shortener/internal/workloadtoken"
	"github.com/truvity/url-shortener/internal/workloadtoken/workloadtokentest"
)

const (
	issuerURL = "https://issuer.example.com"
	audience  = "url-shortener-peer"
)

func subject(account string) string { return "system:serviceaccount:" + ns + ":" + account }

// release is `urls` without a certificate, built the way run builds it: the
// guard, the audit caller and the mux, on plain HTTP listeners.
type release struct {
	t      *testing.T
	issuer *workloadtokentest.Issuer
	guard  *workloadtoken.Guard
	mux    http.Handler
	// caller is who the last call that reached the mux was recorded as.
	caller string
	// exempt says whether the link quota leaves that call uncounted.
	exempt bool
}

func newRelease(t *testing.T) *release {
	t.Helper()
	caller := func(account string) config.WorkloadTokenCaller {
		return config.WorkloadTokenCaller{Issuer: issuerURL, Subject: subject(account)}
	}
	r := &release{t: t, issuer: workloadtokentest.NewIssuer(t, issuerURL, "ES256")}
	keys := workloadtokentest.NewKeys(t, r.issuer)
	cfg := config.Urls{
		WorkloadToken: config.WorkloadToken{
			Mode:        config.WorkloadTokenToken,
			PeerAddress: ":8444",
			Audience:    audience,
			OwnSubject:  subject("shop-urls"),
			Issuers:     []config.WorkloadTokenIssuer{{Issuer: issuerURL, JWKSURL: keys.URL, Algorithms: []string{"ES256"}}},
			Callers:     []config.WorkloadTokenCaller{caller("shop-web"), caller("shop-stat"), caller("shop-prober")},
		},
		Limits: config.Limits{Callers: []config.WorkloadTokenCaller{caller("shop-web")}},
	}
	prober := caller("shop-prober")
	cfg.Audit.ProberCaller = &prober
	cfg.Quota.ProberCaller = &prober
	if err := cfg.WorkloadToken.Validate(transport.Off); err != nil {
		t.Fatal(err)
	}

	log := slog.New(slog.DiscardHandler)
	verifier, err := workloadtoken.NewVerifierWith(context.Background(), cfg.WorkloadToken, keys.Trust)
	if err != nil {
		t.Fatal(err)
	}
	if r.guard, err = workloadtoken.SetupWith(context.Background(), log, cfg.WorkloadToken, verifier, component); err != nil {
		t.Fatal(err)
	}
	inner := newMux(log, urls.New(log, nil, component, func() (string, string) { return "v0", "abc" }),
		urls.NewLimits(log, admission.Off(), admission.ModeOff), accessOf(cfg))
	r.mux = callerMiddleware(cfg, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.caller = audit.CallerFrom(req.Context())
		r.exempt = audit.FromProber(req.Context())
		inner.ServeHTTP(w, req)
	}))
	return r
}

func (r *release) serve(h http.Handler) string {
	r.t.Helper()
	srv := httptest.NewServer(h)
	r.t.Cleanup(srv.Close)
	return srv.URL
}

// as is the client of an account, the way the prober builds its own: the token
// comes from a file and goes to the one address it was told.
func (r *release) as(account, address string) *http.Client {
	r.t.Helper()
	now := time.Now()
	file := filepath.Join(r.t.TempDir(), "token")
	token := r.issuer.Token(r.t, workloadtokentest.Claims{
		Issuer: issuerURL, Subject: subject(account), Audience: []string{audience}, IssuedAt: now, Expiry: now.Add(5 * time.Minute),
	})
	if err := os.WriteFile(file, []byte(token), 0o600); err != nil {
		r.t.Fatal(err)
	}
	rt, err := workloadtoken.PlainTransport(nil, file, address)
	if err != nil {
		r.t.Fatal(err)
	}
	return &http.Client{Transport: rt}
}

func version(c *http.Client, url string) error {
	_, err := urlshortenerv1connect.NewMetaServiceClient(c, url).GetVersion(context.Background(), connect.NewRequest(&v1.GetVersionRequest{}))
	return err
}

func usage(c *http.Client, url string) error {
	_, err := urlshortenerv1connect.NewLimitsServiceClient(c, url).GetUsage(context.Background(),
		connect.NewRequest(&v1.GetUsageRequest{Meter: admission.MeterLinksCreated}))
	return err
}

// No certificate anywhere: the release's own callers are served, by both
// listeners, LimitsService answers the web alone, and the prober is recorded as
// the prober, which is what keeps its links from being metered.
func TestAReleaseWithoutCertificatesServesItsOwnCallers(t *testing.T) {
	r := newRelease(t)
	for name, url := range map[string]string{
		"the peer listener":     r.serve(r.guard.TokenMiddleware(r.mux)),
		"the ordinary listener": r.serve(apiHandler(r.guard, transport.Off, r.mux)),
	} {
		for account, recorded := range map[string]string{"shop-web": "shop-web", "shop-stat": "shop-stat", "shop-prober": audit.CallerProber} {
			r.caller = ""
			c := r.as(account, url)
			if err := version(c, url); err != nil {
				t.Errorf("%s: %s = %v, want it served", name, account, err)
			}
			if r.caller != recorded {
				t.Errorf("%s: %s was recorded as %q, want %q", name, account, r.caller, recorded)
			}
			if r.exempt != (account == "shop-prober") {
				t.Errorf("%s: %s left uncounted = %v", name, account, r.exempt)
			}
			// Quota is off, so an admitted caller hears failed_precondition.
			want := connect.CodePermissionDenied
			if account == "shop-web" {
				want = connect.CodeFailedPrecondition
			}
			if got := connect.CodeOf(usage(c, url)); got != want {
				t.Errorf("%s: LimitsService to %s = %v, want %v", name, account, got, want)
			}
		}

		r.caller = ""
		if got := connect.CodeOf(version(http.DefaultClient, url)); got != connect.CodeUnauthenticated {
			t.Errorf("%s: no token = %v, want unauthenticated", name, got)
		}
		if got := connect.CodeOf(version(r.as("shop-other", url), url)); got != connect.CodePermissionDenied {
			t.Errorf("%s: an account outside the list = %v, want permission_denied", name, got)
		}
		if r.caller != "" {
			t.Errorf("%s: a refused call reached the services as %q", name, r.caller)
		}
	}
}

// While there is a certificate, the ordinary cleartext listener is what it was:
// open, with no caller, and closed to LimitsService. So is a release with no
// workload tokens at all.
func TestTheCleartextListenerIsUntouchedWhileThereIsATransport(t *testing.T) {
	r := newRelease(t)
	for name, h := range map[string]http.Handler{
		"permissive":          apiHandler(r.guard, transport.Permissive, r.mux),
		"off, without a mode": apiHandler(nil, transport.Off, r.mux),
	} {
		url := r.serve(h)
		if err := version(http.DefaultClient, url); err != nil {
			t.Errorf("%s: %v, want it served", name, err)
		}
		if r.caller != audit.CallerUnknown {
			t.Errorf("%s: recorded as %q, want unknown", name, r.caller)
		}
		// A token is not read there, so it opens nothing either.
		if got := connect.CodeOf(usage(r.as("shop-web", url), url)); got != connect.CodePermissionDenied {
			t.Errorf("%s: LimitsService = %v, want permission_denied", name, got)
		}
	}
}
