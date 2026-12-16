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

	"github.com/gofiber/fiber/v3"
	"github.com/truvity/atoom/socket/jwks"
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
// means mode `off`, and every method of a nil Guard admits as if it were not
// there.
type Guard struct {
	mode      string
	verifier  Verifier
	callers   map[config.WorkloadTokenCaller]struct{}
	log       *slog.Logger
	component string
	checks    metric.Int64Counter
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
	checks, err := provider.Meter("github.com/truvity/url-shortener").Int64Counter(CheckMetric,
		metric.WithUnit("{check}"),
		metric.WithDescription("Workload-token checks on the peer listener, by result (accepted or refused) and reason."))
	if err != nil {
		return nil, fmt.Errorf("workload token counter: %w", err)
	}
	callers := make(map[config.WorkloadTokenCaller]struct{}, len(cfg.Callers))
	for _, c := range cfg.Callers {
		callers[c] = struct{}{}
	}
	return &Guard{mode: cfg.Mode, verifier: v, callers: callers, log: log, component: component, checks: checks}, nil
}

// Setup builds the guard of a binary at start-up, and refuses to start when the
// configuration cannot be honoured: no transport to guard, a verifier that
// cannot be built, or (in `token`) issuer keys that cannot be had.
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
	if id.Mode() == transport.Off {
		return nil, errors.New("workloadToken.mode is not off but the transport is: there is no peer listener to guard")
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
// Mode `dual`: a verified certificate admits, and no token is read; otherwise
// the token must be valid and its (issuer, subject) an allowed caller.
// Mode `token`: only a valid token from an allowed caller admits; a
// certificate is neither needed nor enough.
func (g *Guard) Check(r *http.Request, certVerified bool) (string, error) {
	ctx := r.Context()
	if g == nil {
		return ViaCertificate, nil
	}
	if g.mode == config.WorkloadTokenDual && certVerified {
		g.count(ctx, "accepted", ViaCertificate)
		return ViaCertificate, nil
	}
	res, err := g.verifier.VerifyRequest(r, Header)
	if err != nil {
		return "", g.refuse(ctx, err, claimed(r.Header.Get(Header)))
	}
	if _, ok := g.callers[config.WorkloadTokenCaller{Issuer: res.Issuer, Subject: res.Claims.Subject}]; !ok {
		return "", g.refuse(ctx, jwks.ErrCaller, who{res.Issuer, res.Claims.Subject})
	}
	g.count(ctx, "accepted", ViaToken)
	return ViaToken, nil
}

// who is the issuer and subject a log line names.
type who struct{ issuer, subject string }

// claimed reads the issuer and the subject a token CLAIMS, from its payload and
// without verifying anything, for the log line of a token that was refused:
// they are the caller's words, which is why the log clips them. Anything it
// cannot read is empty.
func claimed(header string) who {
	token := strings.TrimSpace(header)
	if rest, ok := strings.CutPrefix(token, "Bearer "); ok {
		token = strings.TrimSpace(rest)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return who{}
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return who{}
	}
	var c struct {
		Iss string `json:"iss"`
		Sub string `json:"sub"`
	}
	if json.Unmarshal(b, &c) != nil {
		return who{}
	}
	return who{c.Iss, c.Sub}
}

// refuse logs and counts a refusal, and returns it. The log carries the
// reason, the issuer and the subject; never the token.
func (g *Guard) refuse(ctx context.Context, err error, w who) error {
	reason := Reason(err)
	g.log.WarnContext(ctx, "refused a call: workload token",
		slog.String("reason", reason), slog.String("mode", g.mode), slog.String("component", g.component),
		slog.String("issuer", clip(w.issuer)), slog.String("subject", clip(w.subject)))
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
		if _, err := g.Check(r, len(r.TLS.VerifiedChains) > 0); err != nil {
			http.Error(w, http.StatusText(status(err)), status(err))
			return
		}
		next.ServeHTTP(w, r)
	})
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
		verified := false
		if st := fc.TLSConnectionState(); st != nil {
			verified = len(st.VerifiedChains) > 0
		}
		r, err := http.NewRequestWithContext(c.Context(), c.Method(), "/", nil)
		if err != nil {
			return c.SendStatus(http.StatusInternalServerError)
		}
		r.Header.Set(Header, c.Get(Header))
		if _, err := g.Check(r, verified); err != nil {
			return c.SendStatus(status(err))
		}
		return c.Next()
	}
}
