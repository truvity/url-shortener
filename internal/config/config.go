// Package config is this service's configuration: one type per binary, each
// with a schema beside it, loaded and validated before anything is built.
//
// The types are hand-written and the schemas are authored. A test asserts
// they describe the same fields, which is the whole of the drift protection —
// see docs/decisions/0003-schemas-not-generators.md for why that is a test
// rather than a generator.
package config

import (
	"errors"

	"github.com/truvity/policy/transport"

	"github.com/truvity/policy/config"

	urlshortener "github.com/truvity/url-shortener"
)

// Read returns one of this service's schemas by file name.
func Read(name string) []byte {
	b, err := urlshortener.Schemas.ReadFile("schemas/" + name)
	if err != nil {
		// Unreachable: the files are embedded at build time, so a missing
		// one fails to compile rather than at run time.
		panic(err)
	}
	return b
}

// ReadPython returns the schema of a component that is not written in Go.
//
// There is one, and it is here rather than beside the others because a
// Python wheel carries only what is inside the package. The chart renders
// its configuration file like any other, and the chart's tests validate it
// like any other — a platform that had to know which language a workload
// was written in would be a platform every new language has to be added to.
func ReadPython(path string) []byte {
	b, err := urlshortener.PythonSchemas.ReadFile(path)
	if err != nil {
		panic(err)
	}
	return b
}

type (
	// Listen is a TCP listener.
	Listen struct {
		Address string `json:"address"`
	}

	// Log is how much this service says.
	Log struct {
		Level string `json:"level"`
	}

	// NATS is a connection, and nothing about what is done with it.
	NATS struct {
		URL       string  `json:"url"`
		TokenFile string  `json:"tokenFile"`
		TLS       NATSTLS `json:"tls"`
	}

	// NATSTLS is how a connection to the broker is secured and
	// authenticated with the service's own workload identity. Empty means
	// neither: the connection is as it was, and the token file, if any,
	// is what authenticates it.
	NATSTLS struct {
		CAFile     string `json:"caFile"`
		ServerName string `json:"serverName"`
	}

	// Consumer is what a durable consumer binds to.
	Consumer struct {
		Stream  string `json:"stream"`
		Durable string `json:"durable"`
		Subject string `json:"subject"`
	}

	// Client is another service this one calls, by address.
	//
	// An address and nothing else: which protocol it speaks is the caller's
	// decision and is in the code, and whether the connection is
	// authenticated is the `tls` block's business. A field per transport
	// option here would be a second place to describe the same thing.
	Client struct {
		Address string `json:"address"`
	}

	// Audit is where the usage and security records of audit's emitter go:
	// a stream and subject of NATS JetStream, made by the deployment of the
	// project's audit writer. Off (absent, or Enabled false), nothing is
	// sent and nothing fails. Only `urls` and `redirect` read it.
	Audit struct {
		Enabled bool   `json:"enabled"`
		NATS    NATS   `json:"nats"`
		Stream  string `json:"stream"`
		Subject string `json:"subject"`
		// Customer is customer_id of every usage event: the customer of
		// this installation. Required when Enabled.
		Customer string `json:"customer"`
		// Scope is metadata.log_name of every record, and the second half
		// of its actor (<component>@<scope>). Required when Enabled.
		Scope string `json:"scope"`
		// Prober is the account the release's prober runs as: a call whose
		// transport identity names it is recorded as the prober's and
		// carries no usage. Nil when the release runs no prober.
		Prober *transport.Peer `json:"prober"`
		// ProberCaller is the same account as a workload token names it, for
		// a call that arrived on the listener without certificates
		// (WorkloadToken.PeerAddress). Nil when there is no such listener or
		// the release runs no prober.
		ProberCaller *WorkloadTokenCaller `json:"proberCaller"`
	}

	// Drain is how long the service may take to finish in-flight work.
	// It is the service's end of ONE number shared with whatever deploys
	// it: the grace period the orchestrator grants is derived from this,
	// and a process that used its own default would be killed at whatever
	// moment that default happened to disagree.
	Drain struct {
		Seconds int `json:"seconds"`
	}

	// TLS is the mutually authenticated transport, when the platform
	// provides one. It is the policy package's own type, so that a service
	// declaring it also gets the loader and the peer check: a second
	// description of the same shape is the thing the config contract exists
	// to prevent.
	//
	// It is NOT part of the shared envelope, and that is deliberate. A
	// migration has no transport to secure, and the counter serves nothing
	// but its probes. A field every service carries and only some can use is
	// a field a deployment sets and watches do nothing — which is what the
	// telemetry block was before it was deleted.
	TLS = transport.Config

	// Migrate is the migration job: no listener, no probes. A job that runs
	// once and exits is not a service.
	Migrate struct {
		Log       Log    `json:"log"`
		OwnerRole string `json:"ownerRole"`
		AppRole   string `json:"appRole"`
		// Counters is the ADDITIONAL database that holds the quota counters.
		// Absent, the job connects to the main database only and never names
		// the second one: a release deployed before the platform has made the
		// database migrates exactly as it did. Present, the job also connects
		// to it (the libpq environment with the ATOOM_ prefix) and makes the
		// schema `quota` there.
		Counters *MigrateCounters `json:"counters,omitempty"`
	}

	// MigrateCounters is the migration's view of the counters' database.
	MigrateCounters struct {
		// OwnerRole is the role of that database that owns its schema.
		OwnerRole string `json:"ownerRole"`
		// AppRole is the role the service connects as, granted on the schema.
		AppRole string `json:"appRole"`
	}

	// Quota is how far link creation goes with truvity/quota. Absent means
	// `off`: no admission, Create runs as it always did and nothing here is
	// read. The counters are in an additional database of the service's own
	// cluster, named by the ATOOM_ libpq environment, so there is nothing to
	// name here but the customer.
	Quota struct {
		// Mode is `off` (the default: nothing is opened), `admin` (the counter
		// store and the quota block are opened and nothing is counted, so that a
		// limit can be set before counting starts) or `on` (creates are counted
		// and refused at the ceiling).
		Mode string `json:"mode"`
		// Customer is the scope id of the counter: the installation's own
		// customer. Empty means `internal`.
		Customer string `json:"customer"`
		// Prober is the account the release's prober runs as: with mode `on`, a
		// create whose verified certificate names it is not counted. Nil when
		// the release runs no prober.
		Prober *transport.Peer `json:"prober"`
		// ProberCaller is the same account as a workload token names it, for a
		// call that arrived on the listener without certificates
		// (WorkloadToken.PeerAddress). Nil when there is no such listener or
		// the release runs no prober.
		ProberCaller *WorkloadTokenCaller `json:"proberCaller"`
	}

	// Limits is who may call LimitsService, the service that reads and sets
	// the customer's link limit.
	//
	// It is narrower than `tls.peers` on purpose: that list admits every
	// component that may reach the listener (web, stat, the prober), and only
	// `web` may change a limit. The list is accounts, as `tls.peers` is, and it
	// is matched against the identity in the caller's verified certificate.
	// Absent or empty admits no one, so a release that was never granted the
	// service exposes nothing.
	//
	// A call on the listener without certificates (WorkloadToken.PeerAddress)
	// has none to match: there it is the verified workload token, matched
	// against Callers by issuer AND subject. Neither list says anything about
	// the other's listener, and an empty one admits no one on its own.
	Limits struct {
		Peers   []transport.Peer      `json:"peers"`
		Callers []WorkloadTokenCaller `json:"callers"`
	}

	// Urls owns the URL tables and serves the RPC boundary over them.
	//
	// It carries no `events` block, which is the shape of the rule rather
	// than an omission: a boundary of ownership is an RPC, and this service
	// is on the answering end of one. It publishes no events and consumes
	// nothing; its `audit` block, off by default, sends audit records to
	// the project's audit writer, which is not an event of this product.
	Urls struct {
		// APIVersion is the envelope's: which version of this document the
		// file is (docs/contracts/config.md, rule 7). Absent is v1, the
		// only version this binary reads, and config.Load refuses any other.
		APIVersion string `json:"apiVersion"`
		Listen     Listen `json:"listen"`
		Probes     Listen `json:"probes"`
		Log        Log    `json:"log"`
		Drain      Drain  `json:"drain"`
		TLS        TLS    `json:"tls"`
		Quota      Quota  `json:"quota"`
		Limits     Limits `json:"limits"`
		Audit      Audit  `json:"audit"`
		// WorkloadToken is who else may call the authenticated listener:
		// callers that carry a cloud-issued workload token instead of (or
		// beside) a certificate. Absent means `off`.
		WorkloadToken WorkloadToken `json:"workloadToken"`
	}

	// Redirect resolves short keys and says what happened.
	Redirect struct {
		// APIVersion is the envelope's: which version of this document the
		// file is (docs/contracts/config.md, rule 7). Absent is v1, the
		// only version this binary reads, and config.Load refuses any other.
		APIVersion string `json:"apiVersion"`
		Listen     Listen `json:"listen"`
		Probes     Listen `json:"probes"`
		Log        Log    `json:"log"`
		Drain      Drain  `json:"drain"`
		TLS        TLS    `json:"tls"`
		Audit      Audit  `json:"audit"`
		// WorkloadToken is who else may call the authenticated listener; see
		// Urls.WorkloadToken.
		WorkloadToken WorkloadToken `json:"workloadToken"`
		Events        struct {
			NATS            NATS   `json:"nats"`
			RedirectSubject string `json:"redirectSubject"`
			RequestSubject  string `json:"requestSubject"`
		} `json:"events"`
	}

	// Prober is the always-on synthetic-traffic loop: no listener of its
	// own, no database, no broker — it walks the same journeys a caller
	// does, over the same two Services `urls` and `redirect` already
	// serve, so a bake window has signal to read even when nothing real is
	// happening. See e2e/journey and
	// e2e/cmd/prober.
	//
	// It DOES carry a `tls` block, on exactly the same terms as the
	// counter's own schema (stat.json): a client either presents an
	// identity or it does not. The chart renders it from the application
	// release's own `tls` block, so the prober cannot disagree with the
	// components it calls. Absent, or `off` (the default), is cleartext, on
	// exactly the same terms as every other component here.
	Prober struct {
		// APIVersion is the envelope's: which version of this document the
		// file is (docs/contracts/config.md, rule 7). Absent is v1, the
		// only version this binary reads, and config.Load refuses any other.
		APIVersion string `json:"apiVersion"`
		Probes     Listen `json:"probes"`
		Log        Log    `json:"log"`
		Drain      Drain  `json:"drain"`
		Interval   string `json:"interval"`
		KeyPrefix  string `json:"keyPrefix"`
		// StatSettle is how long the "stat" journey keeps watching a
		// counter that has reached its expected value; "" means the
		// prober's own default.
		StatSettle string `json:"statSettle"`
		Urls       Client `json:"urls"`
		Redirect   Client `json:"redirect"`
		TLS        TLS    `json:"tls"`
		// WorkloadToken is the token this prober sends, on its calls to an
		// https address (and, with PlainHTTP, to the two configured http
		// ones), as `Workload-Token`. Absent sends none.
		WorkloadToken ProberWorkloadToken `json:"workloadToken"`
	}
)

// LoadMigrate reads the migration job's configuration file, validates it
// against the job's schema, and returns it. A failure names the key.
func LoadMigrate(path string) (Migrate, error) {
	var c Migrate
	return c, config.Load(path, Read("migrate.json"), &c)
}

// LoadRedirect reads the redirect service's configuration file and
// validates it against the service's schema.
func LoadRedirect(path string) (Redirect, error) {
	var c Redirect
	if err := config.Load(path, Read("redirect.json"), &c); err != nil {
		return c, err
	}
	return c, c.WorkloadToken.Validate(c.TLS.Mode)
}

// LoadUrls reads the URL service's configuration file and validates it
// against the service's schema.
func LoadUrls(path string) (Urls, error) {
	var c Urls
	if err := config.Load(path, Read("urls.json"), &c); err != nil {
		return c, err
	}
	return c, errors.Join(c.WorkloadToken.Validate(c.TLS.Mode), c.WorkloadToken.validateLimits(c.Limits))
}

// LoadProber reads the prober's configuration file and validates it against
// its own schema.
func LoadProber(path string) (Prober, error) {
	var c Prober
	return c, config.Load(path, Read("prober.json"), &c)
}
