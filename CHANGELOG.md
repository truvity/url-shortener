# Changelog

What changed for someone consuming this repository, newest first, one
heading per tag. The prose bullets are written for a consumer; the commit
subjects under them are the GitHub Release's own list.

## Unreleased

### Changed

- **Newer library:** `github.com/truvity/quota` 0.7.0. There is no database
  change. With `quota.mode` off, which is the default, the service behaves as
  before, and an operation counts under the same id as before.
- **A malformed `quota.customer` is refused early:** when the chart renders
  (also with `quota.mode` off), and when `urls` starts with `quota.mode` `admin`
  or `on`. Refused: a `/`, more than 128 characters, a character outside
  `A-Z a-z 0-9 . _ : + = @ ~ * -`, an e-mail address and a pseudonym. An
  ordinary id passes.

### Fixed

- **An update no longer shows up as one failed probe.** The prober that a
  rollout stops in the middle of a pass counted its own stop as a failure of
  the service, usually of the `stat` journey. It now logs it and counts
  nothing.
- **No more giving up on the broker.** `urls`, `redirect` and `stat` closed
  their NATS connection for good after two refused logins in a row, and `stat`
  also after an outage of about two minutes; only a restart of the pod brought
  it back. They now keep reconnecting, and `stat` keeps trying to subscribe
  again until it can.

## v1.72.0

### Changed

- **A malformed `audit.customer` is refused early,** when the chart renders and
  when `urls` or `redirect` starts with audit on, and no longer only at the
  first usage event. Refused: a `/`, more than 128 characters, a character
  outside `A-Z a-z 0-9 . _ : + = @ ~ * -`, an e-mail address and a pseudonym.
  An ordinary id passes.
- **Newer libraries:** `github.com/truvity/audit/emitter` 0.34.0 and atoom
  0.45.0. Nothing has to be configured, and the records keep their shape. One
  thing is stricter: an `audit.scope` that is not 1 to 64 letters, digits, `.`,
  `_` or `-`, starting with a letter or digit, does not render, and with audit
  on it stops `urls` and `redirect` at start.

## v1.71.4

### Security

- **The web page ships `ua-parser-js` 1.0.42** (was 1.0.41), which fixes a slow
  regular expression that a crafted browser user-agent string could trigger
  (GHSA-xmcr-vgrj-vxj8). The browser telemetry library reads the visitor's own
  user agent with it; there is nothing to configure.

### Added

- **`urls` says why the quota stores gave no answer.** A warn line, `quota: a
  store gave no answer`, names the call, the meter, what the caller got and the
  cause (an error line when the store refused the call as malformed, which is a
  bug). It is written at most once a minute for each call and outcome. The
  cause is for the log only; what a caller is told has not changed. For the
  counters' database the cause on this line is a code, and what PostgreSQL said
  is on the item driver's own `PostgreSQL failed` line.
- **A counter of admission decisions,** `url_shortener.admission.decisions`, by
  `call`, `outcome` and `store`.

### Fixed

- **The release's own prober is no longer counted in the link quota.** With
  `quota.mode: on`, its creates no longer use up the customer's limit. Every
  other create is counted as before. `urls` knows the prober by its verified
  identity, and this works with audit off too.
- **What to do at upgrade: usually nothing.** One case needs a change: with
  `quota.mode: on`, the prober on, the transport off for `urls` and no peer
  listener that the prober calls, the chart now refuses to render. Turn the
  transport on, turn the prober off, or set `quota.mode` to `admin` or `off`.
  The modes `off` and `admin` render as before.
- **One `operation_id` counts for one link.** The link quota counts an
  `operation_id` together with the `key` and `long_url` of the create. A retry
  that sends the same three is counted once. Nothing to do for a client that
  makes one id for each operation, as the API asks. A create retried while the
  service is being upgraded may be counted twice.
- **Shortening one new URL from several callers at once now works.** Some of
  them got a "not found" or an internal error, and the audit trail could name
  a key that did not exist. Now each is answered as for a URL that is already
  shortened: with the link that exists, or, when the caller asked for another
  key, with "already exists". Nothing to do.

## v1.71.3

### Security

- **atoom v0.44.0 (was v0.27.1). This is a security fix: please update.** The
  audit emitter moves to v0.31.0 and quota to v0.6.0 in the same step.

### Changed

- **Nothing to do at upgrade.** No setting is new or has a new default, the
  database tables of the quota counters are the same, so old and new pods can
  serve side by side and a rollback works, and the messages sent to the broker
  are the same.
- With workload tokens, when an issuer's key set is long overdue for a refresh
  (older than twice its refresh interval), a request now waits up to 2 seconds
  for the new one. A token file over 64 KiB is refused.

## v1.71.2

### Fixed

- **`stat` is given time to start.** The counter runs on the JVM and can take
  more than 20 seconds to listen, longer than its liveness check waited, so it
  could be restarted in the middle of starting, several times over, and an
  install stayed unready meanwhile. Its container now has a startup check on
  `/health/live` that allows 120 seconds; liveness and readiness count after it
  passes and are unchanged.

## v1.71.1

### Fixed

- **Audit records name their emitter as their actor.** With audit enabled,
  `urls` (also `urls sample`) and `redirect` sent each message as
  `url-shortener`, while the record inside named `<component>@<scope>`. Audit's
  writer requires the two to be equal, so it would refuse every record. Each
  message is now sent as `urls@<scope>` or `redirect@<scope>`. A writer or
  broker rule that names the emitter `url-shortener` has to name these instead.

## v1.71.0

### Added

- A third chart, `url-shortener-notes`, released at the same version as the
  pair: one ConfigMap with a note, for a platform that installs a further chart
  beside the product. Nothing else changes, and nothing has to install it.

## v1.70.0

### Added

- **A release that needs no certificate.** `workloadToken.peerListener` gives
  `urls` and `redirect` a second peer listener: plain HTTP on port 8444, at the
  Services `<release>-urls-peer` and `<release>-redirect-peer`, admitting by a
  workload token only. Once `web`, `stat` and the prober call it, `tls.mode` can
  be `off` while `workloadToken.mode` is `token`, and then none of the workloads
  mounts a certificate. The default is `off`, and the render of an existing
  install does not change.
- Without a certificate the token says who calls: `LimitsService` admits this
  release's front end by its issuer and subject, and the prober's calls are
  recorded as the prober's and never metered. `workloadToken.ownIssuer` names
  the issuer of the release's own accounts, needed only when more than one is
  listed.
- `networkPolicy.redirect`: the public port of `redirect` from the gateway, its
  peer ports from the prober and named callers alone. The peer listener needs
  this policy and that of `urls`, and the render is refused without them.
- To move a running install, take one step at a time, each after the pods of the
  one before are gone: (0) this version with the values unchanged and
  `workloadToken.mode: token`; (1) `workloadToken.peerListener.mode: serve` with
  `networkPolicy.urls` and `networkPolicy.redirect` enabled; (2)
  `workloadToken.peerListener.mode: call`; (3) `tls.mode: off`. The way back is
  the same list upwards, and an older version comes only after step 0. The
  callers then no longer verify who answers them, and this chart no longer
  encrypts those calls: see `workloadToken` in values.yaml.

## v1.69.2

### Fixed

- **A workload token may say `typ: JWT` or `at+jwt`.** An issuer whose `types`
  list is empty or absent now accepts a token with no `typ`, `JWT` or `at+jwt`;
  before, only one with none, so a caller of an issuer that writes a `typ` was
  refused with reason `typ`. A list that names types accepts only those.
- **`dual` shows what `token` would refuse.** A call admitted by its
  certificate has its `Workload-Token` checked too. The call is admitted
  whatever the check finds, and the check adds at most 100 ms to it. The new
  counter `url_shortener_workload_token_shadow_total` (`result`, `reason`;
  a call without a token is `no_token`) holds the results, and a refusal is
  logged at WARN, once a minute for each reason and caller. The counter of
  decisions, `url_shortener_workload_token_checks_total`, is unchanged.
- The log line of a refused token carries `claimed_typ` beside `claimed_iss`
  and `claimed_sub`.

## v1.69.1

### Fixed

- **The infra chart's egress rules select the application's pods.** The rules
  for the object store and for the identity check selected pods by the infra
  release's own name. Where the two charts are installed under different names
  they matched no pod. They now use `installName`, as the rest of the chart
  does. With one name for both releases nothing changes.

## v1.69.0

### Changed

- The page follows the UI contract of truvity/policy: a top bar, a title and a
  line of help on each view, a light and a dark scheme that follow the system,
  a skip link, loading and empty states that say what is happening, dates with
  the month as a word, and a list of links that stacks on a phone instead of
  scrolling sideways. The admin page links back to the links. No key of the
  configuration or of a chart changes.

### Fixed

- The admin page says that no answer came, instead of the browser's own error,
  when the server cannot be reached.

## v1.68.3

### Changed

- The service takes atoom v0.27.1, under its `atoom.id/` module paths, with
  quota v0.5.1 and the audit emitter v0.30.0, which are built on the same
  paths. The database schema, the counters and the messages sent are unchanged,
  so instances of the old and the new version can run side by side during a
  rollout.

## v1.68.2

### Changed

- The list of links is newest first, from the URL service (`List`) and on the
  page. It was ordered by short key, so a new link could be beyond the first
  page of 50 and missing from the page.
- The page says which short link a create made, with a button to copy it.
- The page leaves out expired links and the synthetic traffic's links unless
  "Show probe and expired links" is on (`ListRequest.live_only`, off by
  default).

### Fixed

- Creating and retiring a link from the page sends `X-Requested-With`, so a
  sign-in proxy that requires it accepts the request.
- A 401, a 403, a sign-in page or no answer at all gives a message that says
  what to do.

## v1.68.1

### Changed

- The page's header shows the signed-in person's e-mail address under the
  name, when `web.account` is set and the answer has both. It showed the
  name alone.

## v1.68.0

### Added

- **Who is signed in, and a "Sign out" link, in the page's header, off by
  default** (`web.account` in `charts/url-shortener`; `account` in
  `web.yaml`). Set `whoamiPath` and `signOutPath`, both or neither, to paths on
  the page's own origin. Display only. With neither set the render and the
  page are unchanged.

## v1.67.0

### Added

- **Further host names for the short links, off by default**
  (`route.linkHosts` in `charts/url-shortener`). `hostnames` lists names
  that serve `/r/` and nothing else, as one more HTTPRoute,
  `<release>-links`; `parentRef` is the listener they attach to. The site is
  not on them: its sign-in policy targets the release's own route. With no
  names the render is unchanged.

### Changed

- Dependency updates.

## v1.66.0

### Added

- **The release's own traffic and its database's ingress, as explicit
  policies, off by default.**
  - `networkPolicy.inRelease` in `charts/url-shortener` renders
    `<release>-in-release`. Every pod of the release takes ingress from, and
    sends egress to, the release's other pods on any port. It also reaches
    the instances of the CNPG clusters in `postgresClusters` (this
    namespace) on 5432.
  - `networkPolicy.databaseClients` in `charts/url-shortener-infra` renders
    `<install>-database-clients`. It admits the application release's pods,
    by `app.kubernetes.io/instance`, into the named clusters' instances on
    5432. Use it for a cluster whose instances already carry the platform's
    ingress policy.
  - Turn both on only where the platform already restricts these pods: a
    policy that lists a direction isolates the pods it selects in that
    direction.
  - Off renders byte for byte what the charts rendered before.
- **Usage metering and security records for audit's writer, off by default**
  (`audit` in `charts/url-shortener`, and in the `urls` and `redirect`
  configuration). On, `urls` and `redirect` send their records through
  truvity/audit's emitter (`github.com/truvity/audit/emitter` 0.27.0) over
  atoom's `transport/nats` in the process, to the stream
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
  in `drift`. They are payloads, which audit's configuration loader reads as
  they are: the deployment publishes each as a plain document (`kind`, `seq`,
  `payload`) to the writer's configuration source.
- **`web` and `stat` send a workload token to `urls`, off by default.** With
  `web.workloadToken.audience` or `stat.workloadToken.audience` set (the
  audience of `urls`), the pod projects a ServiceAccount token (600 s) and its
  `workloadToken.tokenFile` configuration names it; the front end and the
  counter read it for every call and send it as `Workload-Token` on their https
  calls to `urls`, beside the certificate and never over cleartext, so `urls`
  in `workloadToken.mode: token` admits them. List the accounts
  `<release>-web` and `<release>-stat` in `workloadToken.callers`; the chart
  still refuses the release's own `urls`, `redirect` and a `default` account
  there. Needs the transport on for `urls`. Empty renders byte for byte what
  the chart rendered before.
- **An egress rule for the workload-token issuers, off by default**
  (`networkPolicy.workloadTokenEgress` in `charts/url-shortener`). On, and
  while `workloadToken.mode` is not off, the chart renders the NetworkPolicy
  `<release>-workload-token-egress`. It selects `urls` and `redirect` (each
  whose transport is on) and allows TCP 443 to `0.0.0.0/0` outside `except`,
  so they can fetch the issuers' discovery documents and key sets. `except`
  defaults to the private ranges and the link-local range (`10.0.0.0/8`,
  `172.16.0.0/12`, `192.168.0.0/16`, `169.254.0.0/16`). Turn it on only where
  the platform already restricts these pods' egress: a policy that lists
  Egress isolates the pods it selects. Off renders byte for byte what the
  chart rendered before.

### Dependencies

- `github.com/truvity/audit/emitter` v0.27.0; atoom `transport` and
  `transport/nats` v0.17.0.

## v1.65.0

### Added

- **The peer listener accepts a workload token.** A caller of the peer
  listener of `urls` and `redirect` can prove who it is with a cloud-issued
  workload token (a JWT in a `Workload-Token` header, such as an EKS
  projected ServiceAccount token whose one audience is this service), as
  well as with its client certificate. `workloadToken.mode` is `off` (the
  default, today's behaviour byte for byte), `dual` (a valid certificate or
  a valid token from an allowed caller) or `token` (a token only;
  `LimitsService` still needs a certificate). `workloadToken.audience`,
  `issuers[]` (issuer, optional `jwksURL`, algorithms RS256, ES256 or
  ES384, lifetime cap, types) and exact `callers[]` pairs of issuer and
  subject configure it; the component's own account and any `default`
  account are refused as callers. Tokens are checked in-process with
  atoom's shared JWKS verifier. An accepted caller's verified issuer and
  subject are logged and kept in the request context; a refusal logs what
  an unverified token claims as `claimed_iss` and `claimed_sub`, never the
  token. With `prober.workloadToken.audience` set, the prober projects a
  token and sends it on its https calls. An issuer whose keys are served by
  the in-cluster API server is not supported yet and fails closed.

### Dependencies

- atoom `socket` and `common` v0.18.0.

## v1.64.0

### Changed

- **Integration lanes run on the shared test cluster.** The platform gives
  the product one namespace for its integration lanes and one database
  Cluster in it, `test-pg`. A lane no longer brings a Cluster of its own: its
  namespace defaults to the shared one for CI and for people alike
  (`E2E_NAMESPACE` still overrides), its infra release renders no Cluster,
  and its two database releases (`us-<lane>-db` and
  `url-shortener-atom-<lane>-db`) fill `test-pg` with certificate
  authentication from the ClusterIssuer `cnpg-<namespace>-test-pg` and the
  server CA Secret `test-pg-server-ca`. Uninstall order: application, infra,
  then every database release last. The lane's Cluster is never hibernated,
  woken or waited for on the shared Cluster.
- **A lane the shared test cluster would deny is refused early.** The shared
  Cluster admits a lane's database roles only by the lane grammar:
  `emp-<slug>` (a slug of 2 to 12 lower-case letters and digits, starting
  with a letter) or `ci-<run id>` (1 to 12 digits). The suite now checks the
  final lane name, whether it comes from a person's token, a run id or an
  `E2E_LANE` override, and fails naming the grammar, instead of installing
  and having the client certificates denied late.
- **The old shape stays behind `E2E_OWN_CLUSTER=1` for one release** (a
  laptop, kind): the lane's own Cluster, the old CI and per-person
  namespaces, the old uninstall order and the wider lane shapes. Names are
  checked against the shared budget by default and against the narrower
  own-Cluster one with the switch on.

### Fixed

- **The lane's counters database follows the lane grammar.** The counters'
  database release is now `url-shortener-atom-<lane>-db` (was
  `us-<lane>-atoom-db`), with the slot component, database and Secrets
  derived from the same token, so the lane-cleanup tool, which groups a
  lane's releases by `<slot>-<lane>-db`, finds it. Name budgets are asserted
  for the longest lanes. A lane created under the old name needs a one-time
  manual uninstall of `us-<lane>-atoom-db`.
- **A lane's route hosts are its lane label under the installs domain.** The
  shared test namespace admits an HTTPRoute only when each host is exactly
  the lane (`emp-<slug>` or `ci-<run id>`) one label under the installs
  domain, so the lane's host is now `<lane>.<installs domain>` (was
  `us-<lane>.<installs domain>`, which the namespace refused). The route, the
  readiness wait and `E2E_URL` all use it; the lane's one host serves every
  rule, told apart by path. With `E2E_OWN_CLUSTER=1` the host is unchanged.

### Dependencies

- Lock file maintenance and devbox package updates.

## v1.63.0

### Added

- **The infra chart can declare the quota counters' database.** With
  `databases.atom.enabled: true` the chart renders a second instance of the
  shared `cnpg-database` chart (`cnpg-database-atom`) in slot mode: the
  component `url-shortener-atom` on lane `primary` gives the database
  `url_shortener_atom_primary`, its owner and app roles, a client certificate
  for each, and the grants Job that closes the database to every other role.
  `reclaimPolicy` defaults to `retain`, because the counters outlive any one
  deployment; a preview or an ephemeral install says `delete`. It is off by
  default (`databases.atom.enabled: false`), and then nothing of it is
  rendered. The defaults are the primary lane on the namespace's `primary-pg`.
  What names an environment is not defaulted and is supplied by whoever
  installs: `grants.host` (required, and equal to
  `postgres.extraDatabases.atoom.host`), `grants.networkPolicy.dnsTo`
  (required) and `grants.extraConnect`; `grants.serviceAccount` is for clusters
  that refuse pods on the default ServiceAccount.
- **The render refuses a counters' database that disagrees with what the
  application reads.** `postgres.extraDatabases.atoom` is still what the
  application chart reads, so with the instance on it must be set, and its
  `host`, `database`, `ownerSecret` and `appSecret` must be what the instance
  derives; the render is refused naming the value otherwise. The guard also
  requires `databases.atom.enabled` to be an explicit boolean (Helm renders an
  aliased dependency whose condition is missing or null as if it were true),
  the shared cluster (`postgres.host`), the slot component exactly
  `url-shortener-atom`, certificate authentication, and no roles, databases,
  `databaseName` or `owner` of the instance's own. `grants.host` must be the
  host of `postgres.extraDatabases.atoom`, `grants.networkPolicy.dnsTo` must
  name somewhere (a non-empty selector, or an `ipBlock` that is not the whole
  network), the grants Job must stay on so that CONNECT and TEMPORARY are
  revoked from PUBLIC, the Job's image repository stays the chart's default
  because the Job holds the owner's key, and a client certificate issuer, if
  given, is the cluster's own.

### Changed

- **The unaliased `cnpg-database` instance may no longer set
  `slot.component`, `slot.lane` or `databases`, in any mode, nor
  `databaseName` on the shared cluster.** It renders the runtime role's
  credential and no database, so it cannot be turned into a second way to
  create the counters' database. What it renders is what it did.
- **Dependencies.** `cnpg-database` moves from 2.31.0 to 2.51.0 for both
  instances (slot mode needs 2.42.0 or later and `grants.serviceAccount`
  2.48.0 or later). The values schema's description of
  `postgres.extraDatabases` now says the infra chart reads `atoom`, and
  documents the new `databases` and `cnpg-database-atom` keys.
- **Upgrading: nothing changes unless you switch it on.** With the defaults,
  including the values of a stage or production installation that does not set
  `databases.atom.enabled`, the rendered objects are the same as in v1.62.0:
  the counters' database is not declared, and the only difference is the newer
  `cnpg-database` dependency, whose unaliased instance renders what it did. To
  turn it on, set `postgres.extraDatabases.atoom`, then `databases.atom.enabled:
  true` with the `cnpg-database-atom` values listed above.

## v1.62.0

### Added

- **A customer's link limit can be read, set and cleared through the quota
  block.** The in-process admission block has an admin path for the configured
  customer and the `url-shortener.links.created` meter: read the limit and the
  approximate usage, set a ceiling (an optional `validFrom` says when it takes
  effect; 0 blocks creation), and delete it to go back to the plan's default of
  100 links a month. Nothing else of the block is opened, and no request names
  another customer or meter. With quota `off` every call answers
  `failed_precondition`; in `admin` mode the usage shows 0 used.
- **`LimitsService` on `urls` (`GetLimit`, `SetLimit`, `DeleteLimit`,
  `GetUsage`), callable only by this release's own `web`.** It is mounted on the
  listener `urls` already has, in every quota mode, and each call is checked
  against the caller's verified mutual-TLS certificate identity, never a header
  or a body. The new `limits.peers` list names the accounts admitted; the chart
  renders it as the release's own `web` account when the transport is on
  (`tls.mode` `permissive` or `strict`), and it is not configurable. `stat`, the
  prober and whoever `tls.peers.urls` adds still reach `UrlsService` and
  `MetaService` as before and are refused here. With the transport off there is
  no certificate to match, so every call is refused. Set and delete are logged
  at INFO with the old and the new values.
- **The front end has JSON endpoints for the limit under `/api/admin/quota`**
  (GET, PUT and DELETE), and **a page at `/admin/quota`** that shows the limit,
  the approximate usage, the reset time, the stored limit's dates and the quota
  mode, and sets or clears the limit. The page confirms before a ceiling of 0
  and before lowering the ceiling below current use, and the main page does not
  link to it. `validFrom` is checked as written: a date that does not exist
  (`2027-02-31`) or a `T24:00:00Z` is a 400 instead of a different day. Connect
  errors map to 400, 404, 503 and 502, and no 5xx carries raw detail.
- **The endpoints refuse by default.** A request is served only when
  `web.admin.enabled` is true (default `false`) AND it carries the route marker,
  the header `x-urlshortener-route: admin`; anything else gets a bare 403. The
  front end has no sign-in and does not know who is calling: who may use the
  endpoints is decided by the gateway's admin rule and the sign-in policy the
  platform attaches to it.
- **The chart renders the admin route rule and an ingress policy for `web`.**
  With `web.admin.enabled: true` the route gains a rule of its own,
  `route.adminRuleName` (default `admin`), for `/admin` and `/api/admin` and
  everything below them, which sets the marker and replaces any value the client
  sent. Attach the platform's sign-in policy to it by name before turning the
  switch on: a policy that names a rule that does not exist is reported as
  accepted and protects nothing. The new `networkPolicy.web` (off by default)
  admits ingress to the web pods on their serving port from
  `networkPolicy.web.from` and from nothing else, because the marker can be believed only if the gateway
  is the one way to reach the web pods. While the admin switch is on every peer
  must carry both a `namespaceSelector` and a `podSelector`, each with at least
  one label or expression (an empty selector means everything, and an `ipBlock`
  cannot name the gateway proxy).
- **The integration suite has a journey for the limit.** It sets the lane
  customer's ceiling through the public host, meets it with a 402 and clears it,
  and checks that the admin endpoint is refused when the admin rule is not in
  front. A lane installed with `E2E_ADMIN=on` gets strict `urls` transport,
  `web.admin.enabled` and a web ingress peer built from
  `E2E_GATEWAY_NAMESPACE_LABELS` and `E2E_GATEWAY_POD_LABELS`; a variable that
  is unset fails the install at once, and with `E2E_ADMIN` unset that test skips
  and the lane is as before. A lane that was not installed with the admin
  switch runs a refusal check instead: the admin endpoint answers 403 when the
  admin rule is not in front of it. `docs/integration-testing.md` and the
  README's quota section describe the admin path, an ordered checklist for
  turning it on, and the change record.

### Changed

- **Every rule of the route now removes the marker header, on every install
  that has a route, whether or not the admin switch is on.** Each of the
  resolver, the telemetry and the site rules gains a `RequestHeaderModifier`
  that removes `x-urlshortener-route`, so a client cannot forge it. It costs
  nothing and closes the door before anyone opens it, but it does change the
  rendered HTTPRoute of an install that never touches the admin switch. It
  does not change what any request does: nothing reads that header unless
  `web.admin.enabled` is on.
- **New render refusals.** Two route rules of one name are refused: `ruleName`,
  `redirectRuleName`, the telemetry rule's name (when enabled) and
  `adminRuleName` (when the admin switch is on) must all differ, because a
  policy attaches to a rule by name and must find exactly one. With the
  transport on, a web service account that is the namespace's `default` or is
  shared with another component, the prober (on or off) or the migration is
  refused, because the grant to `LimitsService` is an account and would reach
  every pod that runs as it. `web.admin.enabled` without `route.enabled`, or
  without `networkPolicy.web.enabled` and a non-empty `networkPolicy.web.from`,
  is refused, as is an enabled `networkPolicy.web` with no peers (a rule with
  no peers admits every source).
- **Dependencies.** atoom is v0.17.0 (from v0.16.1), for `common`, `socket`,
  `store` and `store/postgres`. It is additive (the seal block's `Rewrap` can
  drop recipients that are no longer listed) and changes nothing the counters
  use.
- **Upgrading: nothing changes unless you switch it on, except the marker
  strip.** The admin endpoints stay off, `networkPolicy.web` renders nothing,
  the route has no admin rule, and a `urls` with `tls.mode: off` refuses every
  `LimitsService` call. To turn the admin path on, in this order: the transport
  (`tls.mode`) with a `web` service account of its own; `route.enabled`; the
  platform's sign-in policy attached to the admin rule by name;
  `networkPolicy.web` with `enabled` and `from` naming the gateway proxy pods;
  then `web.admin.enabled: true`. Set a limit in `quota.mode: admin` before
  switching to `on`, because an installation whose prober runs under `on` uses
  up the default within minutes. A NetworkPolicy adds to the policies already
  selecting a pod and is enforced only where the cluster's network plugin
  enforces it, and any other route to the `web` Service made outside this chart
  is not covered by the marker strip and is the platform's to forbid.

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
