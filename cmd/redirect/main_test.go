package main

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/truvity/policy/transport"

	"github.com/truvity/url-shortener/internal/audit"
	"github.com/truvity/url-shortener/internal/config"
	"github.com/truvity/url-shortener/internal/workloadtoken"
	"github.com/truvity/url-shortener/internal/workloadtoken/workloadtokentest"
)

// The two applications of a release without certificates: the public one, which
// asks nothing and knows nobody, and the peers' one, which admits the prober by
// its token and records it as the prober, never metered.
func TestTheTwoListenersWithoutCertificates(t *testing.T) {
	const (
		issuerURL = "https://issuer.example.com"
		audience  = "url-shortener-peer"
		prober    = "system:serviceaccount:shop:shop-prober"
	)
	issuer := workloadtokentest.NewIssuer(t, issuerURL, "ES256")
	keys := workloadtokentest.NewKeys(t, issuer)
	who := config.WorkloadTokenCaller{Issuer: issuerURL, Subject: prober}
	cfg := config.WorkloadToken{
		Mode:        config.WorkloadTokenToken,
		PeerAddress: ":8444",
		Audience:    audience,
		OwnSubject:  "system:serviceaccount:shop:shop-redirect",
		Issuers:     []config.WorkloadTokenIssuer{{Issuer: issuerURL, JWKSURL: keys.URL, Algorithms: []string{"ES256"}}},
		Callers:     []config.WorkloadTokenCaller{who},
	}
	if err := cfg.Validate(transport.Off); err != nil {
		t.Fatal(err)
	}
	verifier, err := workloadtoken.NewVerifierWith(context.Background(), cfg, keys.Trust)
	if err != nil {
		t.Fatal(err)
	}
	guard, err := workloadtoken.SetupWith(context.Background(), slog.New(slog.DiscardHandler), cfg, verifier, "redirect")
	if err != nil {
		t.Fatal(err)
	}

	routes := func(app *fiber.App) {
		app.Get("/r/x", func(c fiber.Ctx) error { return c.SendString(audit.CallerFrom(c.Context())) })
	}
	named := audit.Prober{Caller: &who}
	public := newApp(guard.Fiber(), named, routes)
	peers := newApp(guard.TokenFiber(), named, routes)

	now := time.Now()
	token := issuer.Token(t, workloadtokentest.Claims{
		Issuer: issuerURL, Subject: prober, Audience: []string{audience}, IssuedAt: now, Expiry: now.Add(5 * time.Minute),
	})
	for name, tc := range map[string]struct {
		app    *fiber.App
		token  string
		status int
		caller string
	}{
		"public, anonymous":    {public, "", http.StatusOK, audit.CallerUnknown},
		"public, with a token": {public, token, http.StatusOK, audit.CallerUnknown},
		"peers, the prober":    {peers, token, http.StatusOK, audit.CallerProber},
		"peers, anonymous":     {peers, "", http.StatusUnauthorized, ""},
		"peers, not a token":   {peers, "x", http.StatusUnauthorized, ""},
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/r/x", http.NoBody)
			if tc.token != "" {
				req.Header.Set(workloadtoken.Header, tc.token)
			}
			res, err := tc.app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = res.Body.Close() }()
			body := make([]byte, 64)
			n, _ := res.Body.Read(body)
			if res.StatusCode != tc.status || (tc.caller != "" && string(body[:n]) != tc.caller) {
				t.Errorf("%d %q, want %d %q", res.StatusCode, body[:n], tc.status, tc.caller)
			}
		})
	}
}
