# Integration testing

How the end-to-end suite runs, what it runs against, and why each piece is the
shape it is. The unit and chart tests (`just check`) need no cluster; this is
the part that does.

## The shape: two doors

The test process touches a release through exactly two doors and nothing else:

1. **The Kubernetes API**, through a kubeconfig whose credential is
   `sluisctl kube-token` (audience `k8s:devel`): helm install and uninstall in
   the lane's namespace, rollout status, pod logs.
2. **The lane's public host**, `https://<host label>.<installs domain>`, with a
   pseudo-customer token for audience `devel:url-shortener`
   (`sluisctl token`, a second exchange). The host sits behind a gateway JWT
   policy that admits that audience.

There is no ClusterIP, no database DSN, no bucket and no in-cluster DNS name in
the test process. A suite that can only do what a customer can do cannot pass
because of something a customer cannot reach, and it runs from anywhere that
holds the two credentials: a GitHub-hosted runner, or a laptop after
`sluisctl login`.

The public host reaches the **front end** (`web`) and the **resolver**
(`redirect`). The URL service has no route, so the suite creates links through
the front end's `POST /api/urls` (the call the page makes) and reads the click
count through `GET /api/url`; `stat` and `log` have neither a Service nor a
route and are covered by rollout status and, for the archive, the archiver's
own log (it writes `archived` only after the object was put).

| Test | Door |
|---|---|
| create (generated key, idempotent), redirect 302, counter moves exactly once, front end lists | public host |
| every Deployment is ready; the archiver wrote an object under this release's prefix | Kubernetes API |
| the migration created the tables, the owner owns them, the runtime role cannot issue DDL | none: a local PostgreSQL (`internal/migration`) |

## What runs where

| Where | What |
|---|---|
| any machine, `just check` | Go, Python and Kotlin unit tests; chart renders and goldens (the library chart is pulled from ghcr.io); lint; generated-code drift; the leak canary |
| `internal/migration`, `internal/pgtest` | a PostgreSQL started from `TestMain`: the devbox `postgresql_18` package, a private data directory, `127.0.0.1` on a free port, `trust` authentication. No container. `TEST_DATABASE_URL` replaces the server |
| `.github/workflows/integration.yaml` | the integration suite, on pushes to `master`, release tags and manual dispatch of `master` only |

## Lanes

An install belongs to a **lane**, and everything it makes is named from it:

| | CI | a person |
|---|---|---|
| lane | `ci-<GITHUB_RUN_ID>` (no attempt: a re-run reuses its lane) | `emp-<slug>` |
| namespace | the shared test namespace (`shared-url-shortener-internal-test`) | the same |
| application release | `us-ci-48048265300` | `us-emp-jsmit` |
| infrastructure release | `us-ci-48048265300-infra` | `us-emp-jsmit-infra` |
| database release | `us-ci-48048265300-db` | `us-emp-jsmit-db` |
| database | `us_ci_48048265300` | `us_emp_jsmit` |
| counters' database release | `url-shortener-atom-ci-48048265300-db` | `url-shortener-atom-emp-jsmit-db` |
| counters' database | `url_shortener_atom_ci_48048265300` | `url_shortener_atom_emp_jsmit` |
| public host | `ci-48048265300.<installs domain>` | `emp-jsmit.<installs domain>` |
| ledger label | `gemaal.io/execution-id=ci-48048265300` | `gemaal.io/execution-id=emp-jsmit` |

(`48048265300` stands for a run id; `jsmit` for a person's slug.) Every
database release of a lane is `<slot>-<lane>-db`, which is the shape the
platform's lane cleanup reads a lane's database release by: the counters'
release is therefore `url-shortener-atom-<lane>-db`, not `us-<lane>-atoom-db`. The names are
built in one place, `NewNames` in `e2e/devel/lane.go`, and pinned by tests.

The public host is exactly the lane under the installs domain, with no
component in front. The shared test namespace admits an HTTPRoute only when
every one of its hosts is a lane label (`emp-<slug>` or `ci-<run id>`) one label
under the installs domain, and at least one; any other name, a prefixed label
or a sub-label included, is refused at admission. The lane's one route is
therefore served from that single host, and its rules are told apart by path,
as the chart already does. With a Cluster of the lane's own (`E2E_OWN_CLUSTER=1`)
the host is `us-<lane>.<installs domain>`, as before. `Config.Host` is the one
place a host is built: the route, the readiness wait and `E2E_URL` all read it.

* **The lane grammar.** The shared test Cluster admits a lane's database roles
  only by the platform's lane grammar, `emp-<slug>` with a slug of 2 to 12
  lower-case letters and digits starting with a letter, or `ci-<run id>` with 1
  to 12 digits (`SharedLaneShape` in `e2e/devel/shared.go`). A lane outside it
  (a slug with a hyphen or a leading digit, a 13-digit run id, an `E2E_LANE`
  of another shape) is refused up front, with the grammar in the message,
  rather than installed and then denied its certificates. With
  `E2E_OWN_CLUSTER=1` the wider shapes stay.
* **The slug** is the one `emp:{slug}` group of your own cluster token (`kubectl
  auth whoami`), the way gemaal's harness reads it. `E2E_LANE` names the lane
  yourself.
* **The namespace** is `E2E_NAMESPACE` when set; otherwise the shared test
  namespace, `shared-url-shortener-internal-test`, for CI and for a person
  alike. The lane's name stays `emp-<slug>`; only the namespace moved. The
  namespace holds ONE database Cluster, `test-pg`, which every lane's database
  releases fill: a lane has no Cluster of its own (see "The shared test
  Cluster" below). `E2E_OWN_CLUSTER=1` brings the old shape back, with the old
  namespaces: this repository's former CI namespace in CI, `emp-<slug>` for a
  person.
* **The component is `us`**, not `url-shortener`: a documented exception to the
  platform's database naming (`url_shortener_<lane>`), forced by length when
  the lane had a Cluster of its own. The platform's database release names a
  Job `<cluster>-<component>-<lane>-grants`, and its pods carry that name as a
  label, which Kubernetes caps at 63 bytes. In a lane's own Cluster
  (`<component>-<lane>-infra-pg`) with `c` the component's length and `l` the
  lane's the Job's name is `2c + 2l + 19` bytes, and `c + l <= 22`; the lane's
  second database release, the one for the quota counters, has the component
  `url-shortener-atom` (`c = 18`) and a grants Job of its own, which decides:
  `2l + 39` bytes there, so a lane is 12 bytes at most. In the shared test
  Cluster (`test-pg`) the same Job is `l + 34`: gemaal's longest lanes (`emp-`
  with a 12-character slug, 16 bytes, and `ci-` with a 12-digit run id, 15)
  fit with 13 to spare, and a lane of 29 bytes would still fit the names. Every derived name in
  `test-pg` is held to 63 bytes and every Helm release to 53 (an
  `installName` to 40); a lane that would not fit is refused, never cut, and
  tests hold the bound for both shapes. The token is one constant
  (`Component` in `e2e/devel/lane.go`); with the shared Cluster the budget no
  longer forces it, so the exception can end with a one-line change.
* **Ledger labels.** All four releases carry `gemaal.io/execution-id=<lane>`
  (and `gemaal.io/ttl` when `E2E_TTL`, a Go duration, is set) on the release
  Secret, so the platform's sweeper can attribute them; the label is exactly
  the lane, and the platform's workarounds find a lane's releases by it. Until
  the platform sweeps the namespace, `e2ectl sweep` removes CI lanes
  (`us-ci-*`) idle for three hours, by the newest update of the lane's four
  releases; it never touches the current lane or a person's. A failing sweep is
  logged and does not fail `just up`.
* **A CI lane has no job suffix.** `ci-<run id>` is one lane per run, so a
  matrix of jobs in one workflow would install the same lane several times and
  collide. Add a job token to the lane (`E2E_LANE`) before running one.
* **A re-run repairs its lane.** A cancelled attempt can leave a release
  `pending-install`, `pending-upgrade` or `uninstalling`, which helm will not
  upgrade ("another operation is in progress"). `just up` removes such releases
  first (a CI lane is removed whole and installed afresh; on a person's lane
  only the application release is removed, and a half-finished database or
  infrastructure release is refused with the way out, because removing it would
  drop the data). A half-finished release is also what a live operation looks
  like, so on a person's lane one updated less than 12 minutes ago (helm's
  10-minute timeout and slack) is taken for somebody's work in progress, for
  example your `just up` in another terminal: `just up` stops and says when to
  retry. A CI lane needs no such wait: it belongs to one run, and the
  workflow's `integration` concurrency group queues runs rather than overlapping
  them.

## An employee's lane

Once, with the repository variables exported (the names are under "No estate
particulars"):

```sh
sluisctl login
just kubeconfig            # then: export KUBECONFIG=$PWD/kubeconfig
```

Then:

```sh
just up                    # build the images, install or upgrade your lane; prints the host
just up reuse              # the same without building (the charts in dist/charts)
just url                   # the lane's public base URL
just e2e-test              # the suite against it; fails clearly if there is no install, or it sleeps
just status                # lane, namespace, releases, readiness, age (read only)
just logs -f web           # pod logs: all of them, or one component
just reset                 # clear the lane's data; keeps the database Cluster and the stream
just sleep                 # idle: workloads to zero, database hibernated, a 7d hold against the TTL sweep (below)
just wake                  # back (`just up` wakes first, so a new version restores the replicas too)
just down                  # remove the lane now
```

`just sleep` and `just wake` are plain kubectl on the lane's own objects until
`gemaalctl sleep` and `gemaalctl wake` are released. Each Deployment and
StatefulSet of the lane gets the annotation `gemaal.io/replicas-before-sleep`
with its count and is scaled to zero through the scale subresource; the lane's
own database Cluster gets CloudNativePG's `cnpg.io/hibernation=on`, which
stops the instances and keeps the volumes. Waking removes that annotation,
brings the database back first, then the workloads. `just down` wakes a
sleeping lane first (a hibernated Cluster cannot drop its database).

**What keeps a sleeping lane's data, and for how long.** Scaling to zero and
hibernating protect nothing from the platform's TTL sweep: it expires a lane
whose releases were last updated longer ago than the tier's TTL (14 hours for an
employee on devel), and it does not read either marker. Until the platform's
engine sleeps idle employee lanes instead of deleting them, the
only reason a sleeping lane keeps its data is a **keep-until hold**, which
`sleep` stamps first: the label `gemaal.io/keep-until` (UTC, layout
`20060102T150405Z`), with the marker `gemaal.io/sleep-hold=<the same value>` next to it,
on the newest revision Secret of each of the lane's four releases, for `E2E_SLEEP_HOLD` from now (default `7d`, an interim value until it
is decided what cleans up a lane that has been asleep for long; at most `7d`,
which is as long as gemaal grants, and a larger value is refused). Running
`just sleep` again renews the hold from then. A lane asleep longer than the
hold is deleted with its data. `wake` replaces the hold with a
short grace, `E2E_WAKE_HOLD` (default `14h`), because the releases were last
updated before the sleep and would otherwise be expired at once. A helm
upgrade carries the Secret's labels into the next revision, so the label
survives upgrades by itself: `just up` clears the hold explicitly once the
application release is upgraded (the upgrades have refreshed the clock by then),
which also clears one a `sleep` that died half way left. The marker holds the exact
keep-until that was written, so a hold is the tooling's only while the two are
equal. Only then are keep-until and marker cleared. If somebody (a person, or
the platform's engine) has since overwritten keep-until, only the stale marker
goes and their keep-until stays; one with no marker is not touched. A hold
written by `sleep` or by `wake`'s grace never shortens or replaces a longer one
somebody else put on a release. A shorter (or expired) one of a person's it
does extend, and then saves their value in `gemaal.io/sleep-hold-prev` (as
gemaal's own sleep hold does); when ours ends, keep-until goes back to that
value if it is still in the future, and is removed otherwise, and the marker
and the saved value always go. `just status` shows the newest keep-until on
the lane, whoever set it, and says whether it is ours.

**Helm 4 and the replica count.** On a person's lane, `just up` passes helm's
`--server-side=true --force-conflicts` together when `helm version` is 4 or
newer (a probe that fails is a warning): server-side apply otherwise fails with a
conflict with `kubectl (subresource scale)` on `.spec.replicas` when the chart's
count differs from the live one `sleep` or `wake` left. The two flags go
together because helm 4 refuses `--force-conflicts` alone on a release that
helm 3 installed ("forceConflicts enabled when serverSideApply disabled"): its
default, `auto`, follows the old release's client-side apply. So a lane release
that helm 3 installed moves to server-side apply on its first helm 4 upgrade. A
CI lane never gets the flags.

**Not yet verified for people.** Whether a person's identity may create the
JetStream objects the infrastructure release renders, and the database
releases' objects, in the shared test namespace is not established (the
platform tracks it). `just up` may fail at the `-infra` or a `-db` release for a
person until then.

`reset` recycles the application and database releases (the database is dropped
and made again empty, the migration runs again); the infrastructure release,
which holds the Cluster and the stream, stays. The stream's messages expire on
their own (`maxAge` 1h), and the archive bucket is not a door the suite has.

## The CI lane

`.github/workflows/integration.yaml` runs, on a push of `master`, a release tag
or a dispatch of `master`:

```sh
just snapshot              # the images, the charts
just up reuse              # sweep stale CI lanes, install, wait for the host
just e2e-test              # the suite
just down                  # under `if: always()`
```

The lane is `ci-<run id>`. A re-run of the same run reuses the lane: the
install is an idempotent `helm upgrade --install`, so it upgrades what an
earlier attempt left. The unit tests keep the recipe name `test`; the
contract's `test` for a live lane is `e2e-test` here.

## The install

`e2ectl install` (`just up`) does, through the Kubernetes API, and every step is
`helm upgrade --install`, so running it again upgrades:

0. wakes the lane if it sleeps;
1. creates the ServiceAccounts the charts would (the archiver runs as the
   namespace's standing account that has the Pod Identity association, so the
   charts are told not to render any);
2. installs `url-shortener-infra` as `<release>-infra` (the stream). Told where
   the database is (`postgres.host`), the chart renders no Cluster and no
   role. With `E2E_OWN_CLUSTER=1` it renders the lane's own Cluster instead
   (`postgres.clientCA`: a client CA of its own and the namespaced Issuer
   `<infra release>-pg-client`, client certificates only) and the install waits
   for it;
3. installs the platform's database release `us-<lane>-db` (`cnpg-database`
   of truvity/cnpg, slot mode, reclaim `delete`) into `test-pg`: the database
   `us_<lane>`, its `_owner` and `_app` roles, their client certificates (from
   the ClusterIssuer `cnpg-<namespace>-test-pg`) and the database-level grants,
   as the platform does on the shared clusters;
4. installs the same chart a second time as `url-shortener-atom-<lane>-db`, with
   the slot component `url-shortener-atom`: the database
   `url_shortener_atom_<lane>` beside the first, in the
   same Cluster, with its own `_owner` and `_app` roles and certificates. It
   holds the quota counters (the platform provides the same, as `atoom_primary`);
5. installs `url-shortener` with the explicit interface
   `postgres: {host, database, ownerSecret, appSecret, serverCASecret}` and the
   counters' database under `postgres.extraDatabases.atoom` (the same keys; the
   shape the platform delivers). Its pre-install hook migrates the main
   database's schema as `_owner`, makes the schema `quota` in the counters'
   database as that database's owner and grants its `_app` rights, and the
   services sign in as `_app`, by certificate, with no password. Quota itself is
   off unless `E2E_QUOTA_MODE` is `admin` or `on`; then the lane counts against
   its own customer (`quota.customer` is the lane's name), never the
   installation's `internal`. The front end's admin endpoints are off unless
   `E2E_ADMIN` is `on`, which adds the values in "The customer's limit" below.

`e2ectl uninstall` (`just down`) removes the four releases: the application,
the infrastructure, then every database release last (the counters' and the
application's; each drops its database and roles, reclaim `delete`), gemaal's
rule for a lane. With `E2E_OWN_CLUSTER=1` the infrastructure release renders the
Cluster, so it goes after the databases, while the Cluster still stands.

### Reading a failed run

When the install fails, `e2ectl` prints what the Kubernetes API knows about the
lane to standard error: pods, jobs, events, the pods' logs (and the previous
containers' logs) and `describe`. It ends with a `cloud identity` section, for
a pod that could not get cloud credentials, which is a failure that looks like
the application's and is not:

* the ServiceAccounts the lane's pods run as (from the pods' specs, once each)
  and whether each exists in the namespace;
* the ACK `Role`, `Policy` and `PodIdentityAssociation` resources of the lane
  with `ACK.ResourceSynced` and the message of an `ACK.Terminal` or
  `ACK.Recoverable` condition; in tier=test the infra chart renders none, and
  the line says the pods use the standing ServiceAccount;
* the target role of the Pod Identity association that binds each of those
  ServiceAccounts in this namespace, read across namespaces; a refused or empty
  read is `not readable (<reason>)` and the section goes on;
* one line per container whose last state or collected logs hold a credential
  error (`CredentialRetrievalError`, `AccessDeniedException`,
  `NoCredentialProviders`, `failed to refresh cached credentials`): `pod/<pod>/<container>`
  and the first such line.

The section only reads, with a short timeout per call, and never changes the
outcome of the run. Every twelve-digit number in it, an account id in an ARN
included, is printed as `<account>`.

### The shared test Cluster

The platform fixes four things for it, and they are constants in one file
(`e2e/devel/shared.go`): the namespace `shared-url-shortener-internal-test`, the
Cluster `test-pg`, the ClusterIssuer of the roles' client certificates
`cnpg-<namespace>-<cluster>` and the server CA Secret `<cluster>-server-ca`
(the read-write host is `<cluster>-rw.<namespace>` and the cluster domain).
The Cluster is the platform's and many lanes': a lane never hibernates it
(`sleep` scales the lane's workloads down and leaves its data in it), waits for
it or deletes it; `e2ectl status` shows no database line for it.

The images are built on the runner (`hack/snapshot.sh`: GoReleaser, exactly as a
release) and pushed to the repository's ghcr.io packages as `ci-<sha>`; the
charts are packaged by `helmctl` from what was pushed and installed from the
file, never pushed.

## The customer's limit

`TestSettingAndClearingTheCustomersLimit` (`e2e/suite/limits_test.go`) sets the
lane's customer's ceiling through the front end's admin endpoint, shows that
the next create meets it, and shows that deleting it restores the plan's
default. It runs only in a lane installed for it, and skips everywhere else,
which is every lane until the repository variables below are set.

| Variable | Read by | Meaning | Default |
| --- | --- | --- | --- |
| `E2E_QUOTA_MODE` | install and suite | `off`, `admin` or `on`; the test needs `on` | unset (off) |
| `E2E_ADMIN` | install and suite | `on` installs the admin endpoints; the test needs `on` | unset (off) |
| `E2E_TLS_TRUST_DOMAIN` | install | the trust domain of the transport identity (`tls.trustDomain`) | none; required with `E2E_ADMIN=on` |
| `E2E_GATEWAY_NAMESPACE_LABELS` | install | labels of the namespace the gateway's proxy pods run in, as `k=v,k=v` | none; required with `E2E_ADMIN=on` |
| `E2E_GATEWAY_POD_LABELS` | install | labels of the gateway's proxy pods, as `k=v,k=v` | none; required with `E2E_ADMIN=on` |

The workflow passes all five from repository variables (`vars.*`) in its
job-level `env`, so the install step and the suite step read the same values.
With `E2E_ADMIN=on` and any of the last three missing, the install (and the
suite, which reads the same configuration) fails at once and names what is
missing; a lane verb that only reads or removes (`status`, `logs`, `down`) does
not need them.

With `E2E_ADMIN=on` the lane is installed with:

* `tls.components.urls.mode=strict` and `tls.trustDomain`. `LimitsService` knows
  its caller only by the verified certificate of its peer (it admits the
  release's own front end and nothing else) and refuses a call over cleartext,
  so the URL service's transport has to be on. Only `urls` is made strict:
  the redirect is fronted by a gateway that forwards cleartext, and the chart
  refuses a strict redirect. `web` and `stat` present an identity whenever
  `urls` authenticates, with no setting of their own. The identity's other
  settings (`tls.csiDriver`, `tls.grantRequest`) stay the chart's defaults; a
  cluster that needs others is a change to this list, not a hidden assumption.
* `web.admin.enabled=true`. The route is on in every lane, which the chart
  requires, and it then renders the `admin` rule that sets the route marker on
  `/admin` and `/api/admin` and removes it on every other rule.
* `networkPolicy.web.enabled=true` with ONE `from` peer: a namespace selector
  and a pod selector, built from the two label variables. The chart refuses an
  admin install whose peers do not each carry both selectors with labels,
  because an empty selector means every pod, and the marker is trustworthy only
  while the gateway is the one thing that can reach the front end's pods.

The gateway's selectors come from the environment because where the gateway
runs and how its pods are labelled is the platform's, not this repository's,
and the repository is public: the leak canary would refuse the names, and a
guess in the code would be a selector that admits the wrong pods (or none). The
values reach helm as strings (`--set-string`), so a label value such as `true`
is not turned into a boolean.

The journeys (`journey.GetLimitViaWeb`, `SetLimitViaWeb`, `DeleteLimitViaWeb`)
call the endpoint through the PUBLIC host, like every other journey, and never
write the route marker: the gateway's admin rule sets it, and a test that wrote
it would pass whether or not the rule exists. The test:

1. reads the standing (it must start on the plan's default) and sets the ceiling
   to one more than what the lane has used, which is 1 on a fresh lane (the
   other tests of the run create links against the same customer, so "1" would
   be below the counter);
2. creates a link (succeeds), then another new one (402 with a `Retry-After` in
   the future);
3. deletes the limit (the standing is the default again with room) and creates
   again (succeeds);
4. deletes the limit in `t.Cleanup` in any case.

The negative test, `TestAdminEndpointsAreRefusedWhenTheAdminRuleIsNotInFront`,
runs in a lane installed WITHOUT `E2E_ADMIN=on` (so in every lane that does not
ask for it) and asserts that `GET /api/admin/quota`, with the route marker
written by the caller, is refused with 403. What a forged marker does on a lane
that has the admin rule cannot be told apart from the real one without knowing
the platform's gateway (the rule overwrites it either way), so the test does
not try; it asserts the other half: without the rule in front, the endpoint
does not answer, whatever the caller writes.

## Housekeeping

The run's images stay in the repository's ghcr.io packages as `ci-<sha>`.
`.github/workflows/prune-ci-images.yaml` runs weekly (and on dispatch, with a
dry-run option) on a hosted runner with `packages: write` only, and deletes all
but the newest 30 `ci-<sha>` versions of each image. It never touches a version
with any other tag or an untagged one. Deleting needs the package's Actions
access role for this repository to be Admin.

## No estate particulars in this repository

The repository is public and its leak canary refuses the estate's host names.
The cluster's API endpoint and certificate authority, the access issuer, the
installs domain and the shared test bucket therefore arrive as repository
variables (`DEVEL_API_SERVER`, `DEVEL_API_CA`, `SLUIS_ISSUER`,
`E2E_INSTALLS_DOMAIN`, `E2E_ARCHIVE_BUCKET`, `E2E_ARCHIVE_REGION`; optionally
`E2E_NAMESPACE` (leave it unset: the default is the shared test namespace),
`E2E_OWN_CLUSTER`, `E2E_LANE`, `E2E_TTL`, and the variables of "The customer's
limit"), and `hack/kubeconfig.sh` writes the
kubeconfig at run time.

## Who can start it

Nobody from outside. The integration workflow has no `pull_request` trigger; a
pull request from a fork runs `ci.yaml` only (a read-only token, no secret, no
OIDC token: GitHub withholds the id-token from fork runs). The cluster's side is
a pinned group that admits only a push of `master`, a push of a release tag, or
a dispatch of `master`, each from `integration.yaml`, for this repository
alone. Changes to the workflows, the Justfile, the release configuration and
`hack/` need a code owner. Same-repository branches join the integration lane
once the pinned group is proven in use.
