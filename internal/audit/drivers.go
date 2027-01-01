package audit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"atoom.id/common/call"
	"atoom.id/transport/gen/atoom/transport/v1alpha1/transportv1alpha1connect"
	natstransport "atoom.id/transport/nats"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/truvity/policy/transport"

	"github.com/truvity/url-shortener/internal/config"
	"github.com/truvity/url-shortener/internal/runtime"
)

// emitterName is the name a component gives itself to the transport driver (the header Atoom-Emitter of a message). The
// audit writer refuses a record whose actor.user.uid differs from it, and the emitter library writes that uid as
// <component>@<scope>, so both are made from the Options the emitter is built from.
func emitterName(o Options) string { return o.Component + "@" + o.Scope }

// NATSConsumer is the durable consumer name the driver's options require. url-shortener only emits, and an emit never reads
// it; the consumer is the writer's, made by the writer's deployment.
const NATSConsumer = "url-shortener-emits-only"

// Open dials the broker of cfg and returns the Auditor of component over atoom's transport/nats driver, mounted in this process,
// emit side only: the driver makes no stream and no consumer, so the account needs only to publish on the subject and
// STREAM.INFO. A disabled block returns a nil Auditor (audit off) and a stop that does nothing. version is the binary's.
// identity is the component's workload identity, for a block whose nats.tls presents it; nil when it has none.
func Open(cfg config.Audit, component, version string, identity *transport.Identity, log *slog.Logger) (*Auditor, func(), error) {
	if !cfg.Enabled {
		return nil, func() {}, nil
	}
	switch {
	case cfg.NATS.URL == "" || cfg.Stream == "" || cfg.Subject == "":
		return nil, nil, errors.New("audit: nats.url, stream and subject are required when audit is enabled")
	case cfg.Customer == "":
		return nil, nil, errors.New("audit: customer is required when audit is enabled")
	case cfg.Scope == "":
		return nil, nil, errors.New("audit: scope is required when audit is enabled")
	}
	// New checks it too; here it is refused before the broker is dialled.
	if err := checkCustomer(cfg.Customer); err != nil {
		return nil, nil, err
	}
	opts, err := runtime.NATSOptions("url-shortener-"+component+"-audit", cfg.NATS.TokenFile)
	if err != nil {
		return nil, nil, err
	}
	opts = append(opts, nats.RetryOnFailedConnect(true))
	if cfg.NATS.TLS.CAFile != "" {
		withIdentity, err := runtime.NATSIdentity(identity, cfg.NATS.TLS.CAFile, cfg.NATS.TLS.ServerName)
		if err != nil {
			return nil, nil, err
		}
		opts = append(opts, withIdentity)
	}
	nc, err := nats.Connect(cfg.NATS.URL, opts...)
	if err != nil {
		return nil, nil, fmt.Errorf("audit: connect to the broker: %w", err)
	}
	js, err := jetstream.New(nc)
	if err != nil {
		nc.Close()
		return nil, nil, fmt.Errorf("audit: open jetstream: %w", err)
	}
	o := Options{Release: Release(version), Scope: cfg.Scope, Component: component, Customer: cfg.Customer, Log: log}
	svc, err := natstransport.New(natstransport.Options{JetStream: js, Stream: cfg.Stream, Subject: cfg.Subject,
		Consumer: NATSConsumer, Emitter: emitterName(o), Logger: log})
	if err != nil {
		nc.Close()
		return nil, nil, fmt.Errorf("audit: the NATS transport: %w", err)
	}
	client, stopDriver := mount(svc.Handler())
	o.Transport = client
	a, err := New(o)
	if err != nil {
		stopDriver()
		nc.Close()
		return nil, nil, err
	}
	a.ready = func() error {
		if !nc.IsConnected() {
			return errors.New("audit: not connected to the broker")
		}
		return nil
	}
	return a, func() { stopDriver(); _ = nc.Drain() }, nil
}

// mount serves the driver's handler at path on an in-memory transport and returns the port's client and the function that stops
// it. Every port is called through its generated client, also when the driver runs here; atoom ships no Go helper for this
// (socket/docs/in-process.md), so the transport is the few lines of that page, as session's internal/atoomx has them.
func mount(path string, h http.Handler) (transportv1alpha1connect.TransportServiceClient, func()) {
	l := &memListener{conns: make(chan net.Conn), done: make(chan struct{})}
	mux := http.NewServeMux()
	mux.Handle(path, h)
	srv := &http.Server{Handler: call.Inherit(mux), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(l) }()
	hc := &http.Client{Transport: &http.Transport{DialContext: l.dial, MaxIdleConnsPerHost: 64}}
	return transportv1alpha1connect.NewTransportServiceClient(hc, "http://transport", call.ClientOptions()...),
		func() { _ = srv.Close() }
}

type memListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

type memAddr struct{}

func (memAddr) Network() string { return "mem" }
func (memAddr) String() string  { return "mem" }

func (l *memListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *memListener) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *memListener) Addr() net.Addr { return memAddr{} }

func (l *memListener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.conns <- server:
		return client, nil
	case <-l.done:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
