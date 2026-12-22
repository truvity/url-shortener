// Package devel is the integration suite's deploy half: it installs a
// lane's release of the two charts into a namespace of the devel cluster (the
// shared test namespace, whose one database Cluster the lanes' database
// releases fill; see ResolveLane and shared.go), and says where the lane
// answers.
//
// THE TWO DOORS. The test process touches a release through exactly two
// doors and nothing else:
//
//  1. the Kubernetes API, with `sluisctl kube-token --audience k8s:devel`
//     (kubeconfig written by hack/kubeconfig.sh): helm install and
//     uninstall, rollout status, pod logs;
//  2. the lane's PUBLIC host, https://<host label>.<installs domain>, with
//     `sluisctl token --audience devel:url-shortener` (a second exchange).
//
// No ClusterIP, no database DSN, no bucket and no in-cluster DNS name in the
// test process. In a workflow both credentials are a GitHub OIDC exchange
// (`id-token: write` is the only requirement); on a laptop they are the
// `sluisctl login` session. Nothing is stored and nothing rotates.
//
// NO ESTATE PARTICULARS HERE. This repository is public and its leak canary
// refuses internal host names, so the cluster's API endpoint, the installs
// domain, the issuer and the archive bucket arrive through the environment
// (repository variables in the workflow); see FromEnv.
package devel

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// App is the name the charts and the release names are built on.
	App = "url-shortener"

	// Kubecontext is the context hack/kubeconfig.sh writes.
	Kubecontext = "devel@oidc"

	// Audience is the pseudo-customer audience a release's public host
	// accepts (the gateway's JWT policy on the installs ListenerSet).
	Audience = "devel:" + App

	// ClusterAudience opens the Kubernetes API.
	ClusterAudience = "k8s:devel"

	// DefaultNamespace is the namespace a lane lives in unless E2E_NAMESPACE
	// says another: the shared test namespace, for CI and for people (see
	// shared.go).
	DefaultNamespace = SharedNamespace

	// StandingS3Account is the namespace's standing ServiceAccount that has
	// the only Pod Identity association in a CI namespace: the archiver runs
	// as it, so it can write under the shared test bucket's prefix for this
	// namespace. A test install owns no AWS object (a tenant cannot apply
	// ACK resources).
	StandingS3Account = "tenant-test-s3"

	// ParentName names the ListenerSets a release's route attaches to: the
	// per-install wildcard group, one per Gateway (ParentNamespaces).
	ParentName = App + "-installs"

	// NATSAudience is the audience of the ServiceAccount token the
	// consumers present to the broker.
	NATSAudience = "nats"
)

// ParentNamespaces are the namespaces of the ListenerSets a release's route
// attaches to, in order (exposure.parentRefs). Two while devel's per-install
// wildcards move from the old `public` Gateway (envoy-gateway-system) to the
// shared per-company Gateway (edge-shared-generic-cloudflare):
// the route names both, so the move has no gap. Once the company one carries
// the traffic the envoy-gateway-system entry goes.
func ParentNamespaces() []string {
	return []string{"envoy-gateway-system", "edge-shared-generic-cloudflare"}
}

// Config is everything an install needs from outside the repository.
type Config struct {
	// Namespace is the namespace the lane lives in (E2E_NAMESPACE; else the
	// shared test namespace, see ResolveLane).
	Namespace string
	// Lane is the install's lane: ci-<run id> in CI, emp-<slug> for a person
	// (E2E_LANE overrides).
	Lane string
	// Names is everything derived from the component and the lane. Its
	// OwnCluster says where the lane's databases live (E2E_OWN_CLUSTER).
	Names Names
	// Release is the application release, Names.Release.
	Release string
	// InstallsDomain is the wildcard's base: a lane answers at
	// <host label>.<InstallsDomain> (E2E_INSTALLS_DOMAIN).
	InstallsDomain string
	// Issuer is the access issuer's URL for `sluisctl token` (SLUIS_ISSUER).
	Issuer string
	// ArchiveBucket and ArchiveRegion are the shared test bucket the
	// archiver writes under this namespace's prefix (E2E_ARCHIVE_BUCKET,
	// E2E_ARCHIVE_REGION).
	ArchiveBucket string
	ArchiveRegion string
	// ChartsDir holds the packaged charts (E2E_CHARTS_DIR, default dist/charts).
	ChartsDir string
	// TTL is the optional gemaal ledger time-to-live stamped on the three
	// releases, a Go duration (E2E_TTL); absent, the tier default applies.
	TTL string
	// CI is true in a CI run: its lane is disposable.
	CI bool
	// ForceConflicts adds helm's --force-conflicts to the upgrades; set by
	// Install and Reset for a person's lane on helm 4 or newer (see
	// WithHelmFlags).
	ForceConflicts bool
	// LegacyWait makes the upgrades wait with `--wait=legacy`; set by Install
	// and Reset on helm 4 or newer, CI included (see WantsLegacyWait).
	LegacyWait bool
	// QuotaMode is how far the lane's `urls` goes with quota: off (the
	// default), admin or on (E2E_QUOTA_MODE). Off, nothing of the counters'
	// database is opened by the service, though its release is installed and
	// the migration makes its schema. Admin and on count against the lane's
	// OWN customer (see AppSet), never the installation's.
	QuotaMode string
	// Admin installs the lane with the front end's admin endpoints and what
	// they need (E2E_ADMIN=on; see adminSet): the URL service's transport
	// strict, the web ingress policy admitting only the gateway's proxy, and
	// the gateway's admin rule. TLSTrustDomain, GatewayNamespaceLabels and
	// GatewayPodLabels come from the environment, never from this repository.
	Admin                  bool
	TLSTrustDomain         string
	GatewayNamespaceLabels []Label
	GatewayPodLabels       []Label
	// SleepHold is how long `sleep` holds the lane against the platform's
	// TTL sweep (E2E_SLEEP_HOLD, default 7d); WakeHold is the grace `wake`
	// leaves a woken lane (E2E_WAKE_HOLD, default 14h). See Sleep.
	SleepHold time.Duration
	WakeHold  time.Duration
}

// requiredVariables are the estate's particulars an install, a test and a
// URL need. The read-only and removal verbs (status, logs, sleep, wake, down)
// need only the lane, so they use FromEnvLane.
var requiredVariables = []string{"E2E_INSTALLS_DOMAIN", "SLUIS_ISSUER", "E2E_ARCHIVE_BUCKET", "E2E_ARCHIVE_REGION"}

// FromEnv reads the configuration, naming every missing variable at once.
func FromEnv(ctx context.Context) (Config, error) {
	return fromEnv(ctx, os.Getenv, kubectlWhoami, true)
}

// FromEnvLane is FromEnv for the verbs that touch only the lane's own
// objects: the estate's particulars are read when set and not required.
func FromEnvLane(ctx context.Context) (Config, error) {
	return fromEnv(ctx, os.Getenv, kubectlWhoami, false)
}

func fromEnv(ctx context.Context, env func(string) string, whoami func(context.Context) ([]byte, error), strict bool) (Config, error) {
	c := Config{
		InstallsDomain: strings.TrimSpace(env("E2E_INSTALLS_DOMAIN")),
		Issuer:         strings.TrimSpace(env("SLUIS_ISSUER")),
		ArchiveBucket:  strings.TrimSpace(env("E2E_ARCHIVE_BUCKET")),
		ArchiveRegion:  strings.TrimSpace(env("E2E_ARCHIVE_REGION")),
		ChartsDir:      envOr(env, "E2E_CHARTS_DIR", filepath.Join("dist", "charts")),
		TTL:            strings.TrimSpace(env("E2E_TTL")),
	}

	if strict {
		var missing []string

		for _, name := range requiredVariables {
			if strings.TrimSpace(env(name)) == "" {
				missing = append(missing, name)
			}
		}

		if len(missing) > 0 {
			return Config{}, fmt.Errorf("not set: %s (repository variables in the workflow; see .github/workflows/integration.yaml)", strings.Join(missing, ", "))
		}
	}

	switch c.QuotaMode = strings.TrimSpace(env("E2E_QUOTA_MODE")); c.QuotaMode {
	case "", "off", "admin", "on":
	default:
		return Config{}, fmt.Errorf("E2E_QUOTA_MODE %q is not one of off, admin, on", c.QuotaMode)
	}

	if err := adminFromEnv(env, &c, strict); err != nil {
		return Config{}, err
	}

	if c.TTL != "" {
		if _, err := time.ParseDuration(c.TTL); err != nil {
			return Config{}, fmt.Errorf("E2E_TTL %q: %w", c.TTL, err)
		}
	}

	var err error

	if c.SleepHold, err = holdFromEnv(env, "E2E_SLEEP_HOLD", DefaultSleepHold); err != nil {
		return Config{}, err
	}

	if c.WakeHold, err = holdFromEnv(env, "E2E_WAKE_HOLD", DefaultWakeHold); err != nil {
		return Config{}, err
	}

	lane, err := ResolveLane(ctx, env, whoami)
	if err != nil {
		return Config{}, err
	}

	names, err := newNames(Component, lane.Name, lane.OwnCluster)
	if err != nil {
		return Config{}, err
	}

	c.Namespace, c.Lane, c.Names, c.Release, c.CI = lane.Namespace, lane.Name, names, names.Release, lane.CI

	return c, nil
}

// InfraRelease is the infrastructure release of the pair.
func (c Config) InfraRelease() string { return c.Names.Infra }

// Cluster is the database Cluster the lane's databases live in: the shared
// test Cluster, or in own-Cluster mode the one the infra chart renders,
// <infra release>-pg.
func (c Config) Cluster() string { return c.Names.Cluster }

// OwnCluster is true when the lane brings its own Cluster (E2E_OWN_CLUSTER);
// false is the shared test Cluster, the default.
func (c Config) OwnCluster() bool { return c.Names.OwnCluster }

// The database of a test install, in the platform's shape: the platform's
// database release, cnpg-database of
// truvity/cnpg in slot mode, filled into the namespace's shared test Cluster
// (shared.go). That release makes the database <component>_<lane>
// (us_<lane>), its roles _owner and _app, their client certificates and the
// database-level grants; the charts hold no database and no role. The
// services sign in as _app and the migration Job as _owner, by certificate,
// with no password.
//
// Until the lanes moved onto the shared Cluster each had one of its own, in
// the infra release (postgres.clientCA); that stays behind E2E_OWN_CLUSTER=1.
const (
	// CNPGDatabaseChart is the platform's database release chart.
	CNPGDatabaseChart = "oci://ghcr.io/truvity/charts/cnpg-database"

	// CNPGDatabaseVersion pins it.
	CNPGDatabaseVersion = "2.43.0"

	// The slot's component and lane are the install's own (Names.Component
	// and Names.Lane): the database is per lane. The grants Job is named
	// <cluster>-<component>-<lane>-grants and its pods carry that name as a
	// label, so it must stay under Kubernetes' 63-byte label limit. NewNames
	// refuses any pair that would, and the component is the short token
	// Component.

	// clusterDomain is the Kubernetes cluster domain, the chart's default
	// (database.clusterDomain).
	clusterDomain = "cluster.local"
)

// DBRelease is the install's database release.
func (c Config) DBRelease() string { return c.Names.DB }

// DatabaseHost is the read-write Service of the Cluster, fully qualified, the
// name the server certificate CNPG issues for it carries.
func (c Config) DatabaseHost() string { return ClusterHost(c.Cluster(), c.Namespace) }

// DatabaseName is the slot's database, <component>_<lane> with "-" as "_".
func (c Config) DatabaseName() string { return c.Names.Database }

// RoleSecret is a role's (owner or app) client certificate Secret of the slot.
func (c Config) RoleSecret(role string) string {
	return c.Cluster() + "-role-" + c.Names.Component + "-" + c.Names.Lane + "-" + role
}

// ServerCASecret is the Cluster's server authority (key ca.crt): the shared
// Cluster's <cluster>-server-ca, or in own-Cluster mode CNPG's own,
// <cluster>-ca.
func (c Config) ServerCASecret() string {
	if c.OwnCluster() {
		return c.Cluster() + "-ca"
	}

	return SharedServerCA(c.Cluster())
}

// ClientIssuer is the issuer of the roles' client certificates: the shared
// Cluster's ClusterIssuer cnpg-<namespace>-<cluster>, or in own-Cluster mode
// the namespaced Issuer the infra release renders with postgres.clientCA.
func (c Config) ClientIssuer() string {
	if c.OwnCluster() {
		return c.Cluster() + "-client"
	}

	return SharedIssuer(c.Namespace, c.Cluster())
}

// ClientIssuerKind is the kind of ClientIssuer.
func (c Config) ClientIssuerKind() string {
	if c.OwnCluster() {
		return "Issuer"
	}

	return "ClusterIssuer"
}

// AtoomDBRelease is the install's second database release, the one that makes
// the counters' database.
func (c Config) AtoomDBRelease() string { return c.Names.AtoomDB }

// AtoomDatabaseName is the second slot's database, url_shortener_atom_<lane> with "-" as "_".
func (c Config) AtoomDatabaseName() string { return c.Names.AtoomDatabase }

// AtoomRoleSecret is a role's (owner or app) client certificate Secret of the
// second slot, named by the same rule as the first's (RoleSecret).
func (c Config) AtoomRoleSecret(role string) string {
	return c.Cluster() + "-role-" + AtoomComponent + "-" + c.Names.Lane + "-" + role
}

// AtoomDBSet is the values of the second database release: the same Cluster
// as the first, another slot (component url-shortener-atom, the lane's own), so the
// counters have a database, an owner and an app role of their own. The app
// role's connection limit is the counters' pool (4) at one replica, with room
// for the migration.
func (c Config) AtoomDBSet() []string {
	return []string{
		"clusterName=" + c.Cluster(),
		"slot.component=" + AtoomComponent,
		"slot.lane=" + c.Names.Lane,
		"slot.appConnectionLimit=8",
		"reclaimPolicy=delete",
		"clientCertificateIssuerRef.name=" + c.ClientIssuer(),
		"clientCertificateIssuerRef.kind=" + c.ClientIssuerKind(),
		"clientCertificateIssuerRef.group=cert-manager.io",
		"grants.enabled=true",
		"grants.serverCASecret=" + c.ServerCASecret(),
	}
}

// DBSet is the values of the install's database release. The app role's
// connection limit is the two services' pools (redirect 10, urls 20) at one
// replica each (truvity/arch D-1757).
func (c Config) DBSet() []string {
	return []string{
		"clusterName=" + c.Cluster(),
		"slot.component=" + c.Names.Component,
		"slot.lane=" + c.Names.Lane,
		"slot.appConnectionLimit=30",
		"reclaimPolicy=delete",
		"clientCertificateIssuerRef.name=" + c.ClientIssuer(),
		"clientCertificateIssuerRef.kind=" + c.ClientIssuerKind(),
		"clientCertificateIssuerRef.group=cert-manager.io",
		"grants.enabled=true",
		"grants.serverCASecret=" + c.ServerCASecret(),
	}
}

// Host is the release's public host: one label under the installs domain (the
// lane's own label on the shared test Cluster, see HostLabelOf). It is the only
// place a host is built: the install's route, the readiness wait, E2E_URL for the
// test process and the lane report all read it.
func (c Config) Host() string { return c.Names.HostLabel + "." + c.InstallsDomain }

// BaseURL is the release's public base URL.
func (c Config) BaseURL() string { return "https://" + c.Host() }

// ArchivePrefix is where the archiver writes: under this namespace and
// release, because the shared bucket's policy confines a workload to its
// namespace's keys.
func (c Config) ArchivePrefix() string {
	return c.Namespace + "/" + c.Release + "/" + App + "/requests"
}

// Accounts are the ServiceAccounts the install creates itself (the charts'
// own would collide with the standing account the archiver must use):
// one per component but `log`, and the migration's.
func (c Config) Accounts() []string { return accountsOf(c.Release) }

func accountsOf(release string) []string {
	return []string{release + "-redirect", release + "-urls", release + "-web", release + "-stat", release + "-migrate"}
}

// InfraSet is the infrastructure release's values. On the shared test Cluster
// it renders no Cluster and no role (the chart does that for any release that
// is told where its database is, postgres.host); in own-Cluster mode it
// renders the lane's Cluster with a client CA of its own.
func (c Config) InfraSet() []string {
	set := []string{
		// The name the pair shares: the stream and the subjects derive from
		// it, and the application release below is told the same.
		"installName=" + c.Release,
		"tier=test",
		// The broker gives each namespace an account of its own; the stream
		// is created inside it, and one copy is a test's answer. FILE
		// storage, because a namespace's account carries no memory-storage
		// allowance: the stream is created either way and every publish to a
		// memory stream is then refused with "insufficient resources".
		"events.account=" + c.Namespace,
		"events.replicas=1",
		"events.storage=file",
		"events.maxAge=1h",
	}

	if c.OwnCluster() {
		return append(set, "postgres.clientCA=true")
	}

	return append(set, "postgres.host="+c.DatabaseHost())
}

// AppSet is the application release's values. Everything in it is
// test-shaped; production values come from the delivery pipeline.
func (c Config) AppSet() []string {
	set := []string{
		"installName=" + c.Release,
		"tier=test",

		// The database: dialled by its Service, verified against the CA the
		// install published from the Cluster's own authority.
		// The explicit interface of the shared clusters (truvity/arch D-1795),
		// the names the platform hands a release.
		"postgres.host=" + c.DatabaseHost(),
		"postgres.database=" + c.DatabaseName(),
		"postgres.ownerSecret=" + c.RoleSecret("owner"),
		"postgres.appSecret=" + c.RoleSecret("app"),
		"postgres.serverCASecret=" + c.ServerCASecret(),

		// The counters' database, in the shape the platform delivers it
		// (postgres.extraDatabases.<name>, the same keys as above): the
		// migration Job makes the schema of the quota counters in it as its
		// owner, and `urls` opens it as its app role once quota is on.
		"postgres.extraDatabases.atoom.host=" + c.DatabaseHost(),
		"postgres.extraDatabases.atoom.database=" + c.AtoomDatabaseName(),
		"postgres.extraDatabases.atoom.ownerSecret=" + c.AtoomRoleSecret("owner"),
		"postgres.extraDatabases.atoom.appSecret=" + c.AtoomRoleSecret("app"),
		"postgres.extraDatabases.atoom.serverCASecret=" + c.ServerCASecret(),

		// The broker, authenticating with a ServiceAccount token.
		"events.url=nats://nats.nats.svc:4222",
		"events.auth.audience=" + NATSAudience,

		// The archive: the shared test bucket under this release's prefix,
		// closed every few seconds so a test sees its record.
		"archive.bucket.name=" + c.ArchiveBucket,
		"archive.bucket.region=" + c.ArchiveRegion,
		"archive.prefix=" + c.ArchivePrefix(),
		"archive.batch.maxRecords=5",
		"archive.batch.maxSeconds=5",

		// The accounts: made by the install (Accounts), except the
		// archiver's, which is the namespace's standing one.
		"serviceAccount.create=false",
		"serviceAccount.components.log.name=" + StandingS3Account,

		// The route: the public host, on the installs ListenerSets
		// (exposure.parentRefs; route.parentRef.name stays empty, or it
		// would win over the list).
		"route.enabled=true",
		"route.hostname=" + c.Host(),
	}

	for i, ns := range ParentNamespaces() {
		p := fmt.Sprintf("exposure.parentRefs[%d].", i)
		set = append(set,
			p+"name="+ParentName,
			p+"group=gateway.networking.k8s.io",
			p+"kind=ListenerSet",
			p+"namespace="+ns,
		)
	}

	// Quota, when the lane asks for it: the lane counts against its OWN
	// customer (its name), so two lanes and the installation's `internal`
	// never share a counter.
	if c.QuotaMode != "" && c.QuotaMode != "off" {
		set = append(set, "quota.mode="+c.QuotaMode, "quota.customer="+c.Lane)
	}

	set = append(set, c.adminSet()...)

	return set
}

func envOr(env func(string) string, name, def string) string {
	if v := strings.TrimSpace(env(name)); v != "" {
		return v
	}

	return def
}
