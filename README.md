# url-shortener

## Who it is for

The worked example: a real service, held to the contracts in
[truvity/policy](https://github.com/truvity/policy), so that "the contracts
are complete" is something you can run rather than something that repository
claims. It lived in policy's `examples/url-shortener` until 2026-10-22; the
configuration loaders for TypeScript, Python and Kotlin (`ts/`, `python/`,
`kotlin/`) moved with it and are no longer published, only consumed here. The
contracts, the shared schemas, the fixtures and the `service-lib` library chart
stay in policy, at the version `go.mod` pins. Paths like `docs/contracts/…`
in comments and below name policy's documentation.

It shortens URLs. Someone asks for `/r/abc12345`, it answers with a redirect
and says what happened; something else counts that.

## The model

What the service is made of, and how each part satisfies the contracts, follows.

### What is here

| Component | Kind | Does |
|---|---|---|
| `cmd/migrate` | job, Go | brings the schema up to date, then exits |
| `cmd/urls` | service, Go | **owns the URL tables**; answers Connect, gRPC and gRPC-Web |
| `cmd/redirect` | service, Go | resolves a key, redirects, publishes what happened |
| `stat/` | service, **Kotlin** | consumes redirects, asks `urls` to count them |
| `web/` | service, **TypeScript** | serves the page, asks `urls` what a key points at |
| `log/` | service, **Python** | consumes request records, archives them as NDJSON |

Four languages, one application chart, and the chart does not know which is
which.

**All three shapes are in here on purpose**, because the interesting part of
the rule is which to reach for:

- `stat` → `urls` is an **RPC**, because the table is somebody's property.
  The counter holds an address and no database credential at all.
- `redirect` → `stat` and `log` is an **event**, because a redirect is a fact
  and who cares about it is none of the publisher's business.
- `redirect` → the table is a **direct read**, and it is the deliberate
  exception: the redirect path is the hot path, and a second network hop on
  it is not worth what it buys. It is written down here so the next reader
  does not take it for an oversight.

Three of these are not written in Go, and that is the point of them rather
than a detail. Each reads a configuration file this chart rendered,
validated against a schema it carries itself; each serves the same probes on
the same port; each drains on SIGTERM within the same number the chart gives
the platform; and each deployment is the same [library template](https://github.com/truvity/policy/blob/master/charts/service-lib/templates/_workload.tpl)
that never mentions the language. A platform that had to
know which language a workload was written in would be a platform every new
language has to be added to.

### How it satisfies the contracts

Every rule in [the service contract](https://github.com/truvity/policy/blob/master/docs/contracts/service.md) is
visible in one place:

- **The graph is in `main`.** Read `cmd/redirect/main.go` top to bottom and
  you know what the process is made of and what it talks to. There is no
  container to ask, and no registration in a package far away.
- **One configuration file per binary**, validated against a schema in
  [`schemas/`](schemas) before anything is constructed. A test asserts each
  type and its schema describe the same fields, which is what stops a
  renamed key becoming a default nobody chose.
- **Secrets are named, not carried.** There is no database URL anywhere:
  the connection is the libpq environment the platform's PostgreSQL client
  reads (`PGHOST`, `PGDATABASE`, `PGUSER`, `PGSSLROOTCERT`, and the password
  as a mounted file, `CNPG_CLIENT_PASSWORD_FILE`), `verify-full` only. A
  configuration file that still carries a `database` block is refused by
  name, and so is a password written into any block, without the refusal
  repeating it; both have tests.
- **Probes on their own listener.** Liveness checks nothing; readiness
  checks what the component needs in order to serve. For the Go services that hold a database
  it is the database client's `Health` (`SELECT 1` through the real path:
  Service, TLS, password), and the probe listener is up before the database
  is dialled, so a database that is away makes the process not ready, not
  restarted.
- **The database client's retry is the library's.** The services use
  `github.com/truvity/cnpg/v2/clients/go/pgclient` with its default policy
  for a call in flight: no attempt cap, 0.2 to 2 s back-off, a 45 s budget,
  which outlasts a switchover (10 to 30 s). Only start-up is more patient (up
  to 3 minutes, `internal/runtime/database.go`), so a process that starts
  while the database reloads does not loop through restarts;
  `CNPG_CLIENT_RETRY_*` in the environment overrides either. A unit of work
  that is safe to run twice goes through `Database.Do`.
- **One log level, JSON, on stderr.** stdout is the program's product; a
  service usually has none, and these produce none.
- **SIGTERM drains.** Both servers, and both consumers, which finish the
  messages they already pulled rather than abandoning them to redelivery.
- **One service owns each table.** Everything that writes the URL tables
  asks `urls`; the counter's configuration has no `database` block, and a
  test asserts that it does not — the ownership rule usually shows up as an
  absence rather than as a line of code.
- **A store is an endpoint, not a vendor.** The archiver reaches its bucket
  through a name, a region and a path-style flag, so the same configuration
  shape reaches a cloud service, a store inside the cluster or the local
  box's test double. Nothing in the component knows which it got.
- **Events carry their type in a header**, and the body is the detail. See
  below.

### Two things worth reading the code for

**The publisher interface has one method.** The framework this example
replaced offered four — publish one, publish many, shut down, health-check —
and the service used one. A narrow interface is what lets the tests
substitute five lines instead of a mock, and what stops a caller reaching for
a lifecycle method belonging to whoever opened the connection.

**Events put the type in a header.** The framework's version marshalled only
the detail, so the envelope's type was dropped at publish time. Two kinds of
event on one subject then became indistinguishable, and the counter decoded a
request as a redirect and counted a click for an empty URL. Keeping the body
as the detail keeps every existing consumer working; moving the type to a
header means it cannot silently go missing again.

### Admission of link creation (quota)

`urls` can ask [truvity/quota](https://github.com/truvity/quota) whether a
customer may create another link, before it writes one. It is off by default,
and `quota.mode` says how far it goes: `off` opens and mounts nothing,
`admin` opens the counters and counts nothing (so a limit can be set first),
`on` counts and refuses at the ceiling.

The two kinds of data are in two databases on purpose:

- **The counters** are in an *additional* database of the service's own cluster
  (`atoom_primary`, roles `atoom_primary_owner` and `atoom_primary_app`), in the
  schema `quota`, behind atoom's PostgreSQL driver linked into the `urls`
  process. The platform provides the database, with client-certificate login
  like the main one, and hands it to the chart under
  `postgres.extraDatabases.atoom` (`host`, `database`, `ownerSecret`,
  `appSecret`, optional `serverCASecret`). `urls` opens a second, small pool to
  it (4 connections) as the app role; the migration Job makes the schema as the
  owner and grants the app role `USAGE` on it and row rights on its tables, and
  nothing else (no `CREATE`, no sequence grant). Counters are derived and
  approximate: a table change drops the schema and starts them from zero.
- **The customers' limits** are product data and stay in the *main* database,
  table `urls.customer_limits`, which the main migration makes. `admission.Limits`
  is the `quota.Limits` over it and passes quota's own `limitstest` contract.

Nothing of the second database exists unless it is asked for. With `quota.mode:
off` and no `postgres.extraDatabases.atoom` the render holds no Secret, mount
or variable for it (a Secret that does not exist yet would block a pod), the
`urls` binary neither reads nor opens it, and the migration Job never connects
to it (the golden `charts/testdata/golden/quota-off-no-atoom.yaml` and a test
hold that). With the key present, the migration Job makes the schema whatever
the mode is; `urls` opens the database only in `admin` and `on`, and refuses to
start, and the chart to render, in those modes without it.

#### The customer's link limit

A **limit** belongs to one customer, the one the installation is configured
with (`quota.customer`), and to one meter, `url-shortener.links.created`: the
links created per month. Nothing in the API or the page names another
customer. Until a limit is stored the embedded plan's default applies, **100
links a month**. A stored limit replaces that default whole (the last write
wins); `validFrom` sets when it takes effect, and before it the default still
applies. A limit of **0 blocks** creation. "Back to default" deletes the stored
limit, and the default applies again.

The three modes, for the limit:

| `quota.mode` | creation | what it is for |
| --- | --- | --- |
| `off` | not asked | nothing is opened; every limits call answers `failed_precondition` ("quota is off") and the page says limits are not enabled |
| `admin` | always admitted, nothing counted | set a limit **before** counting starts; the usage shows 0 used |
| `on` | counted, refused at the ceiling | the limit is enforced |

The usage is **approximate**: a counter serves admission, not billing, and can
be dropped and started again. It is never a bill.

The limit counts attempts. A create that fails after it was admitted stays
counted, and so does each of several creates of the same new address at the same
moment. So, among the creates the counter was asked about (those made with
`on`, the prober's aside), it may show more than there are links, never fewer,
until it is started again.

When a store behind the counter or the limits gives no answer, `urls` writes the
cause on a warn line, `quota: a store gave no answer` (an error line, `quota: a
store refused a call as malformed`, when it is a bug and not an outage), at most
once a minute for each call and outcome. The counter
`url_shortener.admission.decisions` has every decision, by `call`, `outcome` and
`store` (`answered`, `unavailable`, `invalid`). For the counters' database the
cause on that line is only a code; what PostgreSQL said is on the `PostgreSQL
failed` line of the item driver.

The limit has an RPC, `LimitsService`
(`proto/urlshortener/v1/limits.proto`): `GetLimit`, `SetLimit`, `DeleteLimit`
and `GetUsage`. It is **internal**: `urls` serves it on the listener it
already has, and it has no sign-in of its own. Who may change a limit is decided
by who can call it, and the path below is how the page reaches it.

**The admin path, from the browser to the table:**

1. The browser asks the gateway for `/admin/quota` (the page) or
   `/api/admin/quota`. The route has a rule of its own for those paths,
   `route.adminRuleName` (default `admin`), which **sets** the header
   `x-urlshortener-route: admin`, replacing anything the client sent. Every
   other rule of the route **removes** that header, so it cannot be forged
   through the site, the resolver or the telemetry rule.
2. `web` serves the page and `/api/admin/` only when `web.admin.enabled` is on
   **and** the request carries the marker. Any other request gets a bare 403
   (the log says why). `web` has no sign-in and does not know who is calling.
3. `web` calls `LimitsService` on `urls` over mutual TLS. `urls` checks the
   caller's verified certificate identity, not a header or a body: only this
   release's own `web` account may call it. `stat`, the prober and whoever
   `tls.peers.urls` adds reach `urls` as before and are refused here, and the
   list is not configurable. With the transport off there is no certificate to
   match, so a cleartext call is refused whatever it says; the service needs
   `tls.mode` on (`permissive` or `strict`).
4. `urls` hands the call to the quota block, which writes the limit to
   `urls.customer_limits` in the main database.

The marker is believable only because the gateway is the one way to reach the
`web` pods, which is what `networkPolicy.web` says. The chart refuses to render
`web.admin.enabled` without the route and that policy. A policy that attaches
to the admin rule is the platform's, and so is forbidding any other route to
the `web` Service made outside this chart: the chart cannot see those.

**Turning it on safely**, in this order:

1. Turn the transport on (`tls.mode`), and give `web` a service account of
   its own (the render refuses one it shares with another component).
2. Enable the route (`route.enabled`).
3. Have the platform attach its admin sign-in policy to the admin rule **by
   name** (`route.adminRuleName`), before step 5. The rule is rendered with
   step 5; a policy that names a rule that does not exist is reported as
   accepted and **protects nothing**, so check that it is attached once the
   rule exists.
4. Set `networkPolicy.web` with `enabled: true` and `from` naming the gateway
   proxy pods. Each peer needs a `namespaceSelector` **and** a `podSelector`,
   each with labels: an empty selector means everything, and an `ipBlock`
   cannot name the proxy. The render refuses a peer that does not. A
   NetworkPolicy is enforced only where the cluster's network plugin enforces
   it.
5. Set `web.admin.enabled: true`.
6. Set `quota.mode` to `admin`, set the limit on the page, and then set the
   mode to `on`.

**The prober is not counted.** With `on`, a create by the release's own prober
asks the counter nothing. `urls` knows it by its verified identity alone: the
certificate of its connection, or its workload token on the peer listener. So
a release that runs the prober with `on` needs the transport on for `urls` or
that listener, and the chart refuses to render one that has neither.

**The change record.** `urls` logs every change at INFO with the old and the
new values: `limit set` (meter, old and new ceiling, `valid_from`) and `limit
deleted`. `web` logs `limit change` for every attempt (method, meter, outcome),
and a refused admin request as a warning. Neither knows who made the change,
because the sign-in is the gateway's: the log is the record of what changed,
and the platform's logs say who signed in.

**Retries.** A link created from the page carries no operation id, so a
browser retry of a create that did succeed may count twice. An API client that
sends its own `operation_id` is counted once for a retry: the same id with the
same key and `long_url`. The same id with another key or `long_url` is counted
again.

### The chart is held to the same schema

`charts/url-shortener` renders one configuration file per binary, and
`charts/chart_test.go` pulls each one out of the render and validates it with
**the schema that binary validates against at start-up**. That is the
configuration contract's first rule made real: a key the chart sets and the
binary stopped reading is a test failure in the pull request, not a default
nobody chose in a cluster.

Negative fixtures in
[`charts/testdata/invalid/`](charts/testdata/invalid), one per refusal: an
unknown key, a route naming no parent, an install that supplies no address
for its database and broker, a log level the binary would reject, a database
TLS mode the client would refuse (`require`, an unknown one, `verify-full`
without a root), no database root, and per-component settings that clash or
name no component. Each fails for its own reason, checked.

### Who is signed in

The page has no sign-in of its own, and by default says nothing about one.
Behind something that signs people in **on the page's own origin**, it can show
the person's name and e-mail address and a "Sign out" link in its header:

```yaml
web:
  account:
    whoamiPath: /_session/whoami    # JSON: sub, name, email
    signOutPath: /_session/signout  # the page that signs out
```

Those are the paths of [truvity/session](https://github.com/truvity/session),
whose sign-out page asks for one more press, so signing out is two clicks. Set
both or neither; each is a plain path on the same origin (no scheme, no `//`,
no backslash, no query), so the Content-Security-Policy's `'self'` covers it.
Routing those paths is the platform's job. The page asks with the browser's own
cookies, and on a 401, another error or an answer of another shape it shows
nothing and works as before. It is display only: it authorises nothing, and the
name and address are neither logged nor sent to telemetry.

### The page's design

The front end adopts
[the UI contract](https://github.com/truvity/policy/blob/master/docs/contracts/ui.md),
version 1.0, and is its worked example:

| Read | For |
|---|---|
| [`web/src/ui/theme/tokens.css`](web/src/ui/theme/tokens.css) | every colour, size and duration; the neutral default theme, light and dark |
| [`web/src/ui/theme/theme.ts`](web/src/ui/theme/theme.ts) | the component library's theme, built from those tokens and holding no value |
| [`web/src/ui/Frame.tsx`](web/src/ui/Frame.tsx), [`states.tsx`](web/src/ui/states.tsx) | the frame and page header; loading, empty and failed |
| [`tokens.spec.ts`](web/src/ui/theme/tokens.spec.ts), [`frame.spec.tsx`](web/src/ui/frame.spec.tsx) | what the tests hold: names, contrast, fixed values, markup |

Another look is another file with the same token names.

One SHOULD of the contract is not met. The component library creates style
elements at run time, so the Content-Security-Policy's `style-src` carries
`'unsafe-inline'`; `script-src` does not. A per-response nonce would close it.

### Browser telemetry

The page can report errors, web vitals and traces to a Grafana Faro collector
(for example Grafana Alloy's `faro.receiver`). It is **off by default**: with no
`faro` block in `web.yaml`, nothing is sent and the Faro libraries are never
downloaded (they sit behind a dynamic import).

The settings are runtime, not build time, because one build is promoted
unchanged from environment to environment. In the chart they are `web.faro`:

```yaml
web:
  faro:
    enabled: true
    collectorUrl: /faro/collect                       # the default: a path on this page's own origin
    apiKey: public-app-key                            # a PUBLIC identifier, not a secret
    appName: url-shortener-web
    environment: devel
    sampleRate: 1                                     # fraction of SESSIONS that report
```

By default the page reports to `/faro/collect` **on its own origin**: the
gateway routes that path to the collector (`route.faro` renders the optional,
off-by-default rule: exact path, POST only, its own rule so the site's sign-in
policy never covers it), which makes the CSP's `connect-src 'self'` enough and
CORS irrelevant. The Node server serves no such path and has no catch-all
page, so nothing here swallows it. An absolute HTTPS `collectorUrl` is also
accepted, and its origin is then added to `connect-src`.

The server writes this block into the page as a JSON data element, so every
value is readable by every visitor: `apiKey` identifies the app to the
collector (pair it with the collector's origin allow-list and rate limit) and
must never be a credential. What leaves the browser: errors, `console.error`
(no other console levels), web vitals, page views, CSP violations, and traces
whose `traceparent` is sent to this page's own origin only, where the server
continues the trace. An anonymous random session id is kept in memory, never
in a cookie or storage. No user is ever set; `meta.user` and identity-named
attributes are dropped; and the query string and fragment are cut from every
URL, with URLs of other origins replaced inside error and log text (a refused
create echoes what the visitor typed). The app version and release reported are the
release version the bundle was built for, baked in at build time
(`VITE_APP_VERSION`, set by the release; `dev` for any other build), which is
also the tag its source maps are pushed under. The maps are built hidden, kept
out of the image and pushed as an OCI artifact when the release is configured
to; see [docs/guides/source-maps.md](https://github.com/truvity/policy/blob/master/docs/guides/source-maps.md).

### Two charts, and the library they render with

| Chart | Installs | Who installs it |
|---|---|---|
| [`url-shortener`](charts/url-shortener) | the six components, their configuration, probes, rollout and route, the migration Job, and an optional always-on prober | whoever installs the example |
| [`url-shortener-infra`](charts/url-shortener-infra) | what one install owns: its database and roles, its stream, and — at `tier: primary` — its store and the identity that reaches it | the same caller, once per install, with the same release name |

A third, [`url-shortener-notes`](charts/url-shortener-notes), is one ConfigMap
with a note. It needs nothing and nothing needs it: it shows a further chart
released at the product's version and installed beside it.

Another, [`service-lib`](https://github.com/truvity/policy/blob/master/charts/service-lib), is a **library chart** and is
installed by nobody: it renders what every component of the first chart shares
(a Deployment, a ServiceAccount of its own, a Service, the probes, the mounts,
the telemetry and secret variables) from a `platform` block and a `config`
block, with every port derived from the component's own configuration file. It
is released from policy under the same version as its Go module, and
`url-shortener` resolves that archive from ghcr.io through its `Chart.lock`; [the chart guide](https://github.com/truvity/policy/blob/master/docs/guides/charts.md)
says how, and [`charts/testdata/service-example`](charts/testdata/service-example)
is the smallest chart that follows it exactly. `url-shortener` is the one
exception the convention names, a product chart that derives each component's
configuration from the release.

The database and the stream are a **second chart**, not a flag, because the
application's migration runs as a pre-install hook: a chart that created its
own database could never migrate it. [platform.md
§11](https://github.com/truvity/policy/blob/master/docs/contracts/platform.md) has the whole argument and places
every resource by scope.

### Dashboards

The chart ships the product's own dashboard (`charts/url-shortener/dashboards/overview.json`) as grafana-operator objects: a `GrafanaFolder` (`url-shortener`) and a `GrafanaDashboard`. The operator of each cluster places them in the one shared Grafana, under that cluster's folder (`<cluster> / url-shortener`); people there are Viewers and change a dashboard by pull request to the JSON. It has no traces panel and no panel that sums across namespaces, so it works for someone who sees one namespace.

Off by default, because a cluster without the operator has no such kinds. Turn it on per cluster, on the primary install only:

```yaml
observability:
  dashboards:
    enabled: true
    clusterFolderUID: <the cluster's folder uid>   # folder.uid of observability-cluster, at most 17 characters
    datasources:
      metrics: <uid of the metrics datasource>
      logs: <uid of the logs datasource>
```


## Install and a worked example

Unit and chart tests need no cluster:

```sh
devbox shell      # or direnv: the toolchain is the lock file's
just check        # build, test, lint, drift, leak-canary
just ts           # the TypeScript loader and the front end (needs a registry)
just charts       # the committed renders against the Kubernetes schemas (needs the network)
```

The integration suite installs the two charts as a lane (`ci-<run id>` in CI,
`emp-<slug>` for a person) in the shared test namespace of the devel cluster
(its databases in the namespace's one shared Cluster) and calls it only through its
public host: see [docs/integration-testing.md](docs/integration-testing.md). It
runs in `.github/workflows/integration.yaml` on pushes to `master`, on release
tags and on manual dispatch, never on a pull request from a fork; a person with
access runs `just up`, `just e2e-test`, `just sleep` and `just down` on their
own lane. `just sleep` keeps a lane's data only through a time-limited hold
against the platform's TTL sweep (7 days by default), until the platform's own
sleeping of idle lanes exists; see the document.

## Platform part and company part

**Platform part.** The platform admin applies no chart from this repository by
hand. It decides the values that
[`url-shortener-infra`](charts/url-shortener-infra/values.yaml) marks as the
platform's half: whether the platform owns the database
(`postgres.platformOwned`), where its instances run, its archive and server
certificate, the stream's account, copies and age, and, on a `primary` install,
the names of the cloud objects and the permissions boundary. It passes them to
the charts through the bootstrap it renders for the project. The charts expect
what the platform already runs: the CloudNativePG operator, a NATS server with
its JetStream controller, and for the optional parts a gateway, a telemetry
endpoint and the operators for dashboards and alerts.

**Company part.** A company that runs the example declares both charts,
[`url-shortener`](charts/url-shortener) and
[`url-shortener-infra`](charts/url-shortener-infra), under one release name in
its gitops repository, and Argo CD applies them in the company's own
namespaces. The company writes the addresses of its database and broker, the
names of its secrets and its archive bucket, the gateway the route attaches to,
and the optional dashboards; it asks the platform to change a value marked as
the platform's half ([how to
ask](https://github.com/truvity/policy/blob/master/docs/delegation-model.md#how-to-ask-the-platform-for-something)).
Each chart's `values.yaml` and `values.schema.json` list every value.

## Consumers

Nobody imports this repository: its Go module is a leaf. The delivery pipeline
installs its two charts (`url-shortener`, `url-shortener-infra`) from
`ghcr.io/truvity/charts`, by version, with the images pinned by digest. The
loaders (`ts/`, `python/`, `kotlin/`) are consumed by the components here and
by nothing else; they are not published.

## Neighbours

- [truvity/policy](https://github.com/truvity/policy): the contracts, the
  shared schemas and fixtures, and the `service-lib` library chart this
  repository is built on, at the version `go.mod` pins.
- [truvity/ci-workflows](https://github.com/truvity/ci-workflows): the shared
  workflows `.github/workflows/` calls.

## Documentation

- [docs/integration-testing.md](docs/integration-testing.md): the integration
  suite, its two doors, and who can start it.
- The components' own READMEs: [kotlin](kotlin/README.md),
  [python](python/README.md), [log](log/src/url_shortener_log/README.md).
- The contracts: [truvity/policy `docs/`](https://github.com/truvity/policy/tree/master/docs).

## The rule that makes this repository public

Mechanism only; particulars are the consuming estate's. No account id, role,
bucket, registry host, cluster name or internal host name is written in a file
here, and `just leak-canary` refuses them. What the integration suite needs of
an estate (the cluster's endpoint, the access issuer, the installs domain, a
test bucket) arrives as repository variables. A pull request from a fork runs
the plain check on a GitHub-hosted runner with a read-only token and no secret;
nothing it can edit starts a run that reaches a cluster.

## Status

Extracted from `truvity/policy`'s `examples/url-shortener` on 2026-10-22 with
its history (tags dropped). It is a reference implementation, held to the
contracts, and is deployed as the `url-shortener` project of the estate that
maintains it.

## Development

Everything runs through devbox (`devbox shell`, or direnv) and the Justfile;
`just --list` shows the recipes and CI runs the same ones. `just check` is the
gate. Loaders and charts read truvity/policy's schemas, fixtures and contracts
from its Go module at the version in `go.mod` (`POLICY_DIR`, set by the
Justfile); `service-lib` and the policy module move together, and a test holds
them equal. Generated code (the RPC code, the loaders' schemas, the charts'
values schemas) is committed and `just drift` fails on a stale copy.

## Releasing

A `v*` tag releases the images (ghcr.io, multi-architecture, digest-pinned)
and the two charts under one version, from `.github/workflows/release.yaml`
on a GitHub-hosted runner. Tags are cut by hand; automatic patch releases are
not armed. A release version must be higher than the last chart published for
this project, or the delivery pipeline never sees it.

## Licence

MIT. See [LICENSE](LICENSE).
