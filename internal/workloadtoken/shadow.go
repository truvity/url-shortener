package workloadtoken

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"atoom.id/socket/jwks"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/truvity/url-shortener/internal/config"
)

// The shadow check of `dual`: a certificate has admitted the call, and the
// token is checked beside it anyway, so that what mode `token` would refuse is
// counted and logged while nothing depends on it yet. It decides nothing: the
// call is admitted whatever the check finds.

// ShadowMetric is the counter of shadow checks, apart from [CheckMetric] so
// that the decisions keep their meaning. A Prometheus-compatible store sees it
// as url_shortener_workload_token_shadow_total.
const ShadowMetric = "url_shortener.workload_token.shadow"

// ShadowTimeout bounds what a shadow check can add to a call. With the
// issuer's keys at hand a check takes well under a millisecond; only a fetch
// of the keys can make it wait, and the fetch goes on after the call does.
const ShadowTimeout = 100 * time.Millisecond

const (
	// shadowTimedOut is the reason of a check that ran into [ShadowTimeout].
	shadowTimedOut = "timeout"
	// shadowLogEvery is how often one reason of one caller is logged.
	shadowLogEvery = time.Minute
	// shadowLogKeys caps how many (reason, caller) pairs are remembered.
	shadowLogKeys = 1024
)

// shadow checks the token of a request its certificate admitted.
func (g *Guard) shadow(r *http.Request) {
	ctx := r.Context()
	if len(r.Header.Values(Header)) == 0 {
		g.shadowRefused(ctx, r, string(jwks.ErrNoToken))
		return
	}
	bounded, cancel := context.WithTimeout(ctx, ShadowTimeout)
	defer cancel()
	res, err := g.verifier.VerifyRequest(r.WithContext(bounded), Header)
	if err != nil {
		reason := Reason(err)
		if errors.Is(bounded.Err(), context.DeadlineExceeded) {
			reason = shadowTimedOut
		}
		g.shadowRefused(ctx, r, reason, g.claimedAttrs(err, r)...)
		return
	}
	if _, ok := g.callers[config.WorkloadTokenCaller{Issuer: res.Issuer, Subject: res.Claims.Subject}]; !ok {
		g.shadowRefused(ctx, r, string(jwks.ErrCaller),
			slog.String("issuer", clip(res.Issuer)), slog.String("subject", clip(res.Claims.Subject)),
			slog.String("claimed_typ", clip(claimedType(r.Header.Get(Header)))))
		return
	}
	g.countShadow(ctx, "accepted", ViaToken)
}

// shadowRefused counts every call mode `token` would have refused, and logs
// one of them per reason and caller in a while.
func (g *Guard) shadowRefused(ctx context.Context, r *http.Request, reason string, attrs ...any) {
	g.countShadow(ctx, "refused", reason)
	peer := peerName(r)
	if !g.shadowLog.allow(logKey{reason, peer}) {
		return
	}
	g.log.WarnContext(ctx, "shadow check: a call admitted by its certificate would be refused by its token",
		append([]any{slog.String("reason", reason), slog.String("mode", g.mode), slog.String("component", g.component),
			slog.String("peer", peer)}, attrs...)...)
}

func (g *Guard) countShadow(ctx context.Context, result, reason string) {
	g.shadows.Add(ctx, 1, metric.WithAttributes(
		attribute.String("url_shortener.component", g.component),
		attribute.String("result", result),
		attribute.String("reason", reason)))
}

// peerName is who the verified certificate of a request names, for the log.
func peerName(r *http.Request) string {
	if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
		return ""
	}
	cert := r.TLS.PeerCertificates[0]
	if len(cert.URIs) > 0 {
		return clip(cert.URIs[0].String())
	}
	return clip(cert.Subject.CommonName)
}

type logKey struct{ reason, peer string }

// logLimiter lets one line per key through in [shadowLogEvery], remembering at
// most [shadowLogKeys] keys. Its zero value is ready to use.
type logLimiter struct {
	mu   sync.Mutex
	last map[logKey]time.Time
}

func (l *logLimiter) allow(k logKey) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	at, seen := l.last[k]
	if seen && now.Sub(at) < shadowLogEvery {
		return false
	}
	if !seen && len(l.last) >= shadowLogKeys {
		for old, t := range l.last {
			if now.Sub(t) >= shadowLogEvery {
				delete(l.last, old)
			}
		}
		// Full of recent keys: the counter still has the call.
		if len(l.last) >= shadowLogKeys {
			return false
		}
	}
	if l.last == nil {
		l.last = map[logKey]time.Time{}
	}
	l.last[k] = now
	return true
}
