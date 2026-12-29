package config_test

import (
	"strings"
	"testing"

	"github.com/truvity/policy/transport"

	"github.com/truvity/url-shortener/internal/config"
)

// The cap on exp - iat: zero means the default, so the refusal says what IS
// accepted, not that zero is outside the range.
func TestMaxLifetimeSecondsRefusalSaysWhatIsAccepted(t *testing.T) {
	block := func(seconds int) config.WorkloadToken {
		return config.WorkloadToken{
			Mode:       config.WorkloadTokenDual,
			Audience:   "url-shortener-peer",
			OwnSubject: "system:serviceaccount:shop:shop-urls",
			Issuers:    []config.WorkloadTokenIssuer{{Issuer: "https://issuer.example.com", MaxLifetimeSeconds: seconds}},
			Callers:    []config.WorkloadTokenCaller{{Issuer: "https://issuer.example.com", Subject: "system:serviceaccount:shop:shop-web"}},
		}
	}
	for _, ok := range []int{0, 1, 600, config.MaxLifetimeSecondsLimit} {
		if err := block(ok).Validate(transport.Strict); err != nil {
			t.Errorf("maxLifetimeSeconds %d was refused: %v", ok, err)
		}
	}
	for _, bad := range []int{-1, config.MaxLifetimeSecondsLimit + 1} {
		err := block(bad).Validate(transport.Strict)
		if err == nil || !strings.Contains(err.Error(), "is not 0 (the default, 300) or 1..86400") {
			t.Errorf("maxLifetimeSeconds %d: %v, want a refusal that names 0 (the default, 300) or 1..86400", bad, err)
		}
	}
}

// noCertificateBlock is a component without a certificate: no `tls` block, and
// a peer listener that admits by token.
const noCertificateBlock = `workloadToken:
  mode: token
  peerAddress: ":8444"
  audience: url-shortener-peer
  ownSubject: system:serviceaccount:shop:shop-urls
  issuers:
    - issuer: https://issuer.example.com
  callers:
    - issuer: https://issuer.example.com
      subject: system:serviceaccount:shop:shop-web
    - issuer: https://issuer.example.com
      subject: system:serviceaccount:shop:shop-stat
`

const noCertificateLimits = `limits:
  callers:
    - issuer: https://issuer.example.com
      subject: system:serviceaccount:shop:shop-web
`

func TestAPeerListenerNeedsNoCertificate(t *testing.T) {
	const path = "testdata/urls-peer-address.yaml"
	writeFixture(t, path, urlsBase+noCertificateBlock+noCertificateLimits)
	cfg, err := config.LoadUrls(path)
	if err != nil {
		t.Fatal(err)
	}
	web := config.WorkloadTokenCaller{Issuer: "https://issuer.example.com", Subject: "system:serviceaccount:shop:shop-web"}
	if cfg.WorkloadToken.PeerAddress != ":8444" || len(cfg.Limits.Callers) != 1 || cfg.Limits.Callers[0] != web {
		t.Errorf("the block did not decode: %+v, %+v", cfg.WorkloadToken, cfg.Limits)
	}
	// Beside a certificate, either mode may have the listener.
	for _, mode := range []string{"dual", "token"} {
		withPeer := strings.Replace(workloadTokenBlock, "  mode: dual\n", "  mode: "+mode+"\n  peerAddress: \":8444\"\n", 1)
		writeFixture(t, path, urlsBase+withPeer)
		if _, err := config.LoadUrls(path); err != nil {
			t.Errorf("mode %s with a certificate and a peer listener: %v", mode, err)
		}
	}
}

// Without a certificate the token is all there is, so everything that would
// leave the listener open, or closed to everybody, is refused at start-up.
func TestAPeerListenerIsRefusedWhereNothingWouldGuardIt(t *testing.T) {
	const path = "testdata/urls-peer-address-bad.yaml"
	replace := func(old, new string) string {
		if !strings.Contains(noCertificateBlock, old) {
			t.Fatalf("the base block lacks %q", old)
		}
		return strings.Replace(noCertificateBlock, old, new, 1)
	}
	for name, tc := range map[string]struct{ body, want string }{
		"mode off":              {replace("mode: token", "mode: \"off\""), "peerAddress needs workloadToken.mode"},
		"no mode":               {replace("  mode: token\n", ""), "peerAddress needs workloadToken.mode"},
		"dual, no certificate":  {replace("mode: token", "mode: dual"), "the mode is token"},
		"no peer listener":      {replace("  peerAddress: \":8444\"\n", ""), "there is no peer listener to guard"},
		"no audience":           {replace("  audience: url-shortener-peer\n", ""), "audience"},
		"no callers":            {strings.Split(noCertificateBlock, "  callers:")[0] + "  callers: []\n", "callers"},
		"not an address":        {replace("\":8444\"", "somewhere"), "peerAddress"},
		"a limits caller extra": {noCertificateBlock + strings.Replace(noCertificateLimits, "shop-web", "shop-other", 1), "limits.callers[0]"},
		"limits callers alone":  {noCertificateLimits, "limits.callers needs"},
	} {
		t.Run(name, func(t *testing.T) {
			writeFixture(t, path, urlsBase+tc.body)
			_, err := config.LoadUrls(path)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%v, want a refusal that says %q", err, tc.want)
			}
		})
	}
}

// Sending a token in cleartext is said, never inferred, and there has to be one.
func TestTheProberSendsOverPlainHTTPOnlyWhenTold(t *testing.T) {
	const path = "testdata/prober-plain-http.yaml"
	base := "probes:\n  address: \":7070\"\ninterval: 10s\nurls:\n  address: http://urls:8444\nredirect:\n  address: http://redirect:8444\nworkloadToken:\n"
	for body, want := range map[string]bool{
		"  tokenFile: /var/run/workload-token/token\n":                    false,
		"  tokenFile: /var/run/workload-token/token\n  plainHTTP: true\n": true,
	} {
		writeFixture(t, path, base+body)
		cfg, err := config.LoadProber(path)
		if err != nil || cfg.WorkloadToken.PlainHTTP != want {
			t.Errorf("%q: %v, plainHTTP %v, want %v", body, err, cfg.WorkloadToken.PlainHTTP, want)
		}
	}
	writeFixture(t, path, base+"  plainHTTP: true\n")
	if _, err := config.LoadProber(path); err == nil {
		t.Error("plainHTTP without a token file was accepted")
	}
}
