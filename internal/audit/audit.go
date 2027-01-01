// Package audit sends url-shortener's security records and usage facts through audit's emitter
// (github.com/truvity/audit/emitter), over atoom's transport port, to the audit writer of url-shortener's project.
//
// The table is actions.yaml: every record is one of its actions, held to the schema generated from it. Three meters are
// carried, each by the required call, so an operation that is metered fails when its fact cannot be made durable:
//
//   - url-shortener.links.created, by url-shortener.link.create when a row was written (not on a reuse);
//   - url-shortener.redirects.served, by url-shortener.link.redirect on a 302 (not on a 404);
//   - url-shortener.links.stored, by url-shortener.usage.sample, the hourly sample of `urls sample`.
//
// The prober is never metered: a call whose transport identity names the release's prober account (Caller) is recorded with
// the caller `prober` and no usage part.
//
// A nil *Auditor is the switch turned off: every method does nothing and returns nil, so a component calls it without asking
// whether audit is on.
package audit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"atoom.id/transport/gen/atoom/transport/v1alpha1/transportv1alpha1connect"
	"connectrpc.com/connect"
	"github.com/truvity/audit/emitter"
)

// DefaultTimeout bounds a best-effort emit, so that a slow transport never holds an answer for long.
const DefaultTimeout = time.Second

// Options configure an Auditor.
type Options struct {
	// Transport is the client of the transport port. Required.
	Transport transportv1alpha1connect.TransportServiceClient
	// Release is url-shortener's release, a semantic version: metadata.product.version. Required.
	Release string
	// Scope is the scope of the log: metadata.log_name, and the second half of actor.user.uid. Required.
	Scope string
	// Component is the emitting component, `urls` or `redirect`: actor.user.uid <component>@<scope>. Required.
	Component string
	// Customer is customer_id of every usage event: the customer of this installation. Required, in the form
	// checkCustomer holds.
	Customer string
	// Timeout bounds a best-effort emit; zero is DefaultTimeout.
	Timeout time.Duration
	// Now is the emitter's clock; nil is time.Now.
	Now func() time.Time
	// Log receives the failures of best-effort emits; nil is slog.Default().
	Log *slog.Logger
}

// Auditor sends url-shortener's records. A nil Auditor sends nothing.
type Auditor struct {
	// ready says whether the transport can take a record now; nil is always.
	ready    func() error
	e        *emitter.Emitter
	customer string
	timeout  time.Duration
	log      *slog.Logger
}

// New returns an Auditor. Nothing is sent until the first record.
func New(o Options) (*Auditor, error) {
	if !emitter.ValidRelease(o.Release) {
		return nil, fmt.Errorf("audit: the release %q is not a semantic version", o.Release)
	}
	if o.Customer == "" {
		return nil, errors.New("audit: no customer: audit.customer is required when audit is enabled")
	}
	if err := checkCustomer(o.Customer); err != nil {
		return nil, err
	}
	table, err := Table()
	if err != nil {
		return nil, err
	}
	e, err := emitter.New(emitter.Config{Product: Product, Release: o.Release, Scope: o.Scope, Component: o.Component,
		Table: table, Transport: o.Transport, Now: o.Now})
	if err != nil {
		return nil, err
	}
	timeout := o.Timeout
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	log := o.Log
	if log == nil {
		log = slog.Default()
	}
	return &Auditor{e: e, customer: o.Customer, timeout: timeout, log: log}, nil
}

// Ready says whether a required record can be made durable now: an error
// while the audit connection is down, when every metered call would fail.
// A nil Auditor (audit off) is always ready.
func (a *Auditor) Ready() error {
	if a == nil || a.ready == nil {
		return nil
	}
	return a.ready()
}

// Release is the release a record names for a binary's version: the module version without its `v` (a tag, or Go's
// pseudo-version of a build between tags), or 0.0.0-dev for a build that has none.
func Release(version string) string {
	r := strings.TrimPrefix(version, "v")
	if emitter.ValidRelease(r) {
		return r
	}
	return "0.0.0-dev"
}

// ErrUnavailable wraps the failure of a required emit: the operation it belongs to fails, and a caller answers Unavailable (503
// at the redirect).
var ErrUnavailable = errors.New("audit: the record was not made durable")

// usage is the usage part of one use of meter, or nil for the prober.
func (a *Auditor) usage(caller, meter string, amount int64) *emitter.Usage {
	if caller == CallerProber {
		return nil
	}
	return &emitter.Usage{CustomerID: a.customer, ProductID: Product, Uses: []emitter.Use{{Meter: meter, Amount: amount}}}
}

// required sends a record that its operation depends on: an error fails the operation.
func (a *Auditor) required(ctx context.Context, ev emitter.Event) error {
	if err := a.e.EmitRequired(ctx, ev); err != nil {
		return fmt.Errorf("%w: %s: %w", ErrUnavailable, ev.Action.Name, err)
	}
	return nil
}

// bestEffort sends a record nothing waits on: a failure is logged and counted by the emitter, and the operation goes on.
func (a *Auditor) bestEffort(ctx context.Context, ev emitter.Event) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.timeout)
	defer cancel()
	if err := a.e.Emit(ctx, ev); err != nil {
		a.log.WarnContext(ctx, "audit: a best-effort record was lost", slog.String("action", ev.Action.Name),
			slog.String("error", err.Error()))
	}
}

// entity is the link an Entity Management record names: its key, or unknown when the call named none that could be one.
func entity(key string) *emitter.Entity {
	if !ValidKey(key) {
		key = "unknown"
	}
	return &emitter.Entity{Type: "link", UID: key}
}

// keyLength is the length of a short link's key; keyAlphabet the symbols it is drawn from.
const (
	keyLength   = 8
	keyAlphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
)

// ValidKey says whether key has the shape of a short link's key, so that a record never carries other text a request sent.
func ValidKey(key string) bool {
	if len(key) != keyLength {
		return false
	}
	for i := 0; i < len(key); i++ {
		if !strings.ContainsRune(keyAlphabet, rune(key[i])) {
			return false
		}
	}
	return true
}

// statusCode is the closed reason of a failure: the Connect code of the error, such as invalid_argument.
func statusCode(err error) string {
	return strings.ReplaceAll(connect.CodeOf(err).String(), " ", "_")
}

// LinkCreated records a created link in the transaction that wrote it, with the required call: the caller commits only when
// this returns nil, so a fact that is not durable is a link that was not created. It carries url-shortener.links.created, unless
// the caller is the prober.
func (a *Auditor) LinkCreated(ctx context.Context, key string) error {
	if a == nil {
		return nil
	}
	caller := CallerFrom(ctx)
	return a.required(ctx, emitter.Event{
		Action: action(ActionLinkCreate), Status: emitter.StatusSuccess, Entity: entity(key),
		ProductObject: map[string]any{"caller": caller},
		Usage:         a.usage(caller, MeterLinksCreated, 1),
	})
}

// LinkReused records a create that answered with the link already there: no row was written, so it carries no usage.
func (a *Auditor) LinkReused(ctx context.Context, key string) error {
	if a == nil {
		return nil
	}
	return a.required(ctx, emitter.Event{
		Action: action(ActionLinkCreate), Status: emitter.StatusSuccess, Entity: entity(key),
		ProductObject: map[string]any{"caller": CallerFrom(ctx), "reused": true},
	})
}

// LinkCreateRefused records a create that failed (a refusal or an error), best effort and with no usage.
func (a *Auditor) LinkCreateRefused(ctx context.Context, key string, err error) {
	if a == nil {
		return
	}
	a.bestEffort(ctx, emitter.Event{
		Action: action(ActionLinkCreate), Status: emitter.StatusFailure, StatusCode: statusCode(err), Entity: entity(key),
		ProductObject: map[string]any{"caller": CallerFrom(ctx)},
	})
}

// LinkEdited records an update, a delete or a restore of a link, best effort and with no usage. err is the call's failure, nil
// on success.
func (a *Auditor) LinkEdited(ctx context.Context, name, key string, err error) {
	if a == nil {
		return
	}
	ev := emitter.Event{Action: action(name), Status: emitter.StatusSuccess, Entity: entity(key),
		ProductObject: map[string]any{"caller": CallerFrom(ctx)}}
	if err != nil {
		ev.Status, ev.StatusCode = emitter.StatusFailure, statusCode(err)
	}
	a.bestEffort(ctx, ev)
}

// redirectEvent is the record of a redirect: the caller as the transport named it, and the key when it has a key's shape.
func redirectEvent(ctx context.Context, key string) emitter.Event {
	ev := emitter.Event{Action: action(ActionLinkRedirect), Caller: CallerFrom(ctx), Operation: "redirect"}
	if ValidKey(key) {
		ev.ProductObject = map[string]any{"key": key}
	}
	return ev
}

// Redirected records a 302, with the required call, before it is answered: an error is a 503. It carries
// url-shortener.redirects.served, unless the caller is the prober.
func (a *Auditor) Redirected(ctx context.Context, key string) error {
	if a == nil {
		return nil
	}
	ev := redirectEvent(ctx, key)
	ev.Status = emitter.StatusSuccess
	ev.Usage = a.usage(ev.Caller, MeterRedirectsServed, 1)
	return a.required(ctx, ev)
}

// RedirectNotFound records a 404 (an unknown, deleted or expired key), best effort and with no usage.
func (a *Auditor) RedirectNotFound(ctx context.Context, key string) {
	if a == nil {
		return
	}
	ev := redirectEvent(ctx, key)
	ev.Status, ev.StatusCode = emitter.StatusFailure, "not_found"
	a.bestEffort(ctx, ev)
}

// Sampled records the sample of the links stored, with the required call: a run that cannot make it durable fails, and the
// hour has no sample (audit record 0007: a missed sample is not back-filled).
func (a *Auditor) Sampled(ctx context.Context, links int64) error {
	if a == nil {
		return nil
	}
	return a.required(ctx, emitter.Event{
		Action: action(ActionUsageSample), Status: emitter.StatusSuccess,
		ProductObject: map[string]any{"links": links},
		Usage:         a.usage("", MeterLinksStored, links),
	})
}
