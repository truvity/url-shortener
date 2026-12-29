package workloadtoken_test

import (
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/truvity/url-shortener/internal/config"
	"github.com/truvity/url-shortener/internal/workloadtoken"
	"github.com/truvity/url-shortener/internal/workloadtoken/workloadtokentest"
)

// The listener without certificates, as the two binaries serve it: plain HTTP,
// and the guard's token handler in front. Each says what reached the handler.
var plainListeners = map[string]func(*testing.T, *workloadtoken.Guard) string{
	"net/http": func(t *testing.T, g *workloadtoken.Guard) string {
		srv := httptest.NewServer(g.TokenMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if c, ok := workloadtoken.CallerFrom(r.Context()); ok {
				w.Header().Set(callerHeader, c.Issuer+" "+c.Subject)
			}
			w.Header().Set(tokenSeenHeader, r.Header.Get(workloadtoken.Header))
			_, _ = w.Write([]byte("served"))
		})))
		t.Cleanup(srv.Close)
		return srv.URL
	},
	"fiber": func(t *testing.T, g *workloadtoken.Guard) string {
		app := fiber.New()
		app.Use(g.TokenFiber())
		app.Get("/x", func(c fiber.Ctx) error {
			if who, ok := workloadtoken.CallerFrom(c.Context()); ok {
				c.Set(callerHeader, who.Issuer+" "+who.Subject)
			}
			c.Set(tokenSeenHeader, c.Get(workloadtoken.Header))
			return c.SendString("served")
		})
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go func() { _ = app.Listener(ln, fiber.ListenConfig{DisableStartupMessage: true}) }()
		t.Cleanup(func() { _ = app.Shutdown() })
		return "http://" + ln.Addr().String()
	},
}

// tokenSeenHeader is how a test handler says which token was still on the
// request when the guard let it through.
const tokenSeenHeader = "X-Test-Token-Seen"

func plainRig(t *testing.T, mode string, serve func(*testing.T, *workloadtoken.Guard) string) *rig {
	t.Helper()
	r := &rig{t: t, log: &syncBuf{}, reader: sdkmetric.NewManualReader()}
	verifier, cfg, issuer, keys := newVerifier(t, tokenConfig(mode), "ES256")
	r.issuer, r.keys = issuer, keys
	guard, err := workloadtoken.NewGuardWith(sdkmetric.NewMeterProvider(sdkmetric.WithReader(r.reader)), cfg, verifier,
		slog.New(slog.NewTextHandler(r.log, nil)), "urls")
	if err != nil {
		t.Fatal(err)
	}
	r.url = serve(t, guard)
	return r
}

func (r *rig) plain(tokens ...string) *http.Response {
	r.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, r.url+"/x", nil)
	for _, token := range tokens {
		req.Header.Add(workloadtoken.Header, token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp
}

// Only a valid token of an allowed caller, in EITHER mode: `dual` is about a
// certificate, and here there is none.
func TestTheListenerWithoutCertificatesAdmitsByTokenOnly(t *testing.T) {
	for name, serve := range plainListeners {
		for _, mode := range []string{"dual", "token"} {
			t.Run(name+"/"+mode, func(t *testing.T) {
				r := plainRig(t, mode, serve)
				good := r.good()
				mod := func(f func(*workloadtokentest.Claims)) string {
					c := good
					f(&c)
					return r.token(c)
				}
				past := time.Now().Add(-time.Hour)

				resp := r.plain(r.token(good))
				if resp.StatusCode != http.StatusOK || resp.Header.Get(callerHeader) != issuerURL+" "+web {
					t.Fatalf("a good token = %d, caller %q", resp.StatusCode, resp.Header.Get(callerHeader))
				}
				if seen := resp.Header.Get(tokenSeenHeader); seen != "" {
					t.Error("the token was still on the request behind the guard")
				}

				for what, tc := range map[string]struct {
					tokens []string
					want   int
				}{
					"no token":         {nil, 401},
					"not a token":      {[]string{"not-a-token"}, 401},
					"two tokens":       {[]string{r.token(good), r.token(good)}, 401},
					"forged":           {[]string{r.issuer.Forged(t, good)}, 401},
					"another audience": {[]string{mod(func(c *workloadtokentest.Claims) { c.Audience = []string{"someone-else"} })}, 401},
					"expired": {[]string{mod(func(c *workloadtokentest.Claims) {
						c.IssuedAt, c.Expiry = past, past.Add(5*time.Minute)
					})}, 401},
					"another caller":    {[]string{mod(func(c *workloadtokentest.Claims) { c.Subject = other })}, 403},
					"the own account":   {[]string{mod(func(c *workloadtokentest.Claims) { c.Subject = own })}, 403},
					"an unknown issuer": {[]string{mod(func(c *workloadtokentest.Claims) { c.Issuer = "https://other.example.com" })}, 401},
				} {
					resp := r.plain(tc.tokens...)
					if resp.StatusCode != tc.want || resp.Header.Get(callerHeader) != "" {
						t.Errorf("%s = %d, caller %q; want %d and no caller", what, resp.StatusCode, resp.Header.Get(callerHeader), tc.want)
					}
				}

				if n := r.count("accepted", workloadtoken.ViaCertificate); n != 0 {
					t.Errorf("%d calls were counted as admitted by a certificate", n)
				}
				if n := r.count("accepted", workloadtoken.ViaToken); n != 1 {
					t.Errorf("accepted via token = %d, want 1", n)
				}
				// Every part of the token, not the whole alone: a clipped one is one too.
				for _, part := range strings.Split(r.token(good), ".")[:2] {
					if strings.Contains(r.log.String(), part) {
						t.Error("the log carries a part of a token")
					}
				}
			})
		}
	}
}

// With no guard the ordinary listeners are as they were, and this one is
// closed: there is nothing on it that could admit anybody.
func TestWithoutAGuardTheListenerWithoutCertificatesIsClosed(t *testing.T) {
	for name, serve := range plainListeners {
		t.Run(name, func(t *testing.T) {
			r := &rig{t: t, url: serve(t, nil)}
			for _, tokens := range [][]string{nil, {"anything"}} {
				if resp := r.plain(tokens...); resp.StatusCode != http.StatusUnauthorized {
					t.Errorf("%v = %d, want 401", tokens, resp.StatusCode)
				}
			}
		})
	}
}

// Setup starts without a transport only when there is a listener to guard.
func TestSetupNeedsAPeerListener(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	cfg := tokenConfig(config.WorkloadTokenToken)
	if _, err := workloadtoken.Setup(t.Context(), log, cfg, nil, "urls"); err == nil || !strings.Contains(err.Error(), "no peer listener") {
		t.Errorf("no transport and no peerAddress: %v, want a refusal", err)
	}
	cfg.PeerAddress = ":8444"
	// The issuer does not exist, so this gets past the check and stops at the keys.
	if _, err := workloadtoken.Setup(t.Context(), log, cfg, nil, "urls"); err == nil || !strings.Contains(err.Error(), "keys cannot be had") {
		t.Errorf("a peerAddress and an unreachable issuer: %v, want the keys refused", err)
	}
}

// The token goes over http to the one origin that was named, and to no other.
func TestThePlainTransportSendsToOneOrigin(t *testing.T) {
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var named, elsewhere string
	other := httptest.NewServer(echoHeader(&elsewhere))
	t.Cleanup(other.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/away" {
			http.Redirect(w, r, other.URL, http.StatusFound)
			return
		}
		echoHeader(&named).ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	rt, err := workloadtoken.PlainTransport(nil, file, srv.URL+"/a/base/path")
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: rt}
	get := func(url string) {
		t.Helper()
		resp, err := client.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}

	if get(srv.URL + "/x"); named != "secret" {
		t.Errorf("the named origin saw %q", named)
	}
	elsewhere = "unset"
	if get(other.URL); elsewhere != "" {
		t.Errorf("another origin saw %q", elsewhere)
	}
	// net/http copies the headers of the FIRST request to the next one of a
	// redirect; the token is not among them, because a clone carried it.
	elsewhere = "unset"
	if get(srv.URL + "/away"); elsewhere != "" {
		t.Errorf("a redirect carried the token to another origin: %q", elsewhere)
	}
}

func TestThePlainTransportRefusesWhatIsNotAnAddress(t *testing.T) {
	for _, address := range []string{"", "urls:8444", "http://", "ftp://urls:21", "://"} {
		if _, err := workloadtoken.PlainTransport(nil, "/dev/null", address); err == nil {
			t.Errorf("%q was accepted", address)
		}
	}
}

// A cleartext request with a token must not leave through a proxy that the
// environment names.
func TestThePlainTransportUsesNoProxy(t *testing.T) {
	var proxied bool
	proxy := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { proxied = true }))
	t.Cleanup(proxy.Close)
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("http_proxy", proxy.URL)
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Not a loopback name: net/http never sends those to a proxy.
	rt, err := workloadtoken.PlainTransport(nil, file, "http://urls.invalid:8444")
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := (&http.Client{Transport: rt}).Get("http://urls.invalid:8444/x"); err == nil {
		_ = resp.Body.Close()
		t.Error("a name that does not exist answered")
	}
	if proxied {
		t.Error("the request went to the proxy of the environment")
	}
}

// An https address other than the named one gets no token either: without a
// certificate at the first origin, whoever answers there may name the next.
func TestThePlainTransportSendsNoTokenToAnotherHTTPSOrigin(t *testing.T) {
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	saw := map[string]string{}
	base := roundTripper(func(r *http.Request) (*http.Response, error) {
		saw[r.URL.Scheme+"://"+r.URL.Host] = r.Header.Get(workloadtoken.Header)
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r}, nil
	})
	rt, err := workloadtoken.PlainTransport(base, file, "http://urls-peer:8444")
	if err != nil {
		t.Fatal(err)
	}
	for _, address := range []string{"http://urls-peer:8444", "https://urls-peer:8444", "https://elsewhere"} {
		resp, err := (&http.Client{Transport: rt}).Get(address)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	if saw["http://urls-peer:8444"] != "secret" || saw["https://urls-peer:8444"] != "" || saw["https://elsewhere"] != "" {
		t.Errorf("the token went to %v", saw)
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
