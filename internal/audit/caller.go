package audit

import (
	"context"
	"crypto/tls"
	"net/http"
	"strings"

	"github.com/truvity/audit/emitter"
	"github.com/truvity/policy/transport"

	"github.com/truvity/url-shortener/internal/config"
	"github.com/truvity/url-shortener/internal/workloadtoken"
)

// The callers a record can name. A caller is a name the transport or a verified workload token gave, never an address and never
// text a request carried.
const (
	// CallerProber is a call whose verified identity is the release's prober account: recorded, never metered.
	CallerProber = "prober"
	// CallerUnknown is a call nobody was verified for: the cleartext listener, which the public route reaches.
	CallerUnknown = "unknown"
)

type callerKey struct{}

// WithCaller returns ctx carrying the caller of the call being served.
func WithCaller(ctx context.Context, caller string) context.Context {
	return context.WithValue(ctx, callerKey{}, caller)
}

// CallerFrom is the caller of the call being served, or unknown.
func CallerFrom(ctx context.Context) string {
	if c, ok := ctx.Value(callerKey{}).(string); ok && c != "" {
		return c
	}
	return CallerUnknown
}

// Prober is the release's prober account, as each of the two identities names it. Either may be nil.
type Prober struct {
	Peer   *transport.Peer
	Caller *config.WorkloadTokenCaller
}

// ProberOf is the prober a component's audit block names.
func ProberOf(cfg config.Audit) Prober { return Prober{Peer: cfg.Prober, Caller: cfg.ProberCaller} }

// QuotaProberOf is the prober a component's quota block names. It is read apart from the audit block's, so that the link quota
// knows the prober also while audit is off.
func QuotaProberOf(cfg config.Quota) Prober {
	return Prober{Peer: cfg.Prober, Caller: cfg.ProberCaller}
}

type fromProberKey struct{}

// FromProber says whether [MarkProber] found the call being served to be the release's prober's.
func FromProber(ctx context.Context) bool {
	marked, _ := ctx.Value(fromProberKey{}).(bool)
	return marked
}

// MarkProber marks each call whose verified identity is prober's, as [Prober.Of] decides it. A certificate counts only when the
// TLS stack verified its chain. It goes behind the workload token's guard, whose caller it reads, and leaves the caller a record
// names (see [Middleware]) as it is.
func MarkProber(prober Prober, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		verified := r.TLS == nil || len(r.TLS.VerifiedChains) > 0
		if verified && prober.Of(r.Context(), r.TLS) == CallerProber {
			r = r.WithContext(context.WithValue(r.Context(), fromProberKey{}, true))
		}
		next.ServeHTTP(w, r)
	})
}

// Of names the caller of one call. Over TLS it is what the certificate names, as [CallerOf] reads it. Without TLS it is the
// caller the workload token's guard verified and put into ctx, so the guard runs BEFORE this; a call that no guard admitted by a
// token, which is every call of the public listener, is unknown.
func (p Prober) Of(ctx context.Context, state *tls.ConnectionState) string {
	if state != nil {
		return CallerOf(state, p.Peer)
	}
	c, ok := workloadtoken.CallerFrom(ctx)
	if !ok {
		return CallerUnknown
	}
	if p.Caller != nil && c.Issuer == p.Caller.Issuer && c.Subject == p.Caller.Subject {
		return CallerProber
	}
	_, account, err := config.ParseSubject(c.Subject)
	if err != nil {
		return CallerUnknown
	}
	return named(account)
}

// CallerOf names the caller of a connection from the identity its peer presented: prober when it is the release's prober
// account, the account's name for another admitted peer, and unknown for a connection with no identity (cleartext, or no client
// certificate). The listener's own check (policy's transport: the chain, the trust domain and the allow-list) admitted the
// certificate before any request is read, so its one spiffe name is the identity.
func CallerOf(state *tls.ConnectionState, prober *transport.Peer) string {
	if state == nil || len(state.PeerCertificates) == 0 || len(state.PeerCertificates[0].URIs) != 1 {
		return CallerUnknown
	}
	u := state.PeerCertificates[0].URIs[0]
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if u.Scheme != "spiffe" || len(parts) != 4 || parts[0] != "ns" || parts[2] != "sa" {
		return CallerUnknown
	}
	if prober != nil && parts[1] == prober.Namespace && parts[3] == prober.ServiceAccount {
		return CallerProber
	}
	return named(parts[3])
}

// named is the name of an account that is not the prober's.
func named(account string) string {
	if account == CallerProber || !emitter.SourceName(account) {
		// Another account that happens to be named prober is not the prober, and is not let pass for it.
		return CallerUnknown
	}
	return account
}

// Middleware puts the caller of each request into its context, for the handlers below it. It goes behind the workload token's
// guard, whose caller it reads.
func Middleware(prober Prober, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(WithCaller(r.Context(), prober.Of(r.Context(), r.TLS))))
	})
}
