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
//   - a [Verifier] turns a raw token into [Claims] or a typed error. It owns
//     everything about the token itself: the signature against the issuer's
//     keys, the algorithm, the audience, the time bounds and the lifetime cap;
//   - a [Guard] decides what the claims mean HERE: whether the (issuer,
//     subject) pair is an allowed caller, how that combines with the client
//     certificate in `dual`, what is logged and counted, and what the caller is
//     told.
//
// The types here MIRROR atoom's `socket/jwks` (atoom v0.18.0): [Verifier] is
// the part of its *Verifier this service calls, [Result], [Claims] and the
// [Error] words are its own, spelled the same. The swap is therefore a version
// bump and the body of [NewVerifier]; nothing else in this service names a
// type of this file.
//
// TODO(atoom v0.18.0): build the production verifier there, from the
// configuration, with
//
//	jwks.New(ctx, jwks.Options{
//		Profile: jwks.Profile{Audiences: []string{cfg.Audience}, Audience: jwks.AudienceExact,
//			Types: []string{jwks.TypeAbsent}, // a ServiceAccount token has no typ
//			Algorithms: ..., MaxLifetime: ...},  // issuers[].types, when set, becomes Issuer.Types
//		Issuers: []jwks.Issuer{{Name: i.Issuer, JWKSURI: i.JWKSURL, Algorithms: ..., MaxLifetime: ...}, ...},
//	})
//
// and delete this file's [Error] block in favour of jwks.Error. Until then
// [NewVerifier] returns [ErrNoVerifier] for any mode but off, so a release
// configured for it fails at start-up instead of running with a stand-in. The
// stand-in in package workloadtokentest exists for this package's tests and
// nothing else.
package workloadtoken

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/truvity/url-shortener/internal/config"
)

// Header is the request header a workload token travels in. It is fixed: not
// configurable, so that every caller and every receiver agree without asking.
const Header = "Workload-Token"

// Claims are the standard claims of a verified token. A claim the token does
// not carry is the zero value. (Mirrors jwks.Claims.)
type Claims struct {
	Issuer    string
	Subject   string
	Audience  []string
	ID        string
	IssuedAt  time.Time
	ExpiresAt time.Time
	NotBefore time.Time
}

// Result is a verified token. Issuer is the configured issuer that matched.
// (Mirrors jwks.Result, without the raw claims this service does not read.)
type Result struct {
	Issuer string
	Claims Claims
}

// Verifier verifies the token a request carries in the named header (the bare
// token, or "Bearer <token>"). It is the one place the signature, the
// algorithm, the audience and the time bounds are decided, and it refuses with
// one of the [Error] words, found with errors.Is, anything it cannot vouch for.
// A header that is absent or empty is [ErrNoToken], which is not [ErrMalformed]:
// it is what lets `dual` fall back to the certificate. (Mirrors the
// VerifyRequest method of jwks.Verifier.)
type Verifier interface {
	VerifyRequest(r *http.Request, header string) (Result, error)
}

// Prefetcher is a Verifier that can fetch its issuers' keys ahead of the first
// request, so that an unreachable issuer is found at start-up rather than by a
// caller. (Mirrors jwks.Verifier.Prefetch, which fetches and does not construct:
// New makes no request.)
type Prefetcher interface {
	Prefetch(ctx context.Context) error
}

// Error is the refusal of a token: a fixed word for the log and the counter,
// never the token. (Mirrors jwks.Error and its words.)
type Error string

func (e Error) Error() string { return string(e) }

// The refusals. The first group is the verifier's own, the same words as
// atoom's; ErrCaller is the guard's, as atoom's middleware answers it.
const (
	ErrNoToken     Error = "no_token"
	ErrMalformed   Error = "malformed"
	ErrAlgorithm   Error = "algorithm"
	ErrType        Error = "typ"
	ErrIssuer      Error = "issuer"
	ErrKeys        Error = "keys"
	ErrKid         Error = "kid"
	ErrSignature   Error = "signature"
	ErrAudience    Error = "audience"
	ErrClaims      Error = "claims"
	ErrExpired     Error = "expired"
	ErrNotYetValid Error = "not_yet_valid"
	ErrLifetime    Error = "lifetime"
	ErrIDToken     Error = "id_token"
	// ErrCaller: the token is good and its (issuer, subject) is not an
	// allowed caller (answered 403).
	ErrCaller Error = "caller"
)

// ErrNoVerifier says the configuration asks for a verifier this build does not
// have. It is a start-up error, never a request's.
var ErrNoVerifier = errors.New("no workload token verifier is wired into this build")

// Reason is the fixed word of a refusal, the `reason` of the counter and of the
// log line; "error" for anything that is not an [Error].
func Reason(err error) string {
	var e Error
	if errors.As(err, &e) {
		return string(e)
	}
	return "error"
}

// NewVerifier builds the production verifier for a configuration; nil, nil
// when the mode is off.
//
// TODO(atoom v0.18.0): see the package comment. Its New does not fetch; Setup
// calls Prefetch.
func NewVerifier(cfg config.WorkloadToken) (Verifier, error) {
	if !cfg.Enabled() {
		return nil, nil
	}
	return nil, ErrNoVerifier
}
