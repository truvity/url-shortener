// Package workloadtoken lets a caller of the PEER listener (the authenticated
// one: `tls.address` while the transport is permissive, the ordinary port
// while it is strict) prove who it is with a cloud-issued JWT, such as an EKS
// projected ServiceAccount token, in the `Workload-Token` header.
//
// The token has ONE audience, this service's own, and its subject is
// `system:serviceaccount:<namespace>:<account>`. It is checked IN this process:
// there is no sidecar. The public listener is not touched: it stays anonymous.
//
// Two pieces, with the seam between them kept small on purpose:
//
//   - a [Verifier] turns a raw token into a [jwks.Result] or a [jwks.Error].
//     It is atoom's `socket/jwks` verifier, built by [NewVerifier] from the
//     configuration, and it owns everything about the token itself: the
//     signature against the issuer's keys, the algorithm, the `typ`, the
//     audience, the time bounds and the lifetime cap;
//   - a [Guard] decides what the claims mean HERE: whether the (issuer,
//     subject) pair is an allowed caller, how that combines with the client
//     certificate in `dual`, what is logged and counted, and what the caller is
//     told.
package workloadtoken

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/truvity/atoom/socket/jwks"

	"github.com/truvity/url-shortener/internal/config"
)

// Header is the request header a workload token travels in. It is fixed: not
// configurable, so that every caller and every receiver agree without asking.
const Header = "Workload-Token"

// Verifier verifies the token a request carries in the named header (the bare
// token, or "Bearer <token>"). It is the one place the signature, the
// algorithm, the audience and the time bounds are decided, and it refuses with
// a [jwks.Error], found with errors.Is, anything it cannot vouch for. A header
// that is absent or empty is [jwks.ErrNoToken], which is not
// [jwks.ErrMalformed]: it is what lets `dual` fall back to the certificate.
// *jwks.Verifier is one.
type Verifier interface {
	VerifyRequest(r *http.Request, header string, opts ...jwks.VerifyOption) (jwks.Result, error)
}

// Prefetcher is a Verifier that can fetch its issuers' keys ahead of the first
// request, so that an unreachable issuer is found at start-up rather than by a
// caller. *jwks.Verifier is one: its New fetches nothing.
type Prefetcher interface {
	Prefetch(ctx context.Context) error
}

// ErrNoVerifier says the configuration asks for a guard without a verifier. It
// is a start-up error, never a request's.
var ErrNoVerifier = errors.New("no workload token verifier")

// Reason is the fixed word of a refusal, the `reason` of the counter and of the
// log line; "error" for anything that is not a [jwks.Error].
func Reason(err error) string {
	var e jwks.Error
	if errors.As(err, &e) {
		return string(e)
	}
	return "error"
}

// NewVerifier builds the production verifier for a configuration that Validate
// accepted; nil, nil when the mode is off. ctx bounds the fetches of the
// issuers' keys, so it is the process's, not a start-up step's. The keys are
// not fetched here: the first request that needs them fetches them, and Setup
// calls Prefetch to find an unreachable issuer at start-up.
func NewVerifier(ctx context.Context, cfg config.WorkloadToken) (Verifier, error) {
	return NewVerifierWith(ctx, cfg, nil)
}

// NewVerifierWith is NewVerifier with a hook that may adjust the options of
// the verifier before it is built, which is what a test uses to trust the
// certificate of its own key server. Nothing in a release passes one.
func NewVerifierWith(ctx context.Context, cfg config.WorkloadToken, adjust func(*jwks.Options)) (Verifier, error) {
	if !cfg.Enabled() {
		return nil, nil
	}
	o, err := options(cfg)
	if err != nil {
		return nil, err
	}
	if adjust != nil {
		adjust(&o)
	}
	v, err := jwks.New(ctx, o)
	if err != nil {
		return nil, fmt.Errorf("workload token verifier: %w", err)
	}
	return v, nil
}

// options is the profile of this service in the words of jwks: ONE audience,
// matched exactly (a token that names ours and another is refused), and per
// issuer the algorithms, the `typ` headers and the cap on exp - iat that the
// configuration names, or their defaults.
func options(cfg config.WorkloadToken) (jwks.Options, error) {
	o := jwks.Options{Profile: jwks.Profile{Audiences: []string{cfg.Audience}, Audience: jwks.AudienceExact}}
	for n, i := range cfg.Issuers {
		is := jwks.Issuer{
			Name:        i.Issuer,
			JWKSURI:     i.JWKSURL,
			MaxLifetime: time.Duration(i.Lifetime()) * time.Second,
		}
		for _, a := range i.AlgorithmList() {
			is.Algorithms = append(is.Algorithms, jwks.Algorithm(a))
		}
		for _, ty := range i.TypeList() {
			switch ty {
			case config.TypeAbsent:
				is.Types = append(is.Types, jwks.TypeAbsent)
			case config.TypeJWT:
				is.Types = append(is.Types, jwks.TypeJWT)
			case config.TypeATJWT:
				is.Types = append(is.Types, jwks.TypeATJWT)
			default:
				return jwks.Options{}, fmt.Errorf("workloadToken.issuers[%d].types: %q is not absent, JWT or at+jwt", n, ty)
			}
		}
		o.Issuers = append(o.Issuers, is)
	}
	return o, nil
}
