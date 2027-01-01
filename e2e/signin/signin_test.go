// Package signin signs in to a DEPLOYED site the way a browser does, as a
// fixed test identity of a test identity provider, and checks what a signed-in
// and a signed-out person get. docs/signin-testing.md says how to run it.
//
// It follows redirects and keeps cookies; it runs no JavaScript, so it proves
// the server's answers and not what the page draws.
//
// Inert unless SIGNIN_SITE_URL is set. This repository is public: every
// address, client and identity arrives from the environment.
package signin

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// config is the run's environment, read once in TestMain.
type config struct {
	site           *url.URL // the site under test
	issuerID       string   // the site's sign-in choice the test identity uses
	offered        []string // every sign-in choice that has to start
	realm          string   // the issuer URL of that choice
	broker         string   // the realm's alias of the test identity provider
	warmupClient   string   // a public client of the realm, used to reach the test identity provider
	warmupRedirect string   // that client's redirect URI; nothing listens there
	idp            string   // the test identity provider's URL
	tokenFile      string   // a token the test identity provider accepts for a session
	identity       string   // the test identity to sign in as
	expectHeader   bool     // the page is configured to show who is signed in
}

var cfg config

func TestMain(m *testing.M) {
	raw := strings.TrimSuffix(os.Getenv("SIGNIN_SITE_URL"), "/")
	if raw == "" {
		fmt.Fprintln(os.Stderr, "signin: SIGNIN_SITE_URL is not set -- skipping the sign-in tests")
		os.Exit(0)
	}

	site, err := url.Parse(raw)
	if err != nil || site.Scheme != "https" || site.Host == "" {
		fmt.Fprintln(os.Stderr, "signin: SIGNIN_SITE_URL is not an https URL")
		os.Exit(1)
	}

	identity := os.Getenv("SIGNIN_IDENTITY")
	if identity == "" {
		identity = "staff"
	}

	cfg = config{
		site:           site,
		issuerID:       os.Getenv("SIGNIN_ISSUER_ID"),
		realm:          strings.TrimSuffix(os.Getenv("SIGNIN_REALM_URL"), "/"),
		broker:         os.Getenv("SIGNIN_BROKER"),
		warmupClient:   os.Getenv("SIGNIN_WARMUP_CLIENT"),
		warmupRedirect: os.Getenv("SIGNIN_WARMUP_REDIRECT"),
		idp:            strings.TrimSuffix(os.Getenv("SIGNIN_IDP_URL"), "/"),
		tokenFile:      os.Getenv("SIGNIN_TOKEN_FILE"),
		identity:       identity,
		expectHeader:   os.Getenv("SIGNIN_EXPECT_HEADER") == "true",
	}

	cfg.offered = strings.FieldsFunc(os.Getenv("SIGNIN_OFFERED_IDS"), func(r rune) bool { return r == ',' || r == ' ' })

	os.Exit(m.Run())
}

// browser is one person's browser: its own cookies, redirects followed by hand
// so that a test can stop at any of them.
type browser struct {
	t      *testing.T
	client *http.Client
}

func newBrowser(t *testing.T) *browser {
	t.Helper()

	jar, err := cookiejar.New(nil)
	require.NoError(t, err)

	return &browser{t: t, client: &http.Client{
		Jar:           jar,
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// answer is one response, its body already read.
type answer struct {
	status   int
	location *url.URL // where a redirect points, else nil
	at       *url.URL // what was asked
	body     []byte
}

func (b *browser) do(method, target string, header http.Header, body []byte) answer {
	b.t.Helper()

	req, err := http.NewRequestWithContext(b.t.Context(), method, target, bytes.NewReader(body))
	require.NoError(b.t, err)

	for k, v := range header {
		req.Header[k] = v
	}

	resp, err := b.client.Do(req)
	// The query of a sign-in address carries one-time values: keep it out of
	// a public log.
	require.NoError(b.t, redact(err))

	defer func() { _ = resp.Body.Close() }()

	read, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	require.NoError(b.t, err)

	out := answer{status: resp.StatusCode, at: req.URL, body: read}
	if loc, err := resp.Location(); err == nil {
		out.location = loc
	}

	return out
}

func redact(err error) error {
	if err == nil {
		return nil
	}

	return fmt.Errorf("%s", regexp.MustCompile(`\?[^" ]*`).ReplaceAllString(err.Error(), "?..."))
}

// navigation is what a browser sends when a person opens an address.
func navigation() http.Header {
	return http.Header{
		"Accept":         {"text/html,application/xhtml+xml"},
		"Sec-Fetch-Mode": {"navigate"},
		"Sec-Fetch-Site": {"none"},
	}
}

// pageCall is what the page's own calls send (web/src/ui/api.ts).
func pageCall() http.Header {
	return http.Header{
		"Accept":           {"application/json"},
		"Content-Type":     {"application/json"},
		"Origin":           {cfg.site.Scheme + "://" + cfg.site.Host},
		"Sec-Fetch-Mode":   {"cors"},
		"Sec-Fetch-Site":   {"same-origin"},
		"X-Requested-With": {"XMLHttpRequest"},
	}
}

// follow opens target and follows redirects. It stops at the first answer that
// is no redirect, or before asking for an address that stop admits.
func (b *browser) follow(target string, stop func(*url.URL) bool) answer {
	b.t.Helper()

	for range 20 {
		got := b.do(http.MethodGet, target, navigation(), nil)
		if got.location == nil || got.status < 300 || got.status > 399 || (stop != nil && stop(got.location)) {
			return got
		}

		target = got.location.String()
	}

	b.t.Fatal("more than 20 redirects")

	return answer{}
}

var titlePattern = regexp.MustCompile(`(?is)<title>\s*(.*?)\s*</title>`)

// where describes an answer without its query or its body.
func where(a answer) string {
	title := ""
	if m := titlePattern.FindSubmatch(a.body); m != nil {
		title = string(m[1])
	}

	return fmt.Sprintf("status %d at %s%s %q", a.status, a.at.Host, a.at.Path, title)
}

func (b *browser) url(path string) string { return cfg.site.String() + path }

func (b *browser) api(method, path string, body []byte) answer {
	b.t.Helper()

	return b.do(method, b.url(path), pageCall(), body)
}

// needIdentity skips a test that signs in when the run holds no token.
func needIdentity(t *testing.T) {
	t.Helper()

	if cfg.tokenFile == "" {
		t.Skip("SIGNIN_TOKEN_FILE is not set: only the signed-out checks run")
	}

	for name, value := range map[string]string{
		"SIGNIN_ISSUER_ID":       cfg.issuerID,
		"SIGNIN_REALM_URL":       cfg.realm,
		"SIGNIN_BROKER":          cfg.broker,
		"SIGNIN_WARMUP_CLIENT":   cfg.warmupClient,
		"SIGNIN_WARMUP_REDIRECT": cfg.warmupRedirect,
		"SIGNIN_IDP_URL":         cfg.idp,
	} {
		require.NotEmpty(t, value, "%s is not set", name)
	}
}

// openRealmSession signs the browser in at the realm as a test identity,
// through the test identity provider, and reports whether the realm accepted.
//
// The site's own client sends its request ahead of the browser (PAR), so the
// realm takes no hint naming a provider on that request. A second, public
// client of the realm does; the site's sign-in then finds the realm's session.
func (b *browser) openRealmSession(identity string) (bool, answer) {
	b.t.Helper()

	token, err := os.ReadFile(cfg.tokenFile)
	require.NoError(b.t, err)

	got := b.do(http.MethodPost, cfg.idp+"/session",
		http.Header{"Authorization": {"Bearer " + strings.TrimSpace(string(token))}}, nil)
	require.Equal(b.t, http.StatusNoContent, got.status, "the test identity provider refused the token")

	challenge := sha256.Sum256([]byte(randomText() + randomText()))
	query := url.Values{
		"client_id":             {cfg.warmupClient},
		"redirect_uri":          {cfg.warmupRedirect},
		"response_type":         {"code"},
		"scope":                 {"openid"},
		"state":                 {randomText()},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"},
		"kc_idp_hint":           {cfg.broker},
		"login_hint":            {identity},
	}
	// The code is never redeemed: the realm's session cookie is all this needs.
	got = b.follow(cfg.realm+"/protocol/openid-connect/auth?"+query.Encode(), func(next *url.URL) bool {
		return strings.HasPrefix(next.String(), cfg.warmupRedirect)
	})

	return got.location != nil && strings.HasPrefix(got.location.String(), cfg.warmupRedirect) &&
		got.location.Query().Get("code") != "", got
}

// signIn is a browser signed in to the site as the test identity.
func signIn(t *testing.T) *browser {
	t.Helper()
	needIdentity(t)

	b := newBrowser(t)

	ok, got := b.openRealmSession(cfg.identity)
	require.True(t, ok, "the realm did not sign the test identity in: %s", where(got))

	got = b.follow(b.url("/_session/login?"+url.Values{"issuer": {cfg.issuerID}, "return_to": {"/"}}.Encode()), nil)
	require.True(t, got.status == http.StatusOK && got.at.Host == cfg.site.Host && got.at.Path == "/",
		"the site's sign-in did not come back to the site: %s", where(got))

	return b
}

func randomText() string { return strings.ToLower(rand.Text()) }

func TestSignedOutIsRefused(t *testing.T) {
	b := newBrowser(t)

	got := b.do(http.MethodGet, b.url("/"), navigation(), nil)
	require.Equal(t, http.StatusFound, got.status, "the page is not behind a sign-in")
	require.NotNil(t, got.location)
	assert.True(t, strings.HasPrefix(got.location.Path, "/_session/"), "redirected to %s", got.location.Path)

	assert.Equal(t, http.StatusUnauthorized, b.api(http.MethodGet, "/api/urls", nil).status)
	assert.Equal(t, http.StatusUnauthorized,
		b.api(http.MethodPost, "/api/urls", []byte(`{"longUrl":"https://example.com/","key":""}`)).status)
	assert.Equal(t, http.StatusUnauthorized, b.api(http.MethodGet, "/_session/whoami", nil).status)
}

// Every sign-in choice the site offers starts: the site sends the browser to an
// issuer. The other choices need a person, so no more is checked of them.
func TestEverySignInChoiceStarts(t *testing.T) {
	ids := cfg.offered
	if len(ids) == 0 {
		t.Skip("SIGNIN_OFFERED_IDS is not set")
	}

	for _, id := range ids {
		t.Run(id, func(t *testing.T) {
			b := newBrowser(t)
			got := b.do(http.MethodGet, b.url("/_session/login?"+url.Values{"issuer": {id}, "return_to": {"/"}}.Encode()),
				navigation(), nil)
			require.Equal(t, http.StatusFound, got.status, "%s", where(got))
			require.NotNil(t, got.location)
			assert.Equal(t, "https", got.location.Scheme)
			assert.NotEqual(t, cfg.site.Host, got.location.Host)
			assert.NotEmpty(t, got.location.Query().Get("client_id"))
		})
	}
}

func TestSignInShowsWhoAndManagesALink(t *testing.T) {
	b := signIn(t)

	got := b.api(http.MethodGet, "/_session/whoami", nil)
	require.Equal(t, http.StatusOK, got.status)

	var who struct{ Idp, Name, Email string }
	require.NoError(t, json.Unmarshal(got.body, &who))
	assert.Equal(t, cfg.issuerID, who.Idp)
	assert.NotEmpty(t, who.Name)
	assert.True(t, strings.HasPrefix(who.Email, cfg.identity+"@"), "signed in as somebody else")

	if cfg.expectHeader {
		assert.Contains(t, string(b.follow(b.url("/"), nil).body), `id="account-config"`)
	}

	target := "https://example.com/signin-test/" + randomText()
	body, err := json.Marshal(map[string]string{"longUrl": target, "key": ""})
	require.NoError(t, err)

	got = b.api(http.MethodPost, "/api/urls", body)
	require.Equal(t, http.StatusCreated, got.status, "%s", got.body)

	var made struct{ Key string }
	require.NoError(t, json.Unmarshal(got.body, &made))
	require.NotEmpty(t, made.Key)

	deleted := false

	t.Cleanup(func() {
		if deleted {
			return
		}

		// The test's context is already cancelled here.
		req, err := http.NewRequest(http.MethodDelete, b.url("/api/urls/"+url.PathEscape(made.Key)), nil) //nolint:noctx // cleanup
		if err != nil {
			t.Error(err)

			return
		}

		req.Header = pageCall()

		resp, err := b.client.Do(req)
		if err != nil {
			t.Errorf("the link %s is left behind: %v", made.Key, redact(err))

			return
		}

		_ = resp.Body.Close()
	})

	got = b.api(http.MethodGet, "/api/urls", nil)
	require.Equal(t, http.StatusOK, got.status)
	assert.Contains(t, string(got.body), made.Key)

	// A short link is public: somebody else, signed out, opens it.
	anyone := newBrowser(t)
	short := anyone.url("/r/" + url.PathEscape(made.Key))
	got = anyone.do(http.MethodGet, short, navigation(), nil)
	require.NotNil(t, got.location, "%s", where(got))
	assert.Equal(t, target, got.location.String())

	got = b.api(http.MethodDelete, "/api/urls/"+url.PathEscape(made.Key), nil)
	require.Equal(t, http.StatusNoContent, got.status, "%s", got.body)

	deleted = true

	assert.Eventually(t, func() bool {
		next := anyone.do(http.MethodGet, short, navigation(), nil)

		return next.location == nil || next.location.String() != target
	}, 30*time.Second, 2*time.Second, "the retired link still redirects")
}

func TestSignOutEndsTheSession(t *testing.T) {
	b := signIn(t)
	kept := b.client.Jar.Cookies(cfg.site)

	got := b.api(http.MethodPost, "/_session/logout", nil)
	require.Equal(t, http.StatusOK, got.status, "%s", got.body)

	var out struct {
		LogoutURL string `json:"logout_url"`
	}
	require.NoError(t, json.Unmarshal(got.body, &out))
	require.NotEmpty(t, out.LogoutURL)

	got = b.follow(out.LogoutURL, nil)
	require.Equal(t, cfg.site.Host, got.at.Host, "the issuer did not come back after sign-out: %s", where(got))

	// A copy of the old cookie opens nothing.
	thief := newBrowser(t)
	thief.client.Jar.SetCookies(cfg.site, kept)
	assert.Equal(t, http.StatusUnauthorized, thief.api(http.MethodGet, "/api/urls", nil).status)

	// The realm's session is gone too: signing in again is not silent.
	b.follow(b.url("/_session/login?"+url.Values{"issuer": {cfg.issuerID}, "return_to": {"/"}}.Encode()), nil)
	assert.Equal(t, http.StatusUnauthorized, b.api(http.MethodGet, "/_session/whoami", nil).status)
}

// An identity the test identity provider does not have gets no session.
//
// The site has no group rule for the people of this sign-in choice, so there
// is no identity that may sign in at the provider and is refused by the site.
func TestAnUnknownIdentityIsRefused(t *testing.T) {
	needIdentity(t)

	b := newBrowser(t)

	ok, _ := b.openRealmSession("nobody-" + randomText())
	require.False(t, ok, "the realm signed in an identity that does not exist")
	assert.Equal(t, http.StatusUnauthorized, b.api(http.MethodGet, "/api/urls", nil).status)
}
