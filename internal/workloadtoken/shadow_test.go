package workloadtoken_test

import (
	"crypto/tls"
	"strings"
	"testing"
	"time"

	"github.com/truvity/url-shortener/internal/workloadtoken"
)

// serveFunc is serveNetHTTP or serveFiber.
type serveFunc = func(*testing.T, *workloadtoken.Guard, *tls.Config) string

// `dual` with a certificate AND a token: the certificate decides, and the token
// is checked beside it so that what `token` would refuse is seen beforehand.
func TestDualShadowChecksTheTokenBesideTheCertificate(t *testing.T) {
	long := "x" + strings.Repeat("y", 500)
	for _, tc := range []struct {
		name   string
		token  func(r *rig) string
		result string
		reason string
		logged []string
	}{
		{"a good token", func(r *rig) string { return r.token(r.good()) }, "accepted", "token", nil},
		{"no token", func(*rig) string { return "" }, "refused", "no_token", []string{"reason=no_token"}},
		{"garbage", func(*rig) string { return "not-a-token" }, "refused", "malformed", []string{"reason=malformed"}},
		{"a typ nobody accepts", func(r *rig) string {
			c := r.good()
			c.Type = "dpop+jwt"
			return r.token(c)
		}, "refused", "typ", []string{"reason=typ", "claimed_typ=dpop+jwt", "claimed_sub=" + web}},
		{"a long typ is clipped", func(r *rig) string {
			c := r.good()
			c.Type = long
			return r.token(c)
		}, "refused", "typ", []string{"claimed_typ=" + long[:200] + "..."}},
		{"a caller not on the list", func(r *rig) string {
			c := r.good()
			c.Subject = other
			return r.token(c)
		}, "refused", "caller", []string{"reason=caller", "subject=" + other}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, tokenConfig("dual"))
			tok := tc.token(r)

			got, caller, err := r.getCaller(r.webCert(), tok)
			wantStatus(t, tc.name, got, err, 200)
			if caller != "" {
				t.Errorf("the handler was told of a caller %q: the certificate admitted this call", caller)
			}
			if n := r.shadow(tc.result, tc.reason); n != 1 {
				t.Errorf("shadow %s/%s = %d, want 1", tc.result, tc.reason, n)
			}
			// The decision counter means what it did.
			if n := r.count("accepted", workloadtoken.ViaCertificate); n != 1 {
				t.Errorf("accepted via certificate = %d, want 1", n)
			}
			if n := r.count("refused", tc.reason); n != 0 {
				t.Errorf("refused %s = %d, want 0", tc.reason, n)
			}
			logged := r.log.String()
			for _, want := range tc.logged {
				if !strings.Contains(logged, want) {
					t.Errorf("the log lacks %q:\n%s", want, logged)
				}
			}
			if tc.result == "refused" && !strings.Contains(logged, "level=WARN") {
				t.Errorf("a refused shadow check was not logged at WARN:\n%s", logged)
			}
			if tc.result == "accepted" && strings.Contains(logged, "level=WARN") {
				t.Errorf("an accepted shadow check warned:\n%s", logged)
			}
			if strings.Contains(logged, long) {
				t.Error("the typ was not clipped")
			}
			if parts := strings.Split(tok, "."); len(parts) == 3 {
				for _, piece := range []string{tok, parts[1], parts[2]} {
					if strings.Contains(logged, piece) {
						t.Errorf("the log holds a piece of the token:\n%s", logged)
					}
				}
			}
		})
	}
}

// A busy caller does not flood the log: one line per reason and caller.
func TestShadowRefusalsAreLoggedSparingly(t *testing.T) {
	r := newRig(t, tokenConfig("dual"))
	c := r.good()
	c.Type = "dpop+jwt"
	bad := r.token(c)
	client := r.webCert()
	for range 5 {
		got, err := r.get(client, bad)
		wantStatus(t, "bad typ", got, err, 200)
	}
	got, err := r.get(client, "")
	wantStatus(t, "no token", got, err, 200)

	if n := r.shadow("refused", "typ"); n != 5 {
		t.Errorf("shadow refused/typ = %d, want 5: every call is counted", n)
	}
	logged := r.log.String()
	for reason, want := range map[string]int{"reason=typ": 1, "reason=no_token": 1} {
		if n := strings.Count(logged, reason); n != want {
			t.Errorf("%d log lines with %s, want %d:\n%s", n, reason, want, logged)
		}
	}
}

// An issuer that does not answer adds no more to a call than the bound.
func TestShadowDoesNotWaitForAnIssuerThatDoesNotAnswer(t *testing.T) {
	r := newRig(t, tokenConfig("dual"))
	tok := r.token(r.good())
	client := r.webCert()
	got, err := r.get(client, "") // the handshake, outside the measurement
	wantStatus(t, "warm up", got, err, 200)
	r.keys.Hang(t)

	start := time.Now()
	got, err = r.get(client, tok)
	took := time.Since(start)
	wantStatus(t, "certificate while the issuer hangs", got, err, 200)
	// Generous beside the bound, and far below the fetch's own ten seconds.
	if limit := workloadtoken.ShadowTimeout + 2*time.Second; took > limit {
		t.Errorf("the call took %v, want under %v", took, limit)
	}
	if n := r.shadow("refused", "timeout"); n != 1 {
		t.Errorf("shadow refused/timeout = %d, want 1", n)
	}
}

// Both servers shadow, and the log says which certificate the call came with.
func TestShadowNamesThePeerOnBothServers(t *testing.T) {
	for name, serve := range map[string]serveFunc{"net/http": serveNetHTTP, "fiber": serveFiber} {
		t.Run(name, func(t *testing.T) {
			r := newRigWith(t, tokenConfig("dual"), serve)
			got, err := r.get(r.webCert(), "")
			wantStatus(t, name, got, err, 200)
			if n := r.shadow("refused", "no_token"); n != 1 {
				t.Errorf("shadow refused/no_token = %d, want 1", n)
			}
			if logged := r.log.String(); !strings.Contains(logged, "peer=spiffe://") || !strings.Contains(logged, "shop-web") {
				t.Errorf("the log does not name the peer:\n%s", logged)
			}
		})
	}
}

// `token` mode makes one decision and no shadow of it.
func TestOnlyDualShadows(t *testing.T) {
	r := newRig(t, tokenConfig("token"))
	c := r.good()
	c.Type = "JWT"
	got, err := r.get(r.webCert(), r.token(c))
	wantStatus(t, "typ JWT by default", got, err, 200)
	for _, reason := range []string{"token", "no_token"} {
		if n := r.shadow("accepted", reason) + r.shadow("refused", reason); n != 0 {
			t.Errorf("shadow %s = %d in token mode, want 0", reason, n)
		}
	}
}
