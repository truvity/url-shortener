package audit

import (
	"context"
	"crypto/tls"
	"net/http"
	"strings"

	"github.com/truvity/audit/emitter"
	"github.com/truvity/policy/transport"
)

// The callers a record can name. A caller is a name the transport gave, never an address and never text a request carried.
const (
	// CallerProber is a call whose transport identity is the release's prober account: recorded, never metered.
	CallerProber = "prober"
	// CallerUnknown is a call the transport named no peer for: the cleartext listener, which the public route reaches.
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
	if parts[3] == CallerProber || !emitter.SourceName(parts[3]) {
		// Another account that happens to be named prober is not the prober, and is not let pass for it.
		return CallerUnknown
	}
	return parts[3]
}

// Middleware puts the caller of each request into its context, for the handlers below it.
func Middleware(prober *transport.Peer, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(WithCaller(r.Context(), CallerOf(r.TLS, prober))))
	})
}
