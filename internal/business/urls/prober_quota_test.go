package urls

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/truvity/policy/transport"

	"github.com/truvity/url-shortener/internal/audit"
	"github.com/truvity/url-shortener/internal/business/admission"
	"github.com/truvity/url-shortener/internal/config"
	"github.com/truvity/url-shortener/internal/workloadtoken"
)

// The release's own prober is not counted: the counter is not asked for its
// create. Every other call is, whatever it claims of itself.
func TestOnlyTheVerifiedProberIsNotCounted(t *testing.T) {
	const (
		issuer  = "https://issuer.example.com"
		subject = "system:serviceaccount:ns:example-prober"
	)
	quotaBlock := config.Quota{
		Mode:         "on",
		Prober:       &transport.Peer{Namespace: "ns", ServiceAccount: "example-prober"},
		ProberCaller: &config.WorkloadTokenCaller{Issuer: issuer, Subject: subject},
	}
	cert := func(id string, verified bool) *tls.ConnectionState {
		u, err := url.Parse(id)
		if err != nil {
			t.Fatal(err)
		}
		leaf := &x509.Certificate{URIs: []*url.URL{u}}
		state := &tls.ConnectionState{PeerCertificates: []*x509.Certificate{leaf}}
		if verified {
			state.VerifiedChains = [][]*x509.Certificate{{leaf}}
		}
		return state
	}
	const proberCert = "spiffe://example.internal/ns/ns/sa/example-prober"

	for name, tc := range map[string]struct {
		token   *workloadtoken.Caller
		state   *tls.ConnectionState
		header  http.Header
		counted bool
	}{
		"the prober's token":                         {token: &workloadtoken.Caller{Issuer: issuer, Subject: subject}},
		"the prober's certificate":                   {state: cert(proberCert, true)},
		"no identity":                                {counted: true},
		"TLS with no certificate":                    {state: &tls.ConnectionState{}, counted: true},
		"a certificate that is not verified":         {state: cert(proberCert, false), counted: true},
		"another account's token":                    {token: &workloadtoken.Caller{Issuer: issuer, Subject: "system:serviceaccount:ns:example-web"}, counted: true},
		"another account's certificate":              {state: cert("spiffe://example.internal/ns/ns/sa/example-web", true), counted: true},
		"the same account name in another namespace": {state: cert("spiffe://example.internal/ns/other/sa/example-prober", true), counted: true},
		"the same subject of another issuer":         {token: &workloadtoken.Caller{Issuer: "https://other.example.com", Subject: subject}, counted: true},
		"the public listener, claiming to be the prober": {header: http.Header{
			"Workload-Token": {"anything"},
			"X-Caller":       {audit.CallerProber},
		}, counted: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeAdmitter{decision: admission.Decision{Outcome: admission.Admitted}}
			h := New(quiet(), nil, "urls", nil, WithAdmission(f))
			served := audit.MarkProber(audit.QuotaProberOf(quotaBlock), http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				if err := h.admitCreate(r.Context(), "0190a0a0-0000-7000-8000-00000000000a", false); err != nil {
					t.Errorf("refused: %v", err)
				}
			}))

			req := httptest.NewRequest(http.MethodPost, "/", nil)
			req.TLS = tc.state
			for k, v := range tc.header {
				req.Header[k] = v
			}
			if tc.token != nil {
				req = req.WithContext(workloadtoken.WithCaller(req.Context(), *tc.token))
			}
			served.ServeHTTP(httptest.NewRecorder(), req)

			want := 0
			if tc.counted {
				want = 1
			}
			if len(f.asked) != want {
				t.Errorf("the counter was asked %d times, want %d", len(f.asked), want)
			}
		})
	}
}
