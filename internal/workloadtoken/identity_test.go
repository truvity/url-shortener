package workloadtoken_test

import (
	"crypto/tls"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/truvity/url-shortener/internal/workloadtoken"
)

// The two listeners, which decide the same: cmd/urls serves net/http, and
// cmd/redirect serves Fiber.
var servers = []struct {
	name  string
	serve func(*testing.T, *workloadtoken.Guard, *tls.Config) string
}{
	{"urls (net/http)", serveNetHTTP},
	{"redirect (Fiber)", serveFiber},
}

// A workload admitted by its token leaves a trace: its verified issuer and
// subject are in the log at info level and in the context of the handler. A
// request admitted by its certificate has no caller, and a refused one never
// reaches a handler.
func TestAnAdmittedCallerIsLoggedAndInTheContext(t *testing.T) {
	for _, s := range servers {
		t.Run(s.name, func(t *testing.T) {
			r := newRigWith(t, tokenConfig("dual"), s.serve)

			got, caller, err := r.getCaller(nil, r.token(r.good()))
			wantStatus(t, "token", got, err, 200)
			if want := issuerURL + " " + web; caller != want {
				t.Errorf("the handler saw the caller %q, want %q", caller, want)
			}
			logged := r.log.String()
			for _, want := range []string{"level=INFO", "accepted a call: workload token", "issuer=" + issuerURL, "subject=" + web, "mode=dual"} {
				if !strings.Contains(logged, want) {
					t.Errorf("the log lacks %q:\n%s", want, logged)
				}
			}
			if strings.Contains(logged, "claimed_") {
				t.Errorf("the identity of an admitted caller is verified, not claimed:\n%s", logged)
			}

			// By certificate: no caller, and no line of this kind.
			before := strings.Count(r.log.String(), "accepted a call")
			got, caller, err = r.getCaller(r.webCert())
			wantStatus(t, "certificate", got, err, 200)
			if caller != "" {
				t.Errorf("a request admitted by its certificate has the caller %q", caller)
			}
			if after := strings.Count(r.log.String(), "accepted a call"); after != before {
				t.Error("a request admitted by its certificate was logged as a workload")
			}

			// A good token of a caller that is not on the list: refused, no caller.
			c := r.good()
			c.Subject = other
			got, caller, err = r.getCaller(nil, r.token(c))
			wantStatus(t, "caller not allowed", got, err, 403)
			if caller != "" {
				t.Errorf("a refused request reached a handler with the caller %q", caller)
			}
		})
	}
}

// What a refusal says of the caller it could not verify is named as claimed,
// so that no reader takes it for an identity; the identity of a token that was
// genuine and not allowed is not.
func TestARefusalNamesClaimedFieldsAsClaimed(t *testing.T) {
	for _, s := range servers {
		t.Run(s.name, func(t *testing.T) {
			r := newRigWith(t, tokenConfig("token"), s.serve)
			got, err := r.get(nil, r.issuer.Forged(t, r.good()))
			wantStatus(t, "forged", got, err, 401)
			logged := r.log.String()
			for _, want := range []string{"reason=signature", "claimed_iss=" + issuerURL, "claimed_sub=" + web} {
				if !strings.Contains(logged, want) {
					t.Errorf("the log lacks %q:\n%s", want, logged)
				}
			}
			for _, not := range []string{" issuer=", " subject="} {
				if strings.Contains(logged, not) {
					t.Errorf("the log of an unverified token has %q, which reads as an identity:\n%s", not, logged)
				}
			}
		})
	}
}

// A token that is malformed is not read for the log at all: its bytes are an
// unauthenticated caller's, up to the size of a header.
func TestAMalformedTokenIsNotReadForTheLog(t *testing.T) {
	enc := base64.RawURLEncoding.EncodeToString
	// A header with no kid, and a payload that names an issuer and a subject.
	malformed := enc([]byte(`{"alg":"ES256"}`)) + "." +
		enc([]byte(`{"iss":"https://evil.example.com","sub":"system:serviceaccount:evil:evil"}`)) + "." + enc([]byte("sig"))
	for _, s := range servers {
		t.Run(s.name, func(t *testing.T) {
			r := newRigWith(t, tokenConfig("token"), s.serve)
			for _, token := range []string{malformed, "not-a-token"} {
				got, err := r.get(nil, token)
				wantStatus(t, "malformed", got, err, 401)
			}
			logged := r.log.String()
			if !strings.Contains(logged, "reason=malformed") {
				t.Fatalf("no malformed refusal was logged:\n%s", logged)
			}
			for _, not := range []string{"claimed_", "evil"} {
				if strings.Contains(logged, not) {
					t.Errorf("the log of a malformed token has %q:\n%s", not, logged)
				}
			}
			if n := r.count("refused", "malformed"); n != 2 {
				t.Errorf("refused malformed = %d, want 2", n)
			}
		})
	}
}

// A header sent twice is refused as malformed on both listeners: the second
// listener does not take the first value and ignore the rest.
func TestADuplicatedHeaderIsRefusedOnBothListeners(t *testing.T) {
	for _, s := range servers {
		t.Run(s.name, func(t *testing.T) {
			r := newRigWith(t, tokenConfig("token"), s.serve)
			good := r.token(r.good())

			got, _, err := r.getCaller(nil, good)
			wantStatus(t, "one header", got, err, 200)
			got, _, err = r.getCaller(nil, good, good)
			wantStatus(t, "the same token twice", got, err, 401)
			got, _, err = r.getCaller(nil, good, "another")
			wantStatus(t, "a good token and another", got, err, 401)
			got, _, err = r.getCaller(nil, "another", good)
			wantStatus(t, "another and a good token", got, err, 401)
			if n := r.count("refused", "malformed"); n != 3 {
				t.Errorf("refused malformed = %d, want 3", n)
			}
		})
	}
}
