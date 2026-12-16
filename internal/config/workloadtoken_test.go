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
