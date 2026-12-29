// Package peerauth decides which verified peers may call one service of the
// `urls` listener.
//
// The listener admits every account in `tls.peers`: the release's own `web`
// and `stat`, the prober, and whoever an operator added. That is the right
// width for UrlsService and the wrong one for LimitsService, which changes how
// many links a customer may create. This package narrows ONE service to a
// shorter list, without changing who reaches the listener.
//
// The identity is read the way the transport package reads it, and from the
// same place: the leaf certificate the TLS stack has ALREADY verified against
// the platform's trust bundle (`tls.Config.ClientAuth` is
// RequireAndVerifyClientCert), as a SPIFFE URI of the form
// spiffe://<trust domain>/ns/<namespace>/sa/<account>. Nothing a caller can
// write into a header, a body or a query is read, so nothing a caller can
// forge decides anything.
//
// A call that did not come over TLS has no certificate. On the listener without
// certificates the workload token's guard has already verified who the caller is
// and put it into the request context ([workloadtoken.CallerFrom]), and that is
// what is read here: the issuer and the subject of a token that verified, never
// the header. The two never mix: over TLS the certificate decides alone, as it
// always did, and without TLS the token does.
//
// It is two small pieces, because a Connect interceptor sees no TLS state and
// an HTTP middleware cannot answer in the caller's protocol:
//
//   - [Identify] wraps the HTTP handler and records, in the request context,
//     who the verified peer is, or why there is none;
//   - [Interceptor] wraps the Connect handler and refuses, with
//     permission_denied in the caller's own protocol (Connect, gRPC or
//     gRPC-Web), any call whose recorded peer is not on its list.
//
// An interceptor that finds nothing recorded refuses: mounting one without
// the other fails closed.
package peerauth

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"connectrpc.com/connect"

	"github.com/truvity/policy/transport"

	"github.com/truvity/url-shortener/internal/workloadtoken"
)

// Peer is an account, as `tls.peers` names it.
type Peer = transport.Peer

// Caller is an account as its workload token names it: an issuer and a subject.
type Caller = workloadtoken.Caller

type ctxKey struct{}

// result is what Identify records: the peer of a certificate, or the caller of
// a token, or the reason there is neither.
type result struct {
	peer   Peer
	caller *Caller
	err    error
}

// Identify records, for every request, the identity of the verified peer: that
// of its certificate, or, without TLS, that of the workload token its guard
// verified. trustDomain is `tls.trustDomain`: a certificate of another domain is
// no identity here.
//
// A request over cleartext that no guard admitted by a token (the listener's
// public side while the transport is permissive, or a transport that is off) has
// no peer. That is recorded, not skipped: [Interceptor] then refuses it.
func Identify(trustDomain string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, peerOf(r, trustDomain))))
		})
	}
}

func peerOf(r *http.Request, trustDomain string) result {
	if r.TLS == nil {
		if caller, ok := workloadtoken.CallerFrom(r.Context()); ok {
			return result{caller: &caller}
		}
		return result{err: errors.New("the connection is not authenticated")}
	}
	// VerifiedChains is set only for a chain the TLS stack verified against the
	// configured client CAs. PeerCertificates is deliberately not read: it is
	// what the peer SENT, verified or not.
	if len(r.TLS.VerifiedChains) == 0 || len(r.TLS.VerifiedChains[0]) == 0 {
		return result{err: errors.New("the peer presented no verified certificate")}
	}
	peer, err := identityOf(r.TLS.VerifiedChains[0][0], trustDomain)
	return result{peer: peer, err: err}
}

// Interceptor refuses, with permission_denied, every call whose verified peer
// is not in allowed, and every call known by its workload token whose issuer and
// subject are not one of callers. An empty list refuses everyone it is about,
// which is the right default for a service nobody has been granted. The refusal
// tells the caller nothing about the lists; the log says who was refused and why.
func Interceptor(allowed []Peer, log *slog.Logger, callers ...Caller) connect.Interceptor {
	return interceptor{allowed: slices.Clone(allowed), callers: slices.Clone(callers), log: log}
}

type interceptor struct {
	allowed []Peer
	callers []Caller
	log     *slog.Logger
}

func (i interceptor) check(ctx context.Context, procedure string) error {
	res, ok := ctx.Value(ctxKey{}).(result)
	if !ok {
		// Mounted without Identify: no identity was read, so there is none to admit.
		i.log.ErrorContext(ctx, "refused a call: the peer identity was not read",
			slog.String("procedure", procedure))
		return refusal()
	}
	if res.err != nil {
		i.log.WarnContext(ctx, "refused a call: no usable peer identity",
			slog.String("procedure", procedure), slog.String("reason", res.err.Error()))
		return refusal()
	}
	if res.caller != nil {
		if slices.Contains(i.callers, *res.caller) {
			return nil
		}
		i.log.WarnContext(ctx, "refused a call: the caller is not admitted to this service",
			slog.String("procedure", procedure),
			slog.String("issuer", res.caller.Issuer),
			slog.String("subject", res.caller.Subject))
		return refusal()
	}
	for _, p := range i.allowed {
		if p == res.peer {
			return nil
		}
	}
	i.log.WarnContext(ctx, "refused a call: the peer is not admitted to this service",
		slog.String("procedure", procedure),
		slog.String("namespace", res.peer.Namespace),
		slog.String("serviceAccount", res.peer.ServiceAccount))
	return refusal()
}

func refusal() error {
	return connect.NewError(connect.CodePermissionDenied, errors.New("the caller is not admitted to this service"))
}

func (i interceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		if err := i.check(ctx, req.Spec().Procedure); err != nil {
			return nil, err
		}
		return next(ctx, req)
	}
}

func (i interceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

func (i interceptor) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return func(ctx context.Context, conn connect.StreamingHandlerConn) error {
		if err := i.check(ctx, conn.Spec().Procedure); err != nil {
			return err
		}
		return next(ctx, conn)
	}
}

// identityOf reads the account out of a verified leaf, by the rules of
// transport.Identity (which keeps its own reader private, so the rules are
// restated here and each is tested): a leaf is not a certificate
// authority and may not sign, it carries exactly one URI name, that name is a
// SPIFFE one in the trust domain, and its path names a namespace and an account.
func identityOf(leaf *x509.Certificate, trustDomain string) (Peer, error) {
	if leaf.IsCA {
		return Peer{}, errors.New("the peer's certificate is a certificate authority, not a workload identity")
	}
	if leaf.KeyUsage&(x509.KeyUsageCertSign|x509.KeyUsageCRLSign) != 0 {
		return Peer{}, errors.New("the peer's certificate may sign certificates, which a workload identity may not")
	}
	if len(leaf.URIs) != 1 {
		return Peer{}, fmt.Errorf("the peer's certificate carries %d URI names, and an identity is exactly one", len(leaf.URIs))
	}
	u := leaf.URIs[0]
	if u.Scheme != "spiffe" {
		return Peer{}, fmt.Errorf("the peer's certificate carries no identity: %q is not a spiffe URI", u.String())
	}
	if trustDomain == "" || u.Host != trustDomain {
		return Peer{}, fmt.Errorf("the peer's identity belongs to trust domain %q, not %q", u.Host, trustDomain)
	}
	return parsePath(u)
}

func parsePath(u *url.URL) (Peer, error) {
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if len(parts) != 4 || parts[0] != "ns" || parts[2] != "sa" {
		return Peer{}, fmt.Errorf("the peer's identity %q does not name a namespace and an account", u.String())
	}
	if parts[1] == "" || parts[3] == "" {
		return Peer{}, fmt.Errorf("the peer's identity %q names an empty namespace or account", u.String())
	}
	return Peer{Namespace: parts[1], ServiceAccount: parts[3]}, nil
}
