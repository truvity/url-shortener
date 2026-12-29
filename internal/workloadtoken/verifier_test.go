package workloadtoken_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"atoom.id/socket/jwks"

	"github.com/truvity/url-shortener/internal/config"
	"github.com/truvity/url-shortener/internal/workloadtoken"
	"github.com/truvity/url-shortener/internal/workloadtoken/workloadtokentest"
)

// verify offers a token to the verifier in the header a caller uses; "" offers none.
func verify(v workloadtoken.Verifier, token string) (jwks.Result, error) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if token != "" {
		req.Header.Set(workloadtoken.Header, token)
	}
	return v.VerifyRequest(req, workloadtoken.Header)
}

func goodClaims() workloadtokentest.Claims {
	now := time.Now()
	return workloadtokentest.Claims{Issuer: issuerURL, Subject: web, Audience: []string{audience}, IssuedAt: now, Expiry: now.Add(300 * time.Second)}
}

// A token the configuration admits is accepted, with the issuer that matched
// and the claims it carries; the bare token and `Bearer <token>` are the same.
func TestVerifierAcceptsAValidToken(t *testing.T) {
	v, _, issuer, keys := newVerifier(t, tokenConfig("token"), "ES256")
	c := goodClaims()
	c.ID = "jti-1"
	tok := issuer.Token(t, c)

	for name, offered := range map[string]string{"bare": tok, "bearer": "Bearer " + tok} {
		res, err := verify(v, offered)
		if err != nil {
			t.Fatalf("%s: a valid token was refused: %v", name, err)
		}
		if res.Issuer != issuerURL || res.Claims.Issuer != issuerURL {
			t.Errorf("%s: issuer = %q / %q, want %q", name, res.Issuer, res.Claims.Issuer, issuerURL)
		}
		if res.Claims.Subject != web || res.Claims.ID != "jti-1" {
			t.Errorf("%s: subject, id = %q, %q; want %q, jti-1", name, res.Claims.Subject, res.Claims.ID, web)
		}
		if !slices.Equal(res.Claims.Audience, []string{audience}) {
			t.Errorf("%s: audience = %v, want [%s]", name, res.Claims.Audience, audience)
		}
		if res.Claims.ExpiresAt.Sub(res.Claims.IssuedAt) != 300*time.Second {
			t.Errorf("%s: lifetime = %v, want 5m", name, res.Claims.ExpiresAt.Sub(res.Claims.IssuedAt))
		}
	}
	// The keys were fetched once and are kept: the second token needed no request.
	if n := keys.Fetches(); n != 1 {
		t.Errorf("the key endpoint was asked %d times for two tokens, want 1", n)
	}
}

// Each refusal is the word a person reads in the log and the counter, and
// errors.Is finds it.
func TestVerifierRefuses(t *testing.T) {
	v, _, issuer, _ := newVerifier(t, tokenConfig("token"), "ES256")
	now := time.Now()
	mod := func(f func(*workloadtokentest.Claims)) string {
		c := goodClaims()
		f(&c)
		return issuer.Token(t, c)
	}
	for _, tc := range []struct {
		name  string
		token string
		want  jwks.Error
	}{
		{"no token", "", jwks.ErrNoToken},
		{"garbage", "not-a-token", jwks.ErrMalformed},
		{"wrong audience", mod(func(c *workloadtokentest.Claims) { c.Audience = []string{"someone-else"} }), jwks.ErrAudience},
		{"ours and another audience", mod(func(c *workloadtokentest.Claims) { c.Audience = []string{audience, "someone-else"} }), jwks.ErrAudience},
		{"no audience", mod(func(c *workloadtokentest.Claims) { c.Audience = nil }), jwks.ErrAudience},
		{"expired", mod(func(c *workloadtokentest.Claims) {
			c.IssuedAt, c.Expiry = now.Add(-2*time.Hour), now.Add(-2*time.Hour+300*time.Second)
		}), jwks.ErrExpired},
		{"issued in the future", mod(func(c *workloadtokentest.Claims) {
			c.IssuedAt, c.Expiry = now.Add(time.Hour), now.Add(time.Hour+300*time.Second)
		}), jwks.ErrNotYetValid},
		{"lifetime over the cap", mod(func(c *workloadtokentest.Claims) { c.Expiry = now.Add(3600 * time.Second) }), jwks.ErrLifetime},
		{"unknown kid", issuer.WithKid("rotated").Token(t, goodClaims()), jwks.ErrKid},
		{"wrong issuer", mod(func(c *workloadtokentest.Claims) { c.Issuer = "https://other.example.com" }), jwks.ErrIssuer},
		{"forged signature", issuer.Forged(t, goodClaims()), jwks.ErrSignature},
		{"algorithm not configured", issuer.SignedAs(t, "ES384", goodClaims()), jwks.ErrAlgorithm},
		{"a typ the issuer is not configured for", mod(func(c *workloadtokentest.Claims) { c.Type = "dpop+jwt" }), jwks.ErrType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := verify(v, tc.token)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if res.Issuer != "" || res.Claims.Subject != "" {
				t.Errorf("a refused token left a result behind: %+v", res)
			}
			if got := workloadtoken.Reason(err); got != string(tc.want) {
				t.Errorf("Reason = %q, want %q", got, tc.want)
			}
		})
	}
}

// An issuer whose keys cannot be had is jwks.ErrKeys, which the guard answers
// 503 and not 401; and any other error is the word "error".
func TestVerifierKeysAway(t *testing.T) {
	v, _, issuer, keys := newVerifier(t, tokenConfig("token"), "ES256")
	keys.Fail(true)
	if _, err := verify(v, issuer.Token(t, goodClaims())); !errors.Is(err, jwks.ErrKeys) {
		t.Fatalf("while the issuer is away: %v, want %v", err, jwks.ErrKeys)
	}
	if got := workloadtoken.Reason(jwks.ErrKeys); got != "keys" {
		t.Errorf("Reason(ErrKeys) = %q, want keys", got)
	}
	if got := workloadtoken.Reason(errors.New("other")); got != "error" {
		t.Errorf("Reason(other) = %q, want error", got)
	}
}

// What an issuer says in the configuration is what the verifier enforces for
// that issuer: its cap on exp - iat, and the `typ` headers it may send.
func TestIssuerSettingsReachTheVerifier(t *testing.T) {
	now := time.Now()
	long := func(c *workloadtokentest.Claims) { c.Expiry = now.Add(500 * time.Second) }
	typed := func(c *workloadtokentest.Claims) { c.Type = "JWT" }
	for _, tc := range []struct {
		name  string
		issue func(*config.WorkloadTokenIssuer)
		mod   func(*workloadtokentest.Claims)
		want  error
	}{
		{"default cap refuses 500 s", func(*config.WorkloadTokenIssuer) {}, long, jwks.ErrLifetime},
		{"cap of 600 s admits 500 s", func(i *config.WorkloadTokenIssuer) { i.MaxLifetimeSeconds = 600 }, long, nil},
		{"cap of 600 s refuses 700 s", func(i *config.WorkloadTokenIssuer) { i.MaxLifetimeSeconds = 600 },
			func(c *workloadtokentest.Claims) { c.Expiry = now.Add(700 * time.Second) }, jwks.ErrLifetime},
		{"default types admit no typ", func(*config.WorkloadTokenIssuer) {}, func(*workloadtokentest.Claims) {}, nil},
		{"default types admit JWT", func(*config.WorkloadTokenIssuer) {}, typed, nil},
		{"default types admit at+jwt", func(*config.WorkloadTokenIssuer) {}, func(c *workloadtokentest.Claims) { c.Type = "at+jwt" }, nil},
		{"default types refuse dpop+jwt", func(*config.WorkloadTokenIssuer) {}, func(c *workloadtokentest.Claims) { c.Type = "dpop+jwt" }, jwks.ErrType},
		{"types absent are not widened", func(i *config.WorkloadTokenIssuer) { i.Types = []string{config.TypeAbsent} }, typed, jwks.ErrType},
		{"types JWT admit JWT", func(i *config.WorkloadTokenIssuer) { i.Types = []string{config.TypeJWT} }, typed, nil},
		{"types JWT refuse no typ", func(i *config.WorkloadTokenIssuer) { i.Types = []string{config.TypeJWT} }, func(*workloadtokentest.Claims) {}, jwks.ErrType},
		{"types absent and at+jwt admit no typ", func(i *config.WorkloadTokenIssuer) { i.Types = []string{config.TypeAbsent, config.TypeATJWT} }, func(*workloadtokentest.Claims) {}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := tokenConfig("token")
			cfg.Issuers = slices.Clone(cfg.Issuers)
			tc.issue(&cfg.Issuers[0])
			v, _, issuer, _ := newVerifier(t, cfg, "ES256")
			c := goodClaims()
			tc.mod(&c)
			_, err := verify(v, issuer.Token(t, c))
			if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
		})
	}
}
