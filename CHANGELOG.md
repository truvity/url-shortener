# Changelog

What changed for someone consuming this repository, newest first, one
heading per tag. The prose bullets are written for a consumer; the commit
subjects under them are the GitHub Release's own list.

## Unreleased

### Added

- **Usage metering and security records for audit's writer, off by default**
  (`audit` in `charts/url-shortener`, and in the `urls` and `redirect`
  configuration). On, `urls` and `redirect` send their records through
  truvity/audit's emitter (`github.com/truvity/audit/emitter` 0.22.0) over
  atoom's `transport/nats` 0.12.0 in the process, to the stream
  `url-shortener-audit`, subject `url-shortener.audit.url-shortener` (both
  values). The action table is `internal/audit/actions.yaml`:
  `url-shortener.link.create` (metered `url-shortener.links.created` when a row
  is written, not on a reuse), `url-shortener.link.redirect` (metered
  `url-shortener.redirects.served` on a 302, not on a 404),
  `url-shortener.link.update`, `.delete` and `.restore` (records only), and
  `url-shortener.usage.sample` (the gauge `url-shortener.links.stored`, the
  links live and unexpired, sent by the hourly CronJob `urls sample` at minute
  5). A metered call fails when its record is not made durable: a create
  answers Unavailable (insert, emit, commit) and a redirect 503. The prober is
  recorded and never metered, and audit with the prober needs the transport on
  for both components it calls. `audit.customer` and `audit.scope` (the
  writer's `AuditLog` scope) have no default and are required when enabled.
  With audit on, `redirect` is not ready while its audit connection is down,
  so an instance that could only answer 503 leaves the Service. Audit is
  forced off in a namespace named `ci-*`, `emp-*` or `*-test`, and off renders
  byte for byte what the chart rendered before.
- **The prober's links expire ten minutes after it creates them**, so the
  links stored (live and unexpired) drop them within one hourly sample: the
  prober is never metered, its links included.
- **`urls catalogue [--release V] [--meters]`** prints the payload of the
  project's `AuditCatalogue` (with `action_meters`) or of its `Meter`
  document; the committed `deploy/audit/audit-catalogue.json` and
  `deploy/audit/meter.json` are held to the table by `just check-catalogue`
  in `drift`. Both are unsigned: the owner signs them before a writer reads
  them.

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
