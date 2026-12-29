package workloadtoken_test

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"atoom.id/socket/jwks"
	"github.com/gofiber/fiber/v3"
	"github.com/truvity/policy/transport"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/truvity/url-shortener/internal/config"
	"github.com/truvity/url-shortener/internal/peerauth/peerauthtest"
	"github.com/truvity/url-shortener/internal/workloadtoken"
	"github.com/truvity/url-shortener/internal/workloadtoken/workloadtokentest"
)

const (
	issuerURL = "https://issuer.example.com"
	audience  = "url-shortener-peer"
	ns        = "shop"
	web       = "system:serviceaccount:shop:shop-web"
	own       = "system:serviceaccount:shop:shop-urls"
	other     = "system:serviceaccount:shop:shop-other"
)

type syncBuf struct {
	mu sync.Mutex
	sb strings.Builder
}

func (b *syncBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.sb.Write(p)
}

func (b *syncBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.sb.String()
}

func tokenConfig(mode string) config.WorkloadToken {
	return config.WorkloadToken{
		Mode:       mode,
		Audience:   audience,
		OwnSubject: own,
		Issuers:    []config.WorkloadTokenIssuer{{Issuer: issuerURL, Algorithms: []string{"ES256"}}},
		Callers:    []config.WorkloadTokenCaller{{Issuer: issuerURL, Subject: web}},
	}
}

// rig is a peer listener as the binaries build it: the real transport identity
// (certificate files, trust bundle, `tls.peers`), the guard's TLS adaptation
// and its middleware, in front of a handler that says "served".
type rig struct {
	t      *testing.T
	url    string
	auth   *peerauthtest.Authority
	issuer *workloadtokentest.Issuer
	keys   *workloadtokentest.Keys
	log    *syncBuf
	reader *sdkmetric.ManualReader
}

// newVerifier is the production verifier for cfg, fetching the keys of a new
// issuer (signing with alg) from a TLS endpoint of the test. It returns the
// configuration it was built from, which names that endpoint as the issuer's
// `jwksURL`.
func newVerifier(t testing.TB, cfg config.WorkloadToken, alg string) (workloadtoken.Verifier, config.WorkloadToken, *workloadtokentest.Issuer, *workloadtokentest.Keys) {
	t.Helper()
	issuer := workloadtokentest.NewIssuer(t, issuerURL, alg)
	keys := workloadtokentest.NewKeys(t, issuer)
	cfg.Issuers = slices.Clone(cfg.Issuers)
	cfg.Issuers[0].JWKSURL = keys.URL
	v, err := workloadtoken.NewVerifierWith(context.Background(), cfg, keys.Trust)
	if err != nil {
		t.Fatal(err)
	}
	return v, cfg, issuer, keys
}

func newRig(t *testing.T, cfg config.WorkloadToken) *rig {
	t.Helper()
	return newRigWith(t, cfg, serveNetHTTP)
}

// serveNetHTTP is how cmd/urls serves: a net/http server with the guard's
// middleware and the guard's TLS configuration.
func serveNetHTTP(t *testing.T, g *workloadtoken.Guard, tlsConfig *tls.Config) string {
	var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, ok := workloadtoken.CallerFrom(r.Context()); ok {
			w.Header().Set(callerHeader, c.Issuer+" "+c.Subject)
		}
		_, _ = w.Write([]byte("served"))
	})
	srv := httptest.NewUnstartedServer(g.Middleware(h))
	srv.TLS = tlsConfig
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv.URL
}

// serveFiber is how cmd/redirect serves: a Fiber application with the guard's
// handler, on a listener with the guard's TLS configuration.
func serveFiber(t *testing.T, g *workloadtoken.Guard, tlsConfig *tls.Config) string {
	app := fiber.New()
	app.Use(g.Fiber())
	app.Get("/x", func(c fiber.Ctx) error {
		if who, ok := workloadtoken.CallerFrom(c.Context()); ok {
			c.Set(callerHeader, who.Issuer+" "+who.Subject)
		}
		return c.SendString("served")
	})
	ln, err := tls.Listen("tcp", "127.0.0.1:0", tlsConfig)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = app.Listener(ln, fiber.ListenConfig{DisableStartupMessage: true}) }()
	t.Cleanup(func() { _ = app.Shutdown() })
	return "https://" + ln.Addr().String()
}

func newRigWith(t *testing.T, cfg config.WorkloadToken, serve func(*testing.T, *workloadtoken.Guard, *tls.Config) string) *rig {
	t.Helper()
	r := &rig{t: t, auth: peerauthtest.New(t), log: &syncBuf{}, reader: sdkmetric.NewManualReader()}
	verifier, cfg, issuer, keys := newVerifier(t, cfg, "ES256")
	r.issuer, r.keys = issuer, keys

	dir := t.TempDir()
	cert, key, ca := r.auth.WriteFiles(dir, ns, "shop-urls")
	id, err := transport.Load(transport.Config{
		Mode: transport.Strict, CertFile: cert, KeyFile: key, CAFile: ca, TrustDomain: peerauthtest.TrustDomain,
		Peers: []transport.Peer{{Namespace: ns, ServiceAccount: "shop-web"}},
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(r.log, nil))
	guard, err := workloadtoken.NewGuardWith(sdkmetric.NewMeterProvider(sdkmetric.WithReader(r.reader)), cfg, verifier, log, "urls")
	if err != nil {
		t.Fatal(err)
	}
	r.url = serve(t, guard, guard.ServerTLS(id.Server()))
	return r
}

func (r *rig) now() time.Time { return time.Now() }

// good is a token the configuration admits.
func (r *rig) good() workloadtokentest.Claims {
	now := r.now()
	return workloadtokentest.Claims{Issuer: issuerURL, Subject: web, Audience: []string{audience}, IssuedAt: now, Expiry: now.Add(300 * time.Second)}
}

func (r *rig) token(c workloadtokentest.Claims) string { return r.issuer.Token(r.t, c) }

// get calls the listener with a client (nil: no certificate) and a token ("": none).
func (r *rig) get(client *http.Client, token string) (int, error) {
	r.t.Helper()
	got, _, err := r.getCaller(client, token)
	return got, err
}

// callerHeader is how the test handlers say who the guard told them the caller
// was: "<issuer> <subject>", absent when it told them none.
const callerHeader = "X-Test-Caller"

// getCaller is get, and the caller the handler behind the guard saw.
func (r *rig) getCaller(client *http.Client, tokens ...string) (int, string, error) {
	r.t.Helper()
	if client == nil {
		client = r.auth.ClientWithoutCertificate()
	}
	req, _ := http.NewRequest(http.MethodGet, r.url+"/x", nil)
	for _, token := range tokens {
		if token != "" {
			req.Header.Add(workloadtoken.Header, token)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode, resp.Header.Get(callerHeader), nil
}

func (r *rig) webCert() *http.Client   { return r.auth.Client(r.auth.Identity(ns, "shop-web")) }
func (r *rig) otherCert() *http.Client { return r.auth.Client(r.auth.Identity(ns, "shop-stat")) }

// count reads the counter back: how many checks had this result and reason.
func (r *rig) count(result, reason string) int64 {
	r.t.Helper()
	return r.countOf(workloadtoken.CheckMetric, result, reason)
}

// shadow reads the shadow counter back.
func (r *rig) shadow(result, reason string) int64 {
	r.t.Helper()
	return r.countOf(workloadtoken.ShadowMetric, result, reason)
}

func (r *rig) countOf(name, result, reason string) int64 {
	r.t.Helper()
	var rm metricdata.ResourceMetrics
	if err := r.reader.Collect(context.Background(), &rm); err != nil {
		r.t.Fatal(err)
	}
	var n int64
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			sum, _ := m.Data.(metricdata.Sum[int64])
			for _, dp := range sum.DataPoints {
				res, _ := dp.Attributes.Value("result")
				rea, _ := dp.Attributes.Value("reason")
				comp, _ := dp.Attributes.Value("url_shortener.component")
				if res.AsString() == result && rea.AsString() == reason && comp.AsString() == "urls" {
					n += dp.Value
				}
			}
		}
	}
	return n
}

func wantStatus(t *testing.T, what string, got int, err error, want int) {
	t.Helper()
	if err != nil || got != want {
		t.Errorf("%s = %d, %v; want %d", what, got, err, want)
	}
}

// `dual`: a certificate the listener admits, OR a token from an allowed caller.
func TestDualAdmitsACertificateOrAToken(t *testing.T) {
	r := newRig(t, tokenConfig("dual"))
	tok := r.token(r.good())

	got, err := r.get(r.webCert(), "")
	wantStatus(t, "certificate only", got, err, 200)
	got, err = r.get(nil, tok)
	wantStatus(t, "token only", got, err, 200)
	got, err = r.get(r.webCert(), tok)
	wantStatus(t, "certificate and token", got, err, 200)
	got, err = r.get(nil, "")
	wantStatus(t, "neither", got, err, 401)

	// A certificate the listener admits is enough: a token that would be
	// refused changes nothing about the decision.
	got, err = r.get(r.webCert(), "not-a-token")
	wantStatus(t, "certificate and a bad token", got, err, 200)

	if n := r.count("accepted", workloadtoken.ViaCertificate); n != 3 {
		t.Errorf("accepted via certificate = %d, want 3", n)
	}
	if n := r.count("accepted", workloadtoken.ViaToken); n != 1 {
		t.Errorf("accepted via token = %d, want 1", n)
	}
	if n := r.count("refused", "no_token"); n != 1 {
		t.Errorf("refused no_token = %d, want 1", n)
	}
}

// A certificate that is presented is judged as it always was, at the handshake:
// one that chains to the bundle but is not in `tls.peers` is refused there, and
// a token does not rescue it.
func TestDualStillRefusesACertificateOutsideTheList(t *testing.T) {
	r := newRig(t, tokenConfig("dual"))
	if got, err := r.get(r.otherCert(), r.token(r.good())); err == nil {
		t.Errorf("a certificate outside tls.peers with a good token = %d, want a refused handshake", got)
	}
	if got, err := r.get(r.otherCert(), ""); err == nil {
		t.Errorf("a certificate outside tls.peers = %d, want a refused handshake", got)
	}
}

// `token`: only a valid token from an allowed caller; a certificate is neither
// needed nor enough.
func TestTokenModeRequiresAToken(t *testing.T) {
	r := newRig(t, tokenConfig("token"))
	tok := r.token(r.good())

	got, err := r.get(nil, tok)
	wantStatus(t, "token only", got, err, 200)
	got, err = r.get(r.webCert(), tok)
	wantStatus(t, "certificate and token", got, err, 200)
	got, err = r.get(r.webCert(), "")
	wantStatus(t, "certificate only", got, err, 401)
	got, err = r.get(r.webCert(), "not-a-token")
	wantStatus(t, "certificate and a bad token", got, err, 401)
	got, err = r.get(nil, "")
	wantStatus(t, "neither", got, err, 401)
}

// What a token has to be, in both modes that read it. Each refusal is a status
// that says nothing of why, a log line that does, and a counter.
func TestWhatARefusedTokenLooksLike(t *testing.T) {
	for _, mode := range []string{"dual", "token"} {
		t.Run(mode, func(t *testing.T) {
			r := newRig(t, tokenConfig(mode))
			good := r.good()
			mod := func(f func(*workloadtokentest.Claims)) string {
				c := good
				f(&c)
				return r.token(c)
			}
			now := r.now()
			cases := []struct {
				name   string
				token  string
				status int
				reason string
			}{
				{"wrong audience", mod(func(c *workloadtokentest.Claims) { c.Audience = []string{"someone-else"} }), 401, "audience"},
				{"our audience and another", mod(func(c *workloadtokentest.Claims) { c.Audience = []string{audience, "someone-else"} }), 401, "audience"},
				{"unknown issuer", mod(func(c *workloadtokentest.Claims) { c.Issuer = "https://other.example.com" }), 401, "issuer"},
				{"expired", mod(func(c *workloadtokentest.Claims) {
					c.IssuedAt, c.Expiry = now.Add(-2*time.Hour), now.Add(-2*time.Hour+300*time.Second)
				}), 401, "expired"},
				{"lifetime over the cap", mod(func(c *workloadtokentest.Claims) { c.Expiry = now.Add(3600 * time.Second) }), 401, "lifetime"},
				{"not yet valid", mod(func(c *workloadtokentest.Claims) {
					c.IssuedAt, c.Expiry = now.Add(time.Hour), now.Add(time.Hour+300*time.Second)
				}), 401, "not_yet_valid"},
				{"caller not allowed", mod(func(c *workloadtokentest.Claims) { c.Subject = other }), 403, "caller"},
				{"the right subject of another issuer", mod(func(c *workloadtokentest.Claims) { c.Issuer = "https://other.example.com" }), 401, "issuer"},
				{"forged signature", r.issuer.Forged(t, good), 401, "signature"},
				{"algorithm not configured", r.issuer.SignedAs(t, "ES384", good), 401, "algorithm"},
				// The verifier vouches for the token, not for who it names: a
				// token with no subject is genuine, and not an allowed caller.
				{"no subject", mod(func(c *workloadtokentest.Claims) { c.Subject = "" }), 403, "caller"},
				{"unknown kid", r.issuer.WithKid("rotated").Token(t, good), 401, "kid"},
				{"a typ the issuer is not configured for", mod(func(c *workloadtokentest.Claims) { c.Type = "dpop+jwt" }), 401, "typ"},
				{"garbage", "not-a-token", 401, "malformed"},
			}
			for _, tc := range cases {
				got, err := r.get(nil, tc.token)
				wantStatus(t, tc.name, got, err, tc.status)
				if n := r.count("refused", tc.reason); n < 1 {
					t.Errorf("%s: no refused/%s was counted", tc.name, tc.reason)
				}
			}
			logged := r.log.String()
			for _, want := range []string{"reason=audience", "reason=caller", "reason=expired", "reason=lifetime", "reason=typ", "reason=issuer",
				"subject=" + other, "issuer=" + issuerURL, "claimed_iss=https://other.example.com", "claimed_sub=" + web, "claimed_typ=dpop+jwt"} {
				if !strings.Contains(logged, want) {
					t.Errorf("the log lacks %q:\n%s", want, logged)
				}
			}
		})
	}
}

// The token is never written to the log, nor echoed to the caller.
func TestTheTokenIsNeverLoggedOrEchoed(t *testing.T) {
	r := newRig(t, tokenConfig("dual"))
	c := r.good()
	c.Subject = other
	tok := r.token(c)

	req, _ := http.NewRequest(http.MethodGet, r.url+"/x", nil)
	req.Header.Set(workloadtoken.Header, tok)
	resp, err := r.auth.ClientWithoutCertificate().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var body strings.Builder
	_, _ = fmt.Fprint(&body, resp.Status)
	for k, v := range resp.Header {
		_, _ = fmt.Fprint(&body, k, v)
	}
	buf := make([]byte, 1024)
	n, _ := resp.Body.Read(buf)
	_ = resp.Body.Close()
	body.Write(buf[:n])
	for _, leak := range []string{tok, other, issuerURL, audience} {
		if strings.Contains(body.String(), leak) {
			t.Errorf("the response echoes %q: %s", leak, body.String())
		}
	}
	parts := strings.Split(tok, ".")
	for _, piece := range []string{tok, parts[1], parts[2]} {
		if strings.Contains(r.log.String(), piece) {
			t.Errorf("the log holds a piece of the token:\n%s", r.log.String())
		}
	}
}

// A token with `Bearer ` in front is read as the bare token.
func TestABearerPrefixIsAccepted(t *testing.T) {
	r := newRig(t, tokenConfig("token"))
	got, err := r.get(nil, "Bearer "+r.token(r.good()))
	wantStatus(t, "Bearer token", got, err, 200)
}

// An issuer that cannot be reached is a 503 per request, not a 401: the
// caller's token is not what is wrong. The certificate path of `dual` is up.
func TestKeysUnavailable(t *testing.T) {
	r := newRig(t, tokenConfig("dual"))
	r.keys.Fail(true)
	got, err := r.get(nil, r.token(r.good()))
	wantStatus(t, "token while the issuer is away", got, err, 503)
	got, err = r.get(r.webCert(), "")
	wantStatus(t, "certificate while the issuer is away", got, err, 200)
	if n := r.count("refused", "keys"); n != 1 {
		t.Errorf("refused keys = %d, want 1", n)
	}
}

// A request that did not come over TLS is not the peer listener's: the public
// listener stays anonymous.
func TestCleartextIsNotTheGuardsBusiness(t *testing.T) {
	for _, mode := range []string{"dual", "token"} {
		cfg := tokenConfig(mode)
		v, cfg, _, _ := newVerifier(t, cfg, "ES256")
		g, err := workloadtoken.NewGuard(cfg, v, slog.New(slog.DiscardHandler), "urls")
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(g.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {})))
		resp, err := http.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		srv.Close()
		if resp.StatusCode != 200 {
			t.Errorf("%s: an anonymous cleartext request = %d, want 200", mode, resp.StatusCode)
		}
	}
}

// Mode `off` is no guard at all: the TLS configuration is the transport's own
// (a client certificate is REQUIRED), and the handler is returned as it was.
func TestOffChangesNothing(t *testing.T) {
	g, err := workloadtoken.NewGuard(config.WorkloadToken{}, nil, slog.New(slog.DiscardHandler), "urls")
	if err != nil || g != nil {
		t.Fatalf("NewGuard(off) = %v, %v; want nil, nil", g, err)
	}
	base := &tls.Config{ClientAuth: tls.RequireAndVerifyClientCert}
	if got := g.ServerTLS(base); got != base || got.ClientAuth != tls.RequireAndVerifyClientCert {
		t.Error("an off guard changed the TLS configuration")
	}
	h := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	_ = g.Middleware(h) // must not panic on a nil guard

	// And the transport's own, which the off mode keeps: no certificate, no handshake.
	a := peerauthtest.New(t)
	srv := a.Server(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	if _, err := a.ClientWithoutCertificate().Get(srv.URL); err == nil {
		t.Error("a listener that requires a certificate served a caller without one")
	}
}

// A guard cannot be built without a verifier, and a configuration the verifier
// cannot honour does not start: instead of running without one.
func TestNoVerifierNoStart(t *testing.T) {
	cfg := tokenConfig("dual")
	if _, err := workloadtoken.NewGuard(cfg, nil, slog.New(slog.DiscardHandler), "urls"); !errors.Is(err, workloadtoken.ErrNoVerifier) {
		t.Errorf("NewGuard without a verifier = %v, want ErrNoVerifier", err)
	}
	if v, err := workloadtoken.NewVerifier(context.Background(), cfg); v == nil || err != nil {
		t.Errorf("NewVerifier = %v, %v; want a verifier (it fetches nothing yet)", v, err)
	}
	if v, err := workloadtoken.NewVerifier(context.Background(), config.WorkloadToken{}); v != nil || err != nil {
		t.Errorf("NewVerifier(off) = %v, %v; want nil, nil", v, err)
	}
	noAudience := tokenConfig("dual")
	noAudience.Audience = ""
	if v, err := workloadtoken.NewVerifier(context.Background(), noAudience); v != nil || err == nil {
		t.Errorf("NewVerifier without an audience = %v, %v; want an error", v, err)
	}
	id, err := transport.Load(transport.Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if g, err := workloadtoken.Setup(context.Background(), slog.New(slog.DiscardHandler), config.WorkloadToken{}, id, "urls"); g != nil || err != nil {
		t.Errorf("Setup(off) = %v, %v; want nil, nil", g, err)
	}
	if _, err := workloadtoken.Setup(context.Background(), slog.New(slog.DiscardHandler), cfg, id, "urls"); err == nil {
		t.Error("Setup with the transport off and a mode on started")
	}
}

// At start-up: `token` has nothing to serve without the issuer's keys, so it
// does not start; `dual` still has the certificate and says so.
func TestPrefetchAtStartup(t *testing.T) {
	for _, tc := range []struct {
		mode      string
		away      bool
		wantErr   bool
		wantWarn  bool
		prefetchs int
	}{
		{"token", false, false, false, 1},
		{"token", true, true, false, 1},
		{"dual", false, false, false, 1},
		{"dual", true, false, true, 1},
	} {
		t.Run(fmt.Sprintf("%s away=%v", tc.mode, tc.away), func(t *testing.T) {
			v, cfg, _, keys := newVerifier(t, tokenConfig(tc.mode), "ES256")
			keys.Fail(tc.away)
			var logged syncBuf
			g, err := workloadtoken.SetupWith(context.Background(), slog.New(slog.NewTextHandler(&logged, nil)), cfg, v, "urls")
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, want error: %v", err, tc.wantErr)
			}
			if !tc.wantErr && g == nil {
				t.Error("no guard")
			}
			if got := keys.Fetches(); got != tc.prefetchs {
				t.Errorf("the issuer's keys were asked for %d times at start-up, want %d", got, tc.prefetchs)
			}
			if warned := strings.Contains(logged.String(), "level=WARN"); warned != tc.wantWarn {
				t.Errorf("warned = %v, want %v:\n%s", warned, tc.wantWarn, logged.String())
			}
		})
	}
}

// The same decisions through Fiber, which is what redirect serves with.
func TestTheFiberGuardDecidesTheSame(t *testing.T) {
	for _, mode := range []string{"dual", "token"} {
		t.Run(mode, func(t *testing.T) {
			r := newRigWith(t, tokenConfig(mode), serveFiber)
			tok := r.token(r.good())
			bad := r.good()
			bad.Subject = other

			got, err := r.get(nil, tok)
			wantStatus(t, "token only", got, err, 200)
			got, err = r.get(r.webCert(), tok)
			wantStatus(t, "certificate and token", got, err, 200)
			got, err = r.get(nil, "")
			wantStatus(t, "neither", got, err, 401)
			got, err = r.get(nil, r.token(bad))
			wantStatus(t, "caller not allowed", got, err, 403)
			wantCert := 200
			if mode == "token" {
				wantCert = 401
			}
			got, err = r.get(r.webCert(), "")
			wantStatus(t, "certificate only", got, err, wantCert)
			if _, err := r.get(r.otherCert(), tok); err == nil {
				t.Error("a certificate outside tls.peers was admitted at the handshake")
			}
		})
	}
}

// A request over cleartext is not the guard's, in Fiber either.
func TestTheFiberGuardLeavesCleartextAlone(t *testing.T) {
	cfg := tokenConfig("token")
	v, cfg, _, _ := newVerifier(t, cfg, "ES256")
	g, err := workloadtoken.NewGuard(cfg, v, slog.New(slog.DiscardHandler), "redirect")
	if err != nil {
		t.Fatal(err)
	}
	app := fiber.New()
	app.Use(g.Fiber())
	app.Get("/x", func(c fiber.Ctx) error { return c.SendString("served") })
	resp, err := app.Test(httptest.NewRequest(http.MethodGet, "/x", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Errorf("an anonymous cleartext request = %d, want 200", resp.StatusCode)
	}
}

// The production verifier checks a token of each algorithm the configuration
// can name: so the tests above mean the same under RS256 and ES384.
func TestEachAlgorithmVerifies(t *testing.T) {
	for _, alg := range []string{"ES256", "ES384", "RS256"} {
		t.Run(alg, func(t *testing.T) {
			cfg := tokenConfig("token")
			cfg.Issuers[0].Algorithms = []string{alg}
			v, _, iss, _ := newVerifier(t, cfg, alg)
			now := time.Now()
			c := workloadtokentest.Claims{Issuer: issuerURL, Subject: web, Audience: []string{audience}, IssuedAt: now, Expiry: now.Add(time.Minute)}
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set(workloadtoken.Header, iss.Token(t, c))
			res, err := v.VerifyRequest(req, workloadtoken.Header)
			if err != nil || res.Issuer != issuerURL || res.Claims.Subject != web {
				t.Fatalf("VerifyRequest = %+v, %v", res, err)
			}
			req.Header.Set(workloadtoken.Header, iss.Forged(t, c))
			if _, err := v.VerifyRequest(req, workloadtoken.Header); !errors.Is(err, jwks.ErrSignature) {
				t.Errorf("a forged token = %v, want a signature refusal", err)
			}
		})
	}
}
