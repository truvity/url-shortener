# Changelog

What changed for someone consuming this repository, newest first, one
heading per tag. The prose bullets are written for a consumer; the commit
subjects under them are the GitHub Release's own list.

## v1.61.0

### Added

- **Under `availability: high`, a PodDisruptionBudget covers every replicated
  component.** The chart used to render budgets for `redirect` and `stat` only.
  It now renders one for each of `redirect`, `urls`, `web`, `stat` and `log`,
  each selecting that component's own pods, with `disruption.maxUnavailable`
  (default 1), so a node drain that would evict both replicas of any of them is
  held back. The five components come from one shared list, so a component
  sized for replicas is budgeted with it. The prober is not one of them: it is a
  single replica.
- **A budget renders only for a component that runs two or more replicas.** The
  chart reads the replica count the Deployment gets, so an explicit
  `replicas.<component>` of 1 (or 0) drops that component's budget along with
  its second replica.

### Changed

- **`disruption.enabled: true` with `availability: single` no longer renders
  budgets.** Every component then runs one replica, and a budget on one replica
  can only wedge a node drain, so none is rendered. It used to render budgets
  for `redirect` and `stat`. `availability: single` with no `disruption` value
  renders unchanged, and `disruption.enabled: false` still drops every budget.

## v1.60.0

### Added

- **The quota counters live in an additional PostgreSQL database of the
  service's own cluster.** The counters are rows in the schema `quota` of a
  second database (`atoom_primary`, with its own owner and app roles and client
  certificates), kept by atoom's PostgreSQL store driver linked into the `urls`
  process. The platform provides the database and hands it to the chart under
  `postgres.extraDatabases.atoom` (`host`, `database`, `ownerSecret`,
  `appSecret` and an optional `serverCASecret`, the same keys as the release's
  own interface). `urls` opens a second, small pool to it (4 connections) as the
  app role. The migration Job makes the schema from the driver's own DDL as the
  owner and grants the app role `USAGE` on the schema and row rights on its
  tables, and nothing else. The infra chart accepts `postgres.extraDatabases`
  and renders nothing for it. Counters are derived and approximate: a change of
  the driver's tables drops the schema and starts them from zero.
- **Customers' limits live in the main database.** A limit is product data, so
  it stays with the rest of the product's data in the table
  `urls.customer_limits` (product, scope, scope id and meter, with the ceiling,
  the time of the write and an optional instant the limit takes effect). The
  main migration creates it on every release, whatever the quota mode is, and
  the app role gets its rights through the grants that already cover the schema
  `urls`. Limits are read through the `quota.Limits` interface over that table,
  and the implementation passes quota's own `limitstest` contract.
- **`quota.mode: off | admin | on` says how far admission goes.** `off` (the
  default) opens and mounts nothing. `admin` opens the counters and the quota
  block and counts nothing, so every create is admitted and a customer's limit
  can be set before counting starts. `on` counts and refuses at the ceiling, as
  `quota.enabled: true` did. Quote the value in YAML: a bare `off` or `on` is a
  boolean, which the values schema refuses. `admin` and `on` need the counters'
  database: the chart refuses to render without `postgres.extraDatabases.atoom`,
  and `urls` refuses to start without it.
- **The integration suite's lanes get a second database release.** A lane
  installs `<release>-atoom-db` beside `<release>-db`, passes it to the
  application as `postgres.extraDatabases.atoom`, and uninstalls, resets, holds,
  repairs and sweeps it with the rest, so a lane is now four releases.
  `E2E_QUOTA_MODE` (`admin` or `on`) turns quota on for a lane, counting against
  the lane's own name as its customer. The lane name may now be 18 bytes at most
  (the counters' grants Job has the longer name), and a lane ending in `-atoom`
  is refused. `docs/integration-testing.md` describes it.

### Changed

- **The counters are no longer kept in DynamoDB, and `quota.enabled`,
  `quota.table` and `quota.region` are gone.** The DynamoDB implementation of
  admission is removed from the code and the `store/dynamodb` module and the
  DynamoDB client from `go.mod`; it is not left as an option. The values schema
  refuses the old keys, so a release that still sets `quota.enabled` fails at
  render instead of running with admission off.
- **Dependencies.** `truvity/quota` is v0.2.0 (from v0.1.0), atoom is v0.16.1
  (from v0.16.0), and the atoom PostgreSQL store driver (`store/postgres`)
  replaces `store/dynamodb`. The test PostgreSQL now runs with fsync on, which
  the driver requires.

## v1.59.0

### Added

- **`urls` asks truvity/quota for admission before it creates a link.** With
  `quota.enabled: true`, `Create` asks the quota block, linked into the `urls`
  process, for one unit of `url-shortener.links.created` before it writes a NEW
  link; a URL that is already shortened, a malformed request or a taken key
  costs nothing. The plan embedded in the binary allows 100 links per customer
  per month and fails closed. At the ceiling `Create` answers
  `resource_exhausted`; when the counters cannot be reached it answers
  `unavailable` and writes nothing. The counters are the items of one DynamoDB
  table that the deployment makes and names: `quota.table` and `quota.region`
  are required when enabled (the chart refuses to render without them), and
  `quota.customer` is the counter's scope id (empty means `internal`). The pod
  uses the SDK's ambient credentials, which in a cluster are the Pod Identity
  role of the `urls` ServiceAccount; there is no Secret to set. It is OFF by
  default (`quota.enabled: false`): a release that does not set it renders no
  `quota` key, builds no AWS client and behaves as v1.58.0 did.
- **A client's retry of a create counts once.** `CreateRequest` takes an
  optional `operation_id`, a canonical lower-case UUIDv7 that a client makes
  once per operation and repeats on every retry of it, so a timeout or a
  dropped connection is not counted twice. Without one the service makes its
  own and a retry counts again. An id that is not a lower-case UUIDv7, or whose
  time is more than 2 minutes ahead of the service's clock or more than 1 hour
  behind it, is refused with `invalid_argument`, so a retry replays for an hour
  at most. The id is checked whether or not quota is on, so a client can start
  sending it before the switch is turned on.
- **The front end answers a quota refusal with 402 and a retry time.** `POST
  /api/urls` no longer turns every refusal into a 400. A customer at its
  ceiling gets 402 with `Retry-After` set to the time the counter starts again
  (an HTTP date) and the same time in the JSON body as `resetsAt`; counters that
  cannot be reached get 503; a `resource_exhausted` that did not come from the
  quota block gets 429. Every other refusal stays 400 with the service's
  message.
- **A NetworkPolicy so only the release's own callers reach `urls`.** With
  `networkPolicy.urls.enabled: true` the chart renders a NetworkPolicy that
  admits ingress to `urls` on its two serving ports (8080 and `tls.port`) from
  this release's own `web` and `stat`, from the prober when `prober.enabled`,
  and from the peers listed in `networkPolicy.urls.extraFrom` (the network
  counterpart of `tls.peers.urls`; name an outside caller such as the
  integration suite there). Egress and the probes port are untouched. It is
  OFF by default, and a NetworkPolicy adds to the policies already selecting
  the pod rather than removing what they admit.
- **Lane recipes for the integration suite.** `just up`, `down`, `status`,
  `url`, `logs`, `sleep`, `wake` and `reset` bring up and run a lane, one per
  person or CI run (`emp-<slug>` or `ci-<run id>`), with its own releases,
  database and host; the suite itself is `just e2e-test`. The old
  `e2e-install`, `e2e-uninstall` and `e2e` recipes stay for one release.
  `docs/integration-testing.md` describes the lanes.

### Changed

- **The chart renders a read-only root file system and no API token for every
  component.** The `service-lib` dependency moves to 1.59.0 (and
  `truvity/policy` to v1.59.0), whose rendering sets `readOnlyRootFilesystem`
  on every container and `automountServiceAccountToken: false` on every pod.
  No component writes outside its own volumes. The loaders' schemas
  (`schemas/`, `python/`, `ts/`) are regenerated at the same release.
- **The integration suite's holds and waits are more robust.** A sleeping
  lane is held against the platform's TTL sweep, a foreign hold is given back
  after ours extended it, half-finished releases of an interrupted run are
  repaired before the next `up`, uninstalls and rollouts use `helm` 4's legacy
  wait and plain `get` polling so the suite's role needs no watch permission,
  and a stale `ProgressDeadlineExceeded` no longer fails a rollout.
- **Dependencies.** `golang.org/x/net` is v0.64.0, `truvity/cnpg/v2` is
  v2.44.0, the non-major Go, Python and web updates, the lock
  file maintenance and the devbox packages are current, and the devbox
  `sluisctl` is 1.89.0. This also releases the dependency updates the pending
  v1.58.1 heading would have carried.

### Fixed

- **The integration suite runs again on Helm 4.** `helm list` is called without
  the `--all` flag Helm 4 removed (Helm 4 lists every release state by
  default), and a failing helm call now reports helm's own error.
- **`golang.org/x/net` v0.64.0 for GO-2026-7051.** The vulnerable version is
  gone from the build.
- **`stat` starts on a read-only root file system.** Its embedded web server
  creates a temporary directory under `/tmp` at start-up, so the chart gives
  `stat` a small writable `/tmp` (an `emptyDir` of 64Mi) while the root stays
  read-only.

## v1.58.0

### Fixed

- **An expired link no longer redirects.** `GET /r/{url_key}` answers an
  entry whose `expires_at` is at or before now with 404, as it answers a
  deleted or unknown key; it used to redirect it. `Resolve` gives an expired
  key the same error as a deleted one. The owner's reads (`Get`, `List`) still
  return the entry with its `expires_at`, and an entry without `expires_at`
  never expires.

## v1.57.0

### Added

- **The shared PostgreSQL clusters' interface** (`charts/url-shortener`,
  `charts/url-shortener-infra`; truvity/arch D-1680, D-1793, D-1795). With
  `postgres.host` set (the platform's explicit interface
  `postgres: {host, database, ownerSecret, appSecret, serverCASecret}`,
  truvity/kernel#4998), `url-shortener-infra` renders no Cluster and no role,
  and refuses a `cnpg-database` role entry beside the platform's database
  release; `redirect` and `urls` sign in as `<database>_app` and the migration
  Job as `<database>_owner`, each with its role's client certificate and no
  password, and the migration grants `_app` its schema rights. Without
  `postgres.host` both charts render what they did (the goldens are unchanged).
- **A test install's Cluster can bring its own client CA** (`postgres.clientCA`
  in `url-shortener-infra`): the namespaced Issuer `<release>-pg-client`, a
  replication certificate, certificate-only `pg_hba` and a placeholder initdb
  database, so a CI run installs the platform's database release
  (`cnpg-database` 2.43.0) into it. The integration suite now installs
  `-infra`, then `<release>-db`, then the application, and tears down in
  reverse.

### Moving an install's data

Devel starts with an EMPTY database on the shared cluster (no copy). On stage
and prod, once, in each environment's window: `pg_dump --format=custom
--no-owner --no-privileges` of the old database, `pg_restore` as
`url_shortener_primary_owner` into `url_shortener_primary` in `primary-pg`,
then the migration Job re-applies the grants and reports the schema up to date.

## v1.56.1

### Fixed

- **`stat` starts again: the OpenTelemetry versions agree.** v1.56.0 took the Spring
  Boot starter to 2.34.0 (built on SDK and API 1.68.0) while the build still pinned
  `opentelemetry.version` at 1.65.0, so the pod died at startup with a
  `NoClassDefFoundError` (`io/opentelemetry/common/impl/ConfigUtil`) out of
  `autoConfiguredOpenTelemetrySdk`. The pin is 1.68.0 and the two `-alpha`
  instrumentation modules are 2.34.0-alpha, the same release as the starter.
  A new test starts the application context with the starter's auto-configuration, so a
  mismatch fails the build rather than the rollout; Renovate now moves the starter,
  the instrumentation modules and the SDK pin in one pull request.

## v1.56.0

### Added

- **The route takes a list of parents: `exposure.parentRefs`.** A route that moves
  between gateways (the shared fleet Gateway to a per-vendor one, later an internal
  load balancer) with one parent leaves the old and joins the new in the same
  apply, and the gap is an outage. With a list it names both while traffic moves
  and one afterwards. It is read only when `route.parentRef` is not set, and has
  the same shape as `exposure.parentRefs` of the other charts of the platform
  (`name`, `namespace`, `sectionName`, `kind`, `group`); `group` and `kind` are
  always rendered (`gateway.networking.k8s.io`, `Gateway` when left out), so Argo CD
  sees no drift. `route.parentRef` is unchanged and renders the same bytes. The
  chart renders no ingress NetworkPolicy, so there is nothing else to admit.

## v1.55.2

### Changed

- Dependency lock file maintenance (automatic patch release).

## v1.55.1

### Fixed

- **The image prune deletes the attestations of the pruned images too.**
  Before, a pruned image left its attestation manifests behind in the
  registry.

### Changed

- Dependency updates: lock file maintenance and docker/setup-buildx-action
  v3.12.0 (automatic patch release).

## v1.55.0

### Changed

- **The repository moved.** The worked example was `examples/url-shortener` in
  truvity/policy until v1.54.2 (2026-10-22) and is now this repository, with
  its history (tags dropped). The Go module path is
  `github.com/truvity/url-shortener`. Nothing imported the old one.
- **The charts and images are published from here.** `url-shortener` and
  `url-shortener-infra` go to the same packages as before
  (`ghcr.io/truvity/charts/url-shortener` and `…/url-shortener-infra`), so a
  consumer's version range is unchanged and this is the next version after
  policy's last. The images move to `ghcr.io/truvity/url-shortener/<component>`;
  the images of earlier chart versions stay where they were, pinned by digest.
- **The library chart is no longer in this tree.** `service-lib` is truvity/policy's
  and the charts depend on its published archive at the version of the policy
  Go module in `go.mod`.
- **The TypeScript, Python and Kotlin configuration loaders moved with it and
  are no longer published** (no npm package, no wheel). The components here
  consume them in place; their fixtures and shared schemas come from the policy
  module at the pinned version.

### Added

- **An integration suite that uses the devel cluster through two doors**: the
  Kubernetes API and the release's public host, with no access to the database,
  the broker or the bucket from the test process. It replaces the suite that ran
  against a local kind cluster. The migration and the two database roles are
  tested against a local PostgreSQL (`internal/migration`). See
  `docs/integration-testing.md`.
- The workflows run on GitHub-hosted runners only, and a pull request from a
  fork runs the plain check alone.

### Removed

- The kind-box lane and its fixture, the in-cluster `e2e` image, the trace-store
  test (a third door) and the transport-identity helper that only the in-cluster
  suite used.
