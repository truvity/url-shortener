package config

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/truvity/policy/transport"
)

// The modes of `workloadToken.mode`.
const (
	// WorkloadTokenOff is today's behaviour, and the default: the peer
	// listener admits what `tls.peers` admits and reads no header.
	WorkloadTokenOff = "off"
	// WorkloadTokenDual admits a request when EITHER its client certificate
	// passed the `tls.peers` check OR it carries a valid workload token from
	// an allowed caller.
	WorkloadTokenDual = "dual"
	// WorkloadTokenToken admits only a request that carries a valid workload
	// token from an allowed caller.
	WorkloadTokenToken = "token"
)

const (
	// DefaultMaxLifetimeSeconds caps exp - iat of a token when an issuer
	// names no cap of its own. A cluster issuer's projected tokens usually
	// need more (600 is what the chart's prober asks for).
	DefaultMaxLifetimeSeconds = 300
	// MaxLifetimeSecondsLimit is the largest cap a configuration may name.
	MaxLifetimeSecondsLimit = 86400

	serviceAccountPrefix = "system:serviceaccount:"
)

// DefaultAlgorithms are what an issuer that names none is verified with.
var DefaultAlgorithms = []string{"RS256"}

type (
	// WorkloadToken lets a caller of the PEER (authenticated) listener prove
	// who it is with a cloud-issued JWT, such as a projected ServiceAccount
	// token, in the `Workload-Token` header. The token has ONE audience, this
	// service's own, and its subject is `system:serviceaccount:<ns>:<sa>`.
	// The public listener is not affected: it stays anonymous.
	WorkloadToken struct {
		// Mode is `off` (the default), `dual` or `token`.
		Mode string `json:"mode"`
		// Audience is the one audience a token must carry.
		Audience string `json:"audience"`
		// OwnSubject is the subject of THIS component's own ServiceAccount,
		// which the chart derives. A token of it is refused as a caller:
		// a component must not admit itself.
		OwnSubject string `json:"ownSubject"`
		// Issuers are the token issuers trusted.
		Issuers []WorkloadTokenIssuer `json:"issuers"`
		// Callers are the (issuer, subject) pairs admitted. Exact, no
		// wildcards: an EKS subject carries no cluster, so the issuer is
		// half of the identity.
		Callers []WorkloadTokenCaller `json:"callers"`
		// PeerAddress is a SECOND listener for the same callers: plain HTTP,
		// admitting by a workload token only, whatever Mode is. It is what
		// makes a component reachable by its peers without a certificate.
		// Empty serves none.
		PeerAddress string `json:"peerAddress"`
	}

	// WorkloadTokenIssuer is one issuer a token may come from.
	WorkloadTokenIssuer struct {
		// Issuer is the `iss` claim, an https URL, matched exactly.
		Issuer string `json:"issuer"`
		// JWKSURL is where the issuer's keys are. Empty means the
		// verifier discovers it from the issuer's own metadata.
		JWKSURL string `json:"jwksURL"`
		// Algorithms are the signature algorithms accepted from this issuer:
		// RS256, ES256 or ES384. Empty means RS256.
		Algorithms []string `json:"algorithms"`
		// MaxLifetimeSeconds caps exp - iat. Zero means 300.
		MaxLifetimeSeconds int `json:"maxLifetimeSeconds"`
		// Types are the `typ` headers accepted from this issuer: `absent`
		// (no typ header), `JWT` or `at+jwt`. Empty means all three
		// ([DefaultTypes]); a list that names some accepts only those.
		Types []string `json:"types"`
	}

	// WorkloadTokenCaller is one admitted caller.
	WorkloadTokenCaller struct {
		Issuer  string `json:"issuer"`
		Subject string `json:"subject"`
	}

	// ProberWorkloadToken is how the prober gets the token it sends.
	ProberWorkloadToken struct {
		// TokenFile is read afresh for every request, so a rotated
		// (projected) token is picked up without a restart.
		TokenFile string `json:"tokenFile"`
		// PlainHTTP also sends the token to the configured addresses when they
		// are http: the peer listener of a release without certificates. False
		// (the default) sends it to https only.
		PlainHTTP bool `json:"plainHTTP"`
	}
)

// Enabled reports whether the mode is anything but off.
func (w WorkloadToken) Enabled() bool {
	return w.Mode != "" && w.Mode != WorkloadTokenOff
}

// Lifetime is the cap on exp - iat, in seconds, for this issuer.
func (i WorkloadTokenIssuer) Lifetime() int {
	if i.MaxLifetimeSeconds <= 0 {
		return DefaultMaxLifetimeSeconds
	}
	return i.MaxLifetimeSeconds
}

// AlgorithmList is the algorithms accepted from this issuer.
func (i WorkloadTokenIssuer) AlgorithmList() []string {
	if len(i.Algorithms) == 0 {
		return DefaultAlgorithms
	}
	return i.Algorithms
}

// TypeAbsent, TypeJWT and TypeATJWT are the values of an issuer's `types`.
const (
	TypeAbsent = "absent"
	TypeJWT    = "JWT"
	TypeATJWT  = "at+jwt"
)

// DefaultTypes are the `typ` headers accepted from an issuer that names none:
// issuers differ in what they write, and all three name a plain JWT.
var DefaultTypes = []string{TypeAbsent, TypeJWT, TypeATJWT}

// TypeList is the `typ` headers accepted from this issuer.
func (i WorkloadTokenIssuer) TypeList() []string {
	if len(i.Types) == 0 {
		return DefaultTypes
	}
	return i.Types
}

// ParseSubject splits `system:serviceaccount:<ns>:<sa>`.
func ParseSubject(sub string) (namespace, account string, err error) {
	rest, ok := strings.CutPrefix(sub, serviceAccountPrefix)
	if !ok {
		return "", "", fmt.Errorf("%q is not a ServiceAccount subject (system:serviceaccount:<namespace>:<account>)", sub)
	}
	parts := strings.Split(rest, ":")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", fmt.Errorf("%q is not a ServiceAccount subject (system:serviceaccount:<namespace>:<account>)", sub)
	}
	if strings.ContainsAny(sub, "*?") {
		return "", "", fmt.Errorf("%q has a wildcard; a caller is named exactly", sub)
	}
	return parts[0], parts[1], nil
}

// Validate refuses a workload-token block that would start a service which
// cannot do what the file says, or that admits more than it should. tlsMode is
// the component's `tls.mode`: with the transport off the only peer listener is
// the one PeerAddress names, and it admits by token alone, so the mode has to
// say so.
func (w WorkloadToken) Validate(tlsMode transport.Mode) error {
	switch w.Mode {
	case "", WorkloadTokenOff:
		if w.PeerAddress != "" {
			return errors.New("workloadToken.peerAddress needs workloadToken.mode dual or token: that listener admits by a workload token only, and with the mode off nothing verifies one")
		}
		return nil
	case WorkloadTokenDual, WorkloadTokenToken:
	default:
		return fmt.Errorf("workloadToken.mode %q is not off, dual or token", w.Mode)
	}
	var errs []error
	if tlsMode == "" || tlsMode == transport.Off {
		if w.PeerAddress == "" {
			return fmt.Errorf("workloadToken.mode %q needs tls.mode permissive or strict, or workloadToken.peerAddress: with neither there is no peer listener to guard", w.Mode)
		}
		if w.Mode != WorkloadTokenToken {
			errs = append(errs, fmt.Errorf("workloadToken.mode %q needs tls.mode permissive or strict: with the transport off no caller has a certificate, and the mode is token", w.Mode))
		}
	}
	if w.Audience == "" {
		errs = append(errs, errors.New("workloadToken.audience is required once the mode is not off"))
	}
	if len(w.Issuers) == 0 {
		errs = append(errs, errors.New("workloadToken.issuers needs at least one issuer once the mode is not off"))
	}
	if len(w.Callers) == 0 {
		errs = append(errs, errors.New("workloadToken.callers needs at least one caller once the mode is not off: an empty list admits no one"))
	}
	issuers := map[string]bool{}
	for n, i := range w.Issuers {
		if err := checkHTTPS(i.Issuer); err != nil {
			errs = append(errs, fmt.Errorf("workloadToken.issuers[%d].issuer: %w", n, err))
		}
		if issuers[i.Issuer] {
			errs = append(errs, fmt.Errorf("workloadToken.issuers[%d]: %q is listed twice", n, i.Issuer))
		}
		issuers[i.Issuer] = true
		if i.JWKSURL != "" {
			if err := checkHTTPS(i.JWKSURL); err != nil {
				errs = append(errs, fmt.Errorf("workloadToken.issuers[%d].jwksURL: %w", n, err))
			}
		}
		for _, a := range i.Algorithms {
			switch a {
			case "RS256", "ES256", "ES384":
			default:
				errs = append(errs, fmt.Errorf("workloadToken.issuers[%d].algorithms: %q is not RS256, ES256 or ES384", n, a))
			}
		}
		for _, ty := range i.Types {
			switch ty {
			case TypeAbsent, TypeJWT, TypeATJWT:
			default:
				errs = append(errs, fmt.Errorf("workloadToken.issuers[%d].types: %q is not absent, JWT or at+jwt", n, ty))
			}
		}
		if i.MaxLifetimeSeconds < 0 || i.MaxLifetimeSeconds > MaxLifetimeSecondsLimit {
			errs = append(errs, fmt.Errorf("workloadToken.issuers[%d].maxLifetimeSeconds %d is not 0 (the default, %d) or 1..%d", n, i.MaxLifetimeSeconds, DefaultMaxLifetimeSeconds, MaxLifetimeSecondsLimit))
		}
	}
	if w.OwnSubject == "" {
		errs = append(errs, errors.New("workloadToken.ownSubject is required once the mode is not off: it is what keeps a component from admitting itself"))
	} else if _, _, err := ParseSubject(w.OwnSubject); err != nil {
		errs = append(errs, fmt.Errorf("workloadToken.ownSubject: %w", err))
	}
	seen := map[WorkloadTokenCaller]bool{}
	for n, c := range w.Callers {
		if !issuers[c.Issuer] {
			errs = append(errs, fmt.Errorf("workloadToken.callers[%d]: issuer %q is not one of workloadToken.issuers", n, c.Issuer))
		}
		_, account, err := ParseSubject(c.Subject)
		if err != nil {
			errs = append(errs, fmt.Errorf("workloadToken.callers[%d].subject: %w", n, err))
			continue
		}
		if seen[c] {
			errs = append(errs, fmt.Errorf("workloadToken.callers[%d]: %q of %q is listed twice", n, c.Subject, c.Issuer))
		}
		seen[c] = true
		if c.Subject == w.OwnSubject {
			errs = append(errs, fmt.Errorf("workloadToken.callers[%d]: %q is this component's own ServiceAccount", n, c.Subject))
		}
		if account == "default" {
			errs = append(errs, fmt.Errorf("workloadToken.callers[%d]: %q is a namespace's default ServiceAccount, which every pod without an account of its own runs as", n, c.Subject))
		}
	}
	return errors.Join(errs...)
}

// validateLimits refuses a caller of LimitsService that the listener would not
// admit in the first place: such an entry is a mistake in one of the two lists,
// and says so at start-up instead of as a refused call.
func (w WorkloadToken) validateLimits(l Limits) error {
	var errs []error
	for n, c := range l.Callers {
		if w.PeerAddress == "" {
			return errors.New("limits.callers needs workloadToken.peerAddress: a caller is known by its token only on that listener")
		}
		if !slices.Contains(w.Callers, c) {
			errs = append(errs, fmt.Errorf("limits.callers[%d]: %q of %q is not one of workloadToken.callers", n, c.Subject, c.Issuer))
		}
	}
	return errors.Join(errs...)
}

func checkHTTPS(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%q is not a URL", raw)
	}
	if u.Scheme != "https" || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return fmt.Errorf("%q is not a plain https URL", raw)
	}
	return nil
}
