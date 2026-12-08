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
| namespace | this repository's CI namespace | `emp-<slug>` |
| application release | `us-ci-48048265300` | `us-emp-jsmit` |
| infrastructure release | `us-ci-48048265300-infra` | `us-emp-jsmit-infra` |
| database release | `us-ci-48048265300-db` | `us-emp-jsmit-db` |
| database | `us_ci_48048265300` | `us_emp_jsmit` |
| public host | `us-ci-48048265300.<installs domain>` | `us-emp-jsmit.<installs domain>` |
| ledger label | `gemaal.io/execution-id=ci-48048265300` | `gemaal.io/execution-id=emp-jsmit` |

(`48048265300` stands for a run id; `jsmit` for a person's slug.) The names are
built in one place, `NewNames` in `e2e/devel/lane.go`, and pinned by tests.

* **The slug** is the one `emp:{slug}` group of your own cluster token (`kubectl
  auth whoami`), the way gemaal's harness reads it. `E2E_LANE` names the lane
  yourself.
* **The namespace** is `E2E_NAMESPACE` when set; otherwise this repository's CI
  namespace in CI, and `emp-<slug>` for a person. Moving every lane into one
  shared namespace per installation is that variable and nothing else.
* **The component is `us`**, not `url-shortener`. The platform's database
  release names a Job `<cluster>-<component>-<lane>-grants`, and its pods carry
  that name as a label, which Kubernetes caps at 63 bytes; with the product's
  full name a CI lane overran it, which is why the lane used to be a constant.
  With the short token the lane of any run id fits, a lane that would not is
  refused instead of cut, and a test holds the bound.
* **Ledger labels.** All three releases carry `gemaal.io/execution-id=<lane>`
  (and `gemaal.io/ttl` when `E2E_TTL`, a Go duration, is set) on the release
  Secret, so the platform's sweeper can attribute them. Until it sweeps the
  namespace, `e2ectl sweep` removes CI lanes (`us-ci-*`) not touched for three
  hours; it never touches a person's lane.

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
just sleep                 # idle: workloads to zero, database hibernated, data kept
just wake                  # back (`just up` wakes first, so a new version restores the replicas too)
just down                  # remove the lane now
```

`just sleep` and `just wake` are plain kubectl on the lane's own objects until
`gemaalctl sleep` and `gemaalctl wake` are released. Each Deployment and
StatefulSet of the lane gets the annotation `gemaal.io/replicas-before-sleep`
with its count and is scaled to zero through the scale subresource; the lane's
own database Cluster gets CloudNativePG's `cnpg.io/hibernation=on`, which
stops the instances and keeps the volumes. Waking reverses it, the database
first. `just down` wakes a sleeping lane first (a hibernated Cluster cannot drop
its database).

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
2. installs `url-shortener-infra` as `<release>-infra` (the database Cluster,
   the stream), waits for the database. With `postgres.clientCA` the Cluster
   brings its own client CA and the namespaced Issuer `<infra release>-pg-client`,
   and admits client certificates only (exception ci-own-cnpg-cluster, until
   test-pg);
3. installs the platform's database release `<release>-db` (`cnpg-database`
   of truvity/cnpg, slot mode, reclaim `delete`): the database `us_<lane>`, its
   `_owner` and `_app` roles, their client certificates and the database-level
   grants, as the platform does on the shared clusters;
4. installs `url-shortener` with the explicit interface
   `postgres: {host, database, ownerSecret, appSecret, serverCASecret}`; its
   pre-install hook migrates the schema as `_owner` and grants `_app` its
   rights, and the services sign in as `_app`, by certificate, with no
   password.

`e2ectl uninstall` (`just down`) removes the three releases in the reverse
order: the application, the database release (which drops the database and its
roles while the Cluster still stands), then the infrastructure.

The images are built on the runner (`hack/snapshot.sh`: GoReleaser, exactly as a
release) and pushed to the repository's ghcr.io packages as `ci-<sha>`; the
charts are packaged by `helmctl` from what was pushed and installed from the
file, never pushed.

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
`E2E_NAMESPACE`, `E2E_LANE`, `E2E_TTL`), and `hack/kubeconfig.sh` writes the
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
