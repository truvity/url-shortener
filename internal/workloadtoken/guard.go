package workloadtoken

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"atoom.id/socket/jwks"
	"github.com/gofiber/fiber/v3"
	"github.com/truvity/policy/transport"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/truvity/url-shortener/internal/config"
)

// CheckMetric is the counter of the guard's decisions. A Prometheus-compatible
// store sees it as url_shortener_workload_token_checks_total.
const CheckMetric = "url_shortener.workload_token.checks"

// How a request was admitted, the `reason` of an accepted check.
const (
	ViaCertificate = "certificate"
	ViaToken       = "token"
)

// logLimit bounds what a refused token can write into the log: the issuer and
// the subject of a token that failed its signature are the caller's words.
const logLimit = 200

// Guard is the decision the peer listener makes for a request that did not
// come over the public listener. Its zero value is not usable; a nil *Guard
// means mode `off`, and a nil Guard admits as if it were not there, except on
// the listener without certificates (TokenMiddleware and TokenFiber), which it
// closes.
type Guard struct {
	mode      string
	verifier  Verifier
	callers   map[config.WorkloadTokenCaller]struct{}
	log       *slog.Logger
	component string
	checks    metric.Int64Counter
	shadows   metric.Int64Counter
	shadowLog logLimiter
}

// NewGuard builds the guard for a configuration that Validate accepted. It
// returns nil for mode `off`. component names the binary in the counter.
func NewGuard(cfg config.WorkloadToken, v Verifier, log *slog.Logger, component string) (*Guard, error) {
	return NewGuardWith(otel.GetMeterProvider(), cfg, v, log, component)
}

// NewGuardWith is NewGuard with the meter provider named, for a test that reads
// the counter back.
func NewGuardWith(provider metric.MeterProvider, cfg config.WorkloadToken, v Verifier, log *slog.Logger, component string) (*Guard, error) {
	if !cfg.Enabled() {
		return nil, nil
	}
	if v == nil {
		return nil, ErrNoVerifier
	}
	meter := provider.Meter("github.com/truvity/url-shortener")
	checks, err := meter.Int64Counter(CheckMetric,
		metric.WithUnit("{check}"),
		metric.WithDescription("Workload-token checks on the peer listener, by result (accepted or refused) and reason."))
	if err != nil {
		return nil, fmt.Errorf("workload token counter: %w", err)
	}
	shadows, err := meter.Int64Counter(ShadowMetric,
		metric.WithUnit("{check}"),
		metric.WithDescription("Workload-token checks in mode dual of calls a certificate had already admitted, by result and reason. They decide nothing."))
	if err != nil {
		return nil, fmt.Errorf("workload token shadow counter: %w", err)
	}
	callers := make(map[config.WorkloadTokenCaller]struct{}, len(cfg.Callers))
	for _, c := range cfg.Callers {
		callers[c] = struct{}{}
	}
	return &Guard{mode: cfg.Mode, verifier: v, callers: callers, log: log, component: component, checks: checks, shadows: shadows}, nil
}

// Setup builds the guard of a binary at start-up, and refuses to start when the
// configuration cannot be honoured: no peer listener to guard (the transport is
// off and no `peerAddress` is named), a verifier that cannot be built, or (in
// `token`) issuer keys that cannot be had.
//
// In `dual` an unreachable issuer is a warning: the certificate path keeps
// serving, and a token is refused with jwks.ErrKeys until the issuer is back.
// In `token` there is nothing else to serve, so the process does not start.
// Returns nil for mode `off`, before anything is read. ctx bounds the fetches
// of the issuers' keys for the life of the verifier, so it is the process's.
func Setup(ctx context.Context, log *slog.Logger, cfg config.WorkloadToken, id *transport.Identity, component string) (*Guard, error) {
	if !cfg.Enabled() {
		return nil, nil
	}
	if id.Mode() == transport.Off && cfg.PeerAddress == "" {
		return nil, errors.New("workloadToken.mode is not off but the transport is, and no peerAddress is named: there is no peer listener to guard")
	}
	v, err := NewVerifier(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("workloadToken.mode %q: %w", cfg.Mode, err)
	}
	return SetupWith(ctx, log, cfg, v, component)
}

// SetupWith is Setup for a verifier the caller already has, which is what a test
// supplies; Setup itself takes the build's own.
func SetupWith(ctx context.Context, log *slog.Logger, cfg config.WorkloadToken, v Verifier, component string) (*Guard, error) {
	g, err := NewGuard(cfg, v, log, component)
	if err != nil {
		return nil, err
	}
	if p, ok := v.(Prefetcher); ok {
		if err := p.Prefetch(ctx); err != nil {
			if cfg.Mode == config.WorkloadTokenToken {
				return nil, fmt.Errorf("workloadToken: the issuers' keys cannot be had, and mode token has nothing else to serve: %w", err)
			}
			log.WarnContext(ctx, "workload token issuer keys unavailable; the certificate path keeps serving",
				slog.String("error", err.Error()))
		}
	}
	log.InfoContext(ctx, "workload tokens guard the peer listener", slog.String("mode", cfg.Mode),
		slog.Int("issuers", len(cfg.Issuers)), slog.Int("callers", len(cfg.Callers)))
	return g, nil
}

// ServerTLS adapts the TLS configuration of the peer listener (what
// transport.Identity.Server returns) to the mode.
//
// Today the listener REQUIRES a client certificate, so a caller with only a
// token never gets as far as sending it. With a mode that is not off the
// certificate becomes optional at the handshake; one that IS presented is
// verified against the trust bundle and checked against `tls.peers` exactly as
// before, so a bad certificate is still refused at the handshake, token or not.
// WHETHER a request that presented none may proceed is the guard's decision,
// per request. A nil guard returns base untouched.
func (g *Guard) ServerTLS(base *tls.Config) *tls.Config {
	if g == nil || base == nil {
		return base
	}
	cfg := base.Clone()
	cfg.ClientAuth = tls.VerifyClientCertIfGiven
	inner := cfg.VerifyPeerCertificate
	cfg.VerifyPeerCertificate = func(raw [][]byte, chains [][]*x509.Certificate) error {
		if len(raw) == 0 {
			return nil
		}
		if inner == nil {
			return nil
		}
		return inner(raw, chains)
	}
	return cfg
}

// Check decides one request that arrived over the peer listener. certVerified
// says a client certificate was presented and passed the handshake (so it is
// in `tls.peers`). It returns how the request was admitted, or the refusal.
//
// Mode `dual`: a verified certificate admits, and the token is only checked in
// its shadow, which decides nothing; otherwise the token must be valid and its
// (issuer, subject) an allowed caller.
// Mode `token`: only a valid token from an allowed caller admits; a
// certificate is neither needed nor enough.
func (g *Guard) Check(r *http.Request, certVerified bool) (string, error) {
	via, _, err := g.check(r, certVerified)
	return via, err
}

// Caller is a workload that was admitted by its token: the issuer and the
// subject of a token that verified AND is on the list of callers. A request
// admitted by its certificate has none.
type Caller struct{ Issuer, Subject string }

type callerKey struct{}

// WithCaller is ctx with the caller in it. The guard does this for every
// request it admits by a token; the handlers behind it read it with
// [CallerFrom].
func WithCaller(ctx context.Context, c Caller) context.Context {
	return context.WithValue(ctx, callerKey{}, c)
}

// CallerFrom is the workload the guard admitted this request as, when it was
// admitted by a token.
func CallerFrom(ctx context.Context) (Caller, bool) {
	c, ok := ctx.Value(callerKey{}).(Caller)
	return c, ok
}

// check is Check, and the caller too when the request was admitted by a token.
func (g *Guard) check(r *http.Request, certVerified bool) (string, *Caller, error) {
	ctx := r.Context()
	if g == nil {
		return ViaCertificate, nil, nil
	}
	if g.mode == config.WorkloadTokenDual && certVerified {
		g.count(ctx, "accepted", ViaCertificate)
		g.shadow(r)
		return ViaCertificate, nil, nil
	}
	res, err := g.verifier.VerifyRequest(r, Header)
	if err != nil {
		return "", nil, g.refuse(ctx, err, g.claimedAttrs(err, r)...)
	}
	caller := Caller{Issuer: res.Issuer, Subject: res.Claims.Subject}
	if _, ok := g.callers[config.WorkloadTokenCaller{Issuer: caller.Issuer, Subject: caller.Subject}]; !ok {
		// The token is genuine, so these two are verified, unlike the claimed
		// ones of a token that failed.
		return "", nil, g.refuse(ctx, jwks.ErrCaller,
			slog.String("issuer", clip(caller.Issuer)), slog.String("subject", clip(caller.Subject)),
			slog.String("claimed_typ", clip(claimedType(r.Header.Get(Header)))))
	}
	g.count(ctx, "accepted", ViaToken)
	g.log.InfoContext(ctx, "accepted a call: workload token",
		slog.String("mode", g.mode), slog.String("component", g.component),
		slog.String("issuer", clip(caller.Issuer)), slog.String("subject", clip(caller.Subject)))
	return ViaToken, &caller, nil
}

// claimedAttrs are the log attributes of a token that was refused before its
// identity could be trusted: the issuer, subject and `typ` it CLAIMS, named so that
// they cannot be taken for a verified identity. A token that is malformed (or
// absent) is not read at all: it is the caller's bytes, up to the size of a
// header, from a caller nobody has authenticated.
func (g *Guard) claimedAttrs(err error, r *http.Request) []any {
	switch Reason(err) {
	case string(jwks.ErrMalformed), string(jwks.ErrNoToken):
		return nil
	}
	w := claimed(r.Header.Get(Header))
	return []any{slog.String("claimed_iss", clip(w.issuer)), slog.String("claimed_sub", clip(w.subject)),
		slog.String("claimed_typ", clip(claimedType(r.Header.Get(Header))))}
}

// claimedType is the `typ` of a token's header, without verifying anything.
// Empty when there is none or it cannot be read.
func claimedType(header string) string {
	var h struct {
		Typ string `json:"typ"`
	}
	if !segment(header, 0, &h) {
		return ""
	}
	return h.Typ
}

// segment decodes part n of a token into v, and says whether it could.
func segment(header string, n int, v any) bool {
	token := strings.TrimSpace(header)
	if rest, ok := strings.CutPrefix(token, "Bearer "); ok {
		token = strings.TrimSpace(rest)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return false
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[n])
	if err != nil {
		return false
	}
	return json.Unmarshal(b, v) == nil
}

// who is the issuer and subject a token claims.
type who struct{ issuer, subject string }

// claimed reads the issuer and the subject a token CLAIMS, from its payload and
// without verifying anything, for the log line of a token that was refused:
// they are the caller's words, which is why the log clips them. Anything it
// cannot read is empty.
func claimed(header string) who {
	var c struct {
		Iss string `json:"iss"`
		Sub string `json:"sub"`
	}
	if !segment(header, 1, &c) {
		return who{}
	}
	return who{c.Iss, c.Sub}
}

// refuse logs and counts a refusal, and returns it. The log carries the
// reason and what attrs say of who; never the token.
func (g *Guard) refuse(ctx context.Context, err error, attrs ...any) error {
	reason := Reason(err)
	g.log.WarnContext(ctx, "refused a call: workload token",
		append([]any{slog.String("reason", reason), slog.String("mode", g.mode), slog.String("component", g.component)}, attrs...)...)
	g.count(ctx, "refused", reason)
	return err
}

func (g *Guard) count(ctx context.Context, result, reason string) {
	g.checks.Add(ctx, 1, metric.WithAttributes(
		attribute.String("url_shortener.component", g.component),
		attribute.String("result", result),
		attribute.String("reason", reason)))
}

func clip(s string) string {
	if len(s) > logLimit {
		return s[:logLimit] + "..."
	}
	return s
}

// status is the HTTP status a refusal is answered with. It says nothing of the
// token, the issuer or the list: the log has the reason.
func status(err error) int {
	switch {
	case errors.Is(err, jwks.ErrCaller):
		return http.StatusForbidden
	case errors.Is(err, jwks.ErrKeys):
		return http.StatusServiceUnavailable
	default:
		return http.StatusUnauthorized
	}
}

// Middleware guards a net/http handler. A request over cleartext (the public
// listener, while the transport is permissive) passes untouched: only requests
// that came in over TLS are the peer listener's. A nil guard returns next.
func (g *Guard) Middleware(next http.Handler) http.Handler {
	if g == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil {
			next.ServeHTTP(w, r)
			return
		}
		// VerifiedChains is set only for a chain the TLS stack verified.
		_, caller, err := g.check(r, len(r.TLS.VerifiedChains) > 0)
		if err != nil {
			http.Error(w, http.StatusText(status(err)), status(err))
			return
		}
		if caller != nil {
			r = r.WithContext(WithCaller(r.Context(), *caller))
		}
		next.ServeHTTP(w, r)
	})
}

// The listener without certificates.
//
// Middleware and Fiber above pass a request that did not come over TLS: while
// there is a certificate, cleartext is the PUBLIC listener. TokenMiddleware and
// TokenFiber are for a listener on which every caller is a peer and none has a
// certificate, so they are the opposite in both respects: TLS or not, dual or
// token, a request needs a valid workload token of an allowed caller, and a nil
// guard refuses everything instead of passing it. Wiring one of them where no
// guard was configured therefore closes the listener, and never opens it.
//
// They also take the token off the request once it has decided: nothing behind
// the guard needs it, and what is not there cannot be forwarded or logged.

// checkToken decides a request by its token alone.
func (g *Guard) checkToken(r *http.Request) (*Caller, error) {
	if g == nil {
		return nil, jwks.ErrNoToken
	}
	_, caller, err := g.check(r, false)
	return caller, err
}

// TokenMiddleware guards a net/http handler on a listener without certificates.
func (g *Guard) TokenMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		caller, err := g.checkToken(r)
		if err != nil || caller == nil {
			http.Error(w, http.StatusText(status(err)), status(err))
			return
		}
		r = r.Clone(WithCaller(r.Context(), *caller))
		r.Header.Del(Header)
		next.ServeHTTP(w, r)
	})
}

// TokenFiber is TokenMiddleware for a Fiber application.
func (g *Guard) TokenFiber() fiber.Handler {
	return func(c fiber.Ctx) error {
		r, err := fiberRequest(c)
		if err != nil {
			return c.SendStatus(http.StatusInternalServerError)
		}
		caller, err := g.checkToken(r)
		if err != nil || caller == nil {
			return c.SendStatus(status(err))
		}
		c.RequestCtx().Request.Header.Del(Header)
		c.SetContext(WithCaller(c.Context(), *caller))
		return c.Next()
	}
}

// fiberRequest is as much of a Fiber request as a check reads: EVERY value of
// the token's header goes across, as net/http would show them, so a header sent
// twice is refused as malformed and not read from its first value.
func fiberRequest(c fiber.Ctx) (*http.Request, error) {
	r, err := http.NewRequestWithContext(c.Context(), c.Method(), "/", nil)
	if err != nil {
		return nil, err
	}
	for _, v := range c.RequestCtx().Request.Header.PeekAll(Header) {
		r.Header.Add(Header, string(v))
	}
	return r, nil
}

// Fiber guards a Fiber application the same way Middleware guards a handler.
// A nil guard returns a handler that passes everything.
func (g *Guard) Fiber() fiber.Handler {
	if g == nil {
		return func(c fiber.Ctx) error { return c.Next() }
	}
	return func(c fiber.Ctx) error {
		fc := c.RequestCtx()
		if !fc.IsTLS() {
			return c.Next()
		}
		st := fc.TLSConnectionState()
		verified := st != nil && len(st.VerifiedChains) > 0
		r, err := fiberRequest(c)
		if err != nil {
			return c.SendStatus(http.StatusInternalServerError)
		}
		// Who the certificate names, for the log of a shadow check.
		r.TLS = st
		_, caller, err := g.check(r, verified)
		if err != nil {
			return c.SendStatus(status(err))
		}
		if caller != nil {
			c.SetContext(WithCaller(c.Context(), *caller))
		}
		return c.Next()
	}
}
