// Command redirect resolves a short key to a URL and says what happened.
//
// The whole graph is constructed here, in order, with plain constructors. Read
// top to bottom and you know what this process is made of and what it talks
// to; there is no container to ask.
package main

import (
	"github.com/truvity/policy/transport"

	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humafiber"
	"github.com/gofiber/fiber/v3"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"golang.org/x/sync/errgroup"

	policytelemetry "github.com/truvity/policy/telemetry"

	"github.com/truvity/url-shortener/internal/api"
	"github.com/truvity/url-shortener/internal/audit"
	"github.com/truvity/url-shortener/internal/business/redirect"
	"github.com/truvity/url-shortener/internal/business/store"
	"github.com/truvity/url-shortener/internal/config"
	"github.com/truvity/url-shortener/internal/events"
	"github.com/truvity/url-shortener/internal/middleware"
	"github.com/truvity/url-shortener/internal/runtime"
	"github.com/truvity/url-shortener/internal/workloadtoken"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		os.Exit(1)
	}
}

func run() error {
	path := flag.String("config", os.Getenv("CONFIG_FILE"), "path to the configuration file")
	flag.Parse()
	if *path == "" {
		return errors.New("no configuration file: pass -config or set CONFIG_FILE")
	}

	cfg, err := config.LoadRedirect(*path)
	if err != nil {
		return err
	}

	log := runtime.Logger(cfg.Log.Level)
	version, commit := runtime.Version()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Telemetry, from OpenTelemetry's own environment (decision 0006).
	// With no endpoint configured this installs exporters that do nothing,
	// so a laptop and a cluster run the same code down the same path.
	//
	// "error" is this service's own addition to the default span-attribute
	// allow-list: api.Tracing sets it as a boolean on a failed request, and
	// it carries no request data of its own, so it is extended here rather
	// than folded into the package's default list.
	shutdownTelemetry, err := policytelemetry.Start(ctx, policytelemetry.WithAllowedAttributes("error"))
	if err != nil {
		return err
	}
	defer func() {
		// A short grace of its own: the context above is already cancelled
		// by the time this runs, and a flush on a cancelled context sends
		// nothing -- which loses exactly the spans that describe the
		// shutdown somebody is looking into.
		flush, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := shutdownTelemetry(flush); err != nil {
			log.WarnContext(ctx, "telemetry did not flush", slog.String("error", err.Error()))
		}
	}()

	log.InfoContext(ctx, "starting", slog.String("component", "redirect"),
		slog.String("version", version), slog.String("commit", commit))

	// --- what this process talks to ---

	// The connection is read from the environment, and a missing or weaker
	// setting (no CA file, a sslmode below verify-full) is refused HERE, before
	// anything listens: that is a deployment mistake, not a database that is
	// briefly away, and retrying it would only hide it.
	dbConfig, err := runtime.DatabaseConfig(os.Getenv)
	if err != nil {
		return err
	}

	// The probe listener comes up FIRST, before the database is dialled.
	// While the database is away the process is alive and not ready:
	// liveness answers, readiness says why not, and nothing restarts a
	// process that is doing exactly what it should. Exiting here instead is
	// what turned a one-minute database reload into a crash loop.
	var (
		pool     atomic.Pointer[runtime.Database]
		stream   atomic.Pointer[nats.Conn]
		auditing atomic.Pointer[audit.Auditor]
	)
	probes := runtime.Probes(cfg.Probes.Address, func(ctx context.Context) error {
		db := pool.Load()
		if db == nil {
			return errors.New("database: not connected yet")
		}
		if err := db.Health(ctx); err != nil {
			return err
		}
		if nc := stream.Load(); nc == nil || !nc.IsConnected() {
			return errors.New("not connected to the event stream")
		}
		// With audit on, an instance whose audit connection is down could
		// only answer 503: it leaves the Service until the connection is back.
		if cfg.Audit.Enabled {
			a := auditing.Load()
			if a == nil {
				return errors.New("audit: not connected yet")
			}
			if err := a.Ready(); err != nil {
				return err
			}
		}
		return nil
	})

	group, groupCtx := errgroup.WithContext(ctx)
	group.Go(func() error { return runtime.Serve(groupCtx, log, "probes", probes, 5*time.Second) })

	db, closeDB, err := runtime.OpenDatabase(groupCtx, log, dbConfig)
	if err != nil {
		stop()
		_ = group.Wait()
		return startupError(ctx, err)
	}
	defer closeDB()
	pool.Store(db)

	// The mounted identity, if the platform provides one. A nil identity is
	// not an error: it is the default, and it means cleartext. Loaded before
	// the broker is dialled, because the broker may be the first thing that
	// asks for it.
	identity, err := transport.Load(cfg.TLS, log)
	if err != nil {
		return fmt.Errorf("transport identity: %w", err)
	}

	// Workload tokens: nil unless `workloadToken.mode` is dual or token, and
	// then the process does not start without a verifier and an issuer it can
	// reach (see workloadtoken.Setup).
	guard, err := workloadtoken.Setup(ctx, log, cfg.WorkloadToken, identity, "redirect")
	if err != nil {
		return err
	}

	nc, err := connect(cfg.Events.NATS, identity)
	if err != nil {
		return err
	}
	// Drain rather than Close: it finishes what is in flight, which for a
	// publisher is the events of requests already answered.
	defer func() { _ = nc.Drain() }()
	stream.Store(nc)

	js, err := jetstream.New(nc)
	if err != nil {
		return fmt.Errorf("open jetstream: %w", err)
	}
	publisher := events.NewJetStream(js)

	// --- what this process is ---

	storeClient, err := store.NewClient(ctx, log, db.Gorm, db.Do)
	if err != nil {
		return fmt.Errorf("build the store client: %w", err)
	}

	// Off unless the configuration enables it: then a redirect that is not
	// recorded is not served (503).
	auditor, stopAudit, err := audit.Open(cfg.Audit, "redirect", version, identity, log)
	if err != nil {
		return err
	}
	defer stopAudit()
	auditing.Store(auditor)

	manager := redirect.NewManager(log, storeClient, subjectPublisher{
		publisher: publisher,
		subject:   cfg.Events.RedirectSubject,
	}).WithAudit(auditor)
	requestLog := middleware.NewURLRequestMiddleware(log, subjectPublisher{
		publisher: publisher,
		subject:   cfg.Events.RequestSubject,
	})

	routes := func(app *fiber.App) {
		humaAPI := humafiber.New(app, huma.DefaultConfig("URL Shortener", version))
		redirect.RegisterHumaRoutes(ctx, log, humaAPI, manager, requestLog)
		app.Get(api.PathVersion, api.NewVersionHandler("redirect", &api.Version{Version: version, Commit: commit}))
	}

	// Only what arrived over TLS is the guard's; the cleartext listener is the
	// public one and stays anonymous. With the mode off there is no guard and
	// nothing is added.
	var transportGuard fiber.Handler
	if guard != nil {
		transportGuard = guard.Fiber()
	}
	app := newApp(transportGuard, audit.ProberOf(cfg.Audit), routes)

	// --- serving ---

	// The peer listener without certificates, beside whatever the transport
	// serves: plain HTTP, admitting by a workload token alone. An application
	// of its own, because in Fiber a listener cannot be told from another by the
	// request, and this one must never answer as the public one does.
	if cfg.WorkloadToken.PeerAddress != "" {
		peer := newApp(guard.TokenFiber(), audit.ProberOf(cfg.Audit), routes)
		group.Go(func() error {
			<-groupCtx.Done()
			log.InfoContext(groupCtx, "draining", slog.String("server", "api-peer"))
			return peer.ShutdownWithTimeout(runtime.Drain(cfg.Drain.Seconds))
		})
		group.Go(func() error {
			log.InfoContext(ctx, "listening",
				slog.String("address", cfg.WorkloadToken.PeerAddress),
				slog.String("transport", "workload token"))
			if err := peer.Listen(cfg.WorkloadToken.PeerAddress, fiber.ListenConfig{DisableStartupMessage: true}); err != nil {
				return fmt.Errorf("serve peers: %w", err)
			}
			return nil
		})
	}

	group.Go(func() error {
		<-groupCtx.Done()
		// The same drain the probe server gets, for the same reason: an
		// orchestrator keeps sending traffic for a moment after SIGTERM, and
		// a server that stops accepting immediately drops requests that were
		// already in flight.
		log.InfoContext(groupCtx, "draining", slog.String("server", "api"))
		return app.ShutdownWithTimeout(runtime.Drain(cfg.Drain.Seconds))
	})
	// Under `permissive` the service answers on TWO listeners: the
	// cleartext one its current callers use, and an authenticated one the
	// callers move to. One listener cannot be both, so an edge migrates in
	// three steps — this server adds its authenticated port, its callers
	// move across, and the cleartext one goes.
	//
	// Under `strict` there is one listener and it is this one, with TLS.
	// The protocol changes and the address does not, so nothing downstream
	// has to be told a new port.
	if identity.Mode() == transport.Permissive {
		group.Go(func() error {
			log.InfoContext(ctx, "listening",
				slog.String("address", cfg.TLS.Address),
				slog.String("transport", "authenticated"))

			if err := app.Listen(cfg.TLS.Address, runtime.ListenTLSWith(guard.ServerTLS(identity.Server()))); err != nil {
				return fmt.Errorf("serve authenticated: %w", err)
			}

			return nil
		})
	}

	group.Go(func() error {
		plain := fiber.ListenConfig{DisableStartupMessage: true}
		if identity.Mode() == transport.Strict {
			plain = runtime.ListenTLSWith(guard.ServerTLS(identity.Server()))
		}

		log.InfoContext(ctx, "listening",
			slog.String("address", cfg.Listen.Address),
			slog.String("transport", string(identity.Mode())))

		if err := app.Listen(cfg.Listen.Address, plain); err != nil {
			return fmt.Errorf("serve: %w", err)
		}

		return nil
	})
	return group.Wait()
}

// newApp is one application of this service: a guard (nil adds none), who the
// caller is for the audit records, a trace and metrics, and the routes.
//
// The guard comes FIRST: a caller it refuses must not continue a trace (the
// tracing trusts the incoming context) nor add to the request metrics, and the
// caller of a request without TLS is what the guard verified.
//
// Every request carries its caller for its record: the prober's account, as its
// certificate or its workload token names it, is recorded and never metered; the
// public route reaches the cleartext listener, where nobody is known.
func newApp(guard fiber.Handler, prober audit.Prober, routes func(*fiber.App)) *fiber.App {
	app := fiber.New()
	if guard != nil {
		app.Use(guard)
	}
	app.Use(func(c fiber.Ctx) error {
		c.SetContext(audit.WithCaller(c.Context(), prober.Of(c.Context(), c.RequestCtx().TLSConnectionState())))
		return c.Next()
	})
	// A span per request, and the incoming trace continued.
	app.Use(api.Tracing())
	// The request duration histogram, by route template and status.
	app.Use(api.RequestMetrics("redirect"))
	routes(app)
	return app
}

// subjectPublisher binds a publisher to one subject, because the business
// code should not have to know which subject its events belong on — that is a
// deployment's decision and it arrives as configuration.
type subjectPublisher struct {
	publisher events.Publisher
	subject   string
}

func (s subjectPublisher) PublishEvents(ctx context.Context, batch []events.Event) error {
	out := make([]events.Event, 0, len(batch))
	for _, e := range batch {
		e.Subject = s.subject
		out = append(out, e)
	}
	return s.publisher.PublishEvents(ctx, out)
}

// startupError is what run returns when start-up did not finish. A signal
// that arrived during the wait is a request to stop, not a failure.
func startupError(ctx context.Context, err error) error {
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		return nil
	}
	return err
}

func connect(cfg config.NATS, identity *transport.Identity) (*nats.Conn, error) {
	opts, err := runtime.NATSOptions("url-shortener-redirect", cfg.TokenFile)
	if err != nil {
		return nil, err
	}

	// A certificate, when the platform asks for one, is the credential:
	// the chart sends no token alongside it, so a certificate the broker
	// cannot map fails here rather than succeeding as somebody else.
	if cfg.TLS.CAFile != "" {
		withIdentity, err := runtime.NATSIdentity(identity, cfg.TLS.CAFile, cfg.TLS.ServerName)
		if err != nil {
			return nil, err
		}

		opts = append(opts, withIdentity)
	}

	nc, err := nats.Connect(cfg.URL, opts...)
	if err != nil {
		return nil, fmt.Errorf("connect to the event stream: %w", err)
	}
	return nc, nil
}
