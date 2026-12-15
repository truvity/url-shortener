package devel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Timeouts. helm --wait returns when the pods are ready, which is earlier
// than the gateway serves the new route; WaitPublic covers that.
const helmTimeout = "10m"

// kubectl and helm are the Kubernetes API and nothing else: no port-forward,
// no exec.
func kubectl(ctx context.Context, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, "kubectl", append([]string{"--context", Kubecontext}, args...)...) //nolint:gosec // fixed argv
}

func helm(ctx context.Context, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, "helm", append([]string{"--kube-context", Kubecontext}, args...)...) //nolint:gosec // fixed argv
}

func output(cmd *exec.Cmd) (string, error) {
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf

	err := cmd.Run()

	return strings.TrimSpace(buf.String()), err
}

// stdout runs the command and returns what it printed on stdout alone, for
// output a caller parses: a warning on stderr (helm prints deprecations and
// kubeconfig notices there) is not part of it. A failure carries stderr in its
// message.
func stdout(cmd *exec.Cmd) (string, error) {
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut

	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(errOut.String()); msg != "" {
			return "", fmt.Errorf("%w: %s", err, msg)
		}

		return "", err
	}

	return strings.TrimSpace(out.String()), nil
}

func step(format string, args ...any) { fmt.Fprintf(os.Stderr, "==> "+format+"\n", args...) }

// ChartTgzs finds the packaged application and infrastructure charts.
func ChartTgzs(dir string) (app, infra string, err error) {
	all, err := filepath.Glob(filepath.Join(dir, App+"-*.tgz"))
	if err != nil {
		return "", "", err
	}

	sort.Strings(all)

	for _, f := range all {
		name := filepath.Base(f)

		switch {
		case strings.HasPrefix(name, App+"-infra-"):
			infra = f
		case strings.HasPrefix(name, App+"-e2e-"):
		default:
			app = f
		}
	}

	if app == "" || infra == "" {
		return "", "", fmt.Errorf("no packaged %s and %s-infra charts under %s: run `just snapshot` first", App, App, dir)
	}

	return app, infra, nil
}

// Install deploys the lane's install into its namespace through the Kubernetes
// API, idempotently (every step is `helm upgrade --install`, so a second run
// upgrades what is there) and on a sleeping lane first wakes it, because a
// chart upgrade does not put back the replicas `sleep` took away:
//
//  1. the accounts, which the charts take by name and never invent;
//  2. the infrastructure release (the stream; in own-Cluster mode also the
//     database Cluster with its own client CA, and a wait for it to be ready);
//  3. the platform's database releases (cnpg-database, slot mode), into the
//     shared test Cluster (or the lane's own), which make the database, its
//     _owner and _app roles, their client certificates and the database-level
//     grants (helm --wait returns after its grants hook): the application's
//     and the counters';
//  4. the application release, whose pre-install hook migrates the schema in
//     the cluster as _owner (helm --wait returns only when it completed).
//
// Nothing here needs the database, the broker or the bucket from outside.
func Install(ctx context.Context, c Config) error {
	appTgz, infraTgz, err := ChartTgzs(c.ChartsDir)
	if err != nil {
		return err
	}

	c = c.WithHelmFlags(ctx)

	if err := Repair(ctx, c); err != nil {
		return err
	}

	if err := Wake(ctx, c); err != nil {
		return err
	}

	step("accounts in %s", c.Namespace)

	if err := c.ensureAccounts(ctx); err != nil {
		return err
	}

	step("infrastructure release %s", c.InfraRelease())

	if err := helmInstall(ctx, c, c.InfraRelease(), infraTgz, "", c.InfraSet()); err != nil {
		Diagnose(ctx, c)

		return err
	}

	// The shared Cluster is the platform's, not this lane's: it is not ours to
	// wait for, and the database release's own --wait says whether it answers.
	if c.OwnCluster() {
		step("waiting for the database %s", c.Cluster())

		if err := waitDatabase(ctx, c, clusterTimeout, pollInterval); err != nil {
			Diagnose(ctx, c)

			return fmt.Errorf("the database did not become ready: %w", err)
		}
	}

	step("database release %s (%s %s)", c.DBRelease(), CNPGDatabaseChart, CNPGDatabaseVersion)

	if err := helmInstall(ctx, c, c.DBRelease(), CNPGDatabaseChart, CNPGDatabaseVersion, c.DBSet()); err != nil {
		Diagnose(ctx, c)

		return err
	}

	step("counters' database release %s (%s %s)", c.AtoomDBRelease(), CNPGDatabaseChart, CNPGDatabaseVersion)

	if err := helmInstall(ctx, c, c.AtoomDBRelease(), CNPGDatabaseChart, CNPGDatabaseVersion, c.AtoomDBSet()); err != nil {
		Diagnose(ctx, c)

		return err
	}

	step("application release %s", c.Release)

	if err := helmInstall(ctx, c, c.Release, appTgz, "", c.AppSet()); err != nil {
		Diagnose(ctx, c)

		return err
	}

	releaseHold(ctx, c)

	return nil
}

// releaseHold clears a keep-until hold the upgrades carried forward (see
// hold.go): the lane is in use again and its `updated` is fresh. A failure
// leaves a hold that expires by itself, so it is a warning.
func releaseHold(ctx context.Context, c Config) {
	if err := Release(ctx, c); err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not clear the lane's hold against the TTL sweep: %v\n", err)
	}
}

// helmArgs is one `helm upgrade --install` of the lane, stamped with the
// gemaal ledger labels (helm's --labels, on the release Secret) so the
// platform's sweeper can attribute the release to its lane. The label is
// gemaal.io/execution-id=<lane>, exactly: the platform's CNPG-stall
// workaround finds the lane's releases by it.
//
// The wait is `--wait=legacy` on helm 4 or newer (c.LegacyWait, from the same
// version probe as --force-conflicts) and plain `--wait` on helm 3, where the
// value does not parse. Helm 4's default wait is the kstatus watcher, which
// needs list and watch on every kind in the release, the CNPG Cluster
// included; the role the suite runs as has no watch (see poll.go). The legacy
// wait polls get and list on the standard kinds and skips custom resources,
// and the poll of the Cluster after the infrastructure release (waitDatabase)
// covers the one that matters.
func helmArgs(c Config, release, chart, version string, set []string) []string {
	args := []string{"upgrade", "--install", release, chart, "--namespace", c.Namespace, c.waitFlag(), "--timeout", helmTimeout}
	if c.ForceConflicts {
		// Together: helm 4 refuses --force-conflicts alone on a release helm 3
		// installed ("forceConflicts enabled when serverSideApply disabled"),
		// because the default, auto, follows the old release's client-side apply.
		args = append(args, "--server-side=true", "--force-conflicts")
	}

	args = append(args, "--labels", strings.Join(c.Names.Ledger(c.TTL), ","))

	if version != "" {
		args = append(args, "--version", version)
	}

	for _, s := range set {
		args = append(args, setFlag(s), s)
	}

	return args
}

// waitFlag is helm's --wait, as `--wait=legacy` on helm 4 or newer (see
// helmArgs for why) and plain `--wait` otherwise. Helm 4's uninstall takes
// the same flag with the same watcher default, so it is used there too.
func (c Config) waitFlag() string {
	if c.LegacyWait {
		return "--wait=legacy"
	}

	return "--wait"
}

// uninstallArgs is one `helm uninstall` of a release of the lane.
func uninstallArgs(c Config, release string) []string {
	return []string{"uninstall", release, "--namespace", c.Namespace, c.waitFlag(), "--timeout", helmTimeout, "--ignore-not-found"}
}

func helmInstall(ctx context.Context, c Config, release, chart, version string, set []string) error {
	cmd := helm(ctx, helmArgs(c, release, chart, version, set)...)
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("helm install %s: %w", release, err)
	}

	return nil
}

func (c Config) ensureAccounts(ctx context.Context) error {
	for _, sa := range c.Accounts() {
		if out, err := output(kubectl(ctx, "-n", c.Namespace, "create", "serviceaccount", sa)); err != nil && !strings.Contains(out, "AlreadyExists") {
			return fmt.Errorf("create ServiceAccount %s: %w: %s", sa, err, out)
		}
	}

	return nil
}

// Uninstall removes what Install made: the application, the infrastructure,
// then every database release last (reclaim delete drops the database and its
// roles). In own-Cluster mode the infrastructure release renders the Cluster,
// so it goes after the databases, while the Cluster still stands. It is meant for
// `if: always()`: it tolerates everything already being gone, and wakes a
// sleeping lane first (a hibernated Cluster cannot drop its database).
func Uninstall(ctx context.Context, c Config) error {
	c = c.WithHelmFlags(ctx)

	if err := Wake(ctx, c); err != nil {
		fmt.Fprintf(os.Stderr, "uninstall: could not wake the lane first (%v); trying anyway\n", err)
	}

	return uninstallRelease(ctx, c, c.Release)
}

func uninstallRelease(ctx context.Context, c Config, release string) error {
	var errs []error

	for _, name := range teardownOrder(c.OwnCluster(), release, release+"-infra", []string{CountersDBRelease(release), release + "-db"}) {
		step("uninstalling %s", name)

		out, err := output(helm(ctx, uninstallArgs(c, name)...))
		if err != nil {
			errs = append(errs, fmt.Errorf("helm uninstall %s: %w: %s", name, err, out))
		}
	}

	args := []string{"-n", c.Namespace, "delete", "--ignore-not-found", "--wait=false"}
	for _, sa := range accountsOf(release) {
		args = append(args, "serviceaccount/"+sa)
	}

	if out, err := output(kubectl(ctx, args...)); err != nil {
		errs = append(errs, fmt.Errorf("delete the install's objects: %w: %s", err, out))
	}

	return errors.Join(errs...)
}

// Sweep uninstalls the CI lanes of earlier runs that were killed before their
// own cleanup (a cancelled job is SIGKILLed past every trap, and `always()`
// does not survive a runner that vanished). Only CI lanes (IsCILane) older
// than maxAge are touched, and never this lane. A person's lane is never
// swept: it sleeps.
//
// TODO: retire this when the platform's sweeper (gemaal, by the ledger
// labels Install stamps) covers the namespace the CI lanes live in.
func Sweep(ctx context.Context, c Config, maxAge time.Duration) error {
	c = c.WithHelmFlags(ctx)

	listed, err := listReleases(ctx, c.Namespace)
	if err != nil {
		return err
	}

	var errs []error

	for _, name := range StaleReleases(listed, c.Release, maxAge, time.Now()) {
		step("sweeping %s", name)

		if err := uninstallRelease(ctx, c, name); err != nil {
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}

// Listed is one row of `helm list`.
type Listed struct {
	Name     string
	Status   string
	Chart    string
	Revision string
	Updated  time.Time
}

// listArgs is the argv of the release listing, after the kube context.
//
// No status filter and no --all: helm 4 lists every state by default
// (pending-* and uninstalling included, which the repair needs). helm 3 needed
// --all for that, and helm 4 has no such flag: it exits 1 with "unknown flag".
func listArgs(namespace string) []string {
	return []string{"list", "--namespace", namespace, "--output", "json"}
}

func listReleases(ctx context.Context, namespace string) ([]Listed, error) {
	// stdout() carries helm's stderr into the error, so a failing helm call
	// says why instead of "exit status 1".
	out, err := stdout(helm(ctx, listArgs(namespace)...))
	if err != nil {
		return nil, fmt.Errorf("list releases: %w", err)
	}

	return ParseReleases([]byte(out))
}

// ParseReleases reads `helm list --output json`; a row whose timestamp does
// not parse is skipped.
func ParseReleases(data []byte) ([]Listed, error) {
	var rows []struct {
		Name     string `json:"name"`
		Updated  string `json:"updated"`
		Status   string `json:"status"`
		Chart    string `json:"chart"`
		Revision string `json:"revision"`
	}

	if err := json.Unmarshal(data, &rows); err != nil {
		return nil, fmt.Errorf("parse the release list: %w", err)
	}

	out := make([]Listed, 0, len(rows))

	for _, r := range rows {
		// helm prints "2026-10-22 21:00:00.123456 +0000 UTC".
		trimmed := r.Updated
		if i := strings.Index(trimmed, " m="); i >= 0 {
			trimmed = trimmed[:i]
		}

		t, err := time.Parse("2006-01-02 15:04:05.999999999 -0700 MST", trimmed)
		if err != nil {
			continue
		}

		out = append(out, Listed{Name: r.Name, Status: r.Status, Chart: r.Chart, Revision: r.Revision, Updated: t})
	}

	return out, nil
}

// IsCILane reports whether a release name belongs to a CI lane
// (us-ci-<run>, with or without -infra and -db) or to the run-and-attempt
// scheme this package used before lanes (us-r<run>-a<n>): only those are
// ever swept. A person's lane is not.
func IsCILane(name string) bool {
	return strings.HasPrefix(name, Component+"-"+ciLanePrefix) || legacyRun.MatchString(name)
}

// legacyRun is the pre-lane CI release (us-r<run>-a<attempt>); the sweep
// still removes what an earlier run of the old scheme left, and this goes
// with it.
var legacyRun = regexp.MustCompile(`^us-r[0-9]+-a[0-9]+$`)

// laneOf is the lane's application release a release row belongs to. The
// counters' database release (url-shortener-atom-<lane>-db) is read back to the lane's
// application release: trimming only "-db" would name a release that is not
// the lane's.
func laneOf(name string) string {
	if release, ok := applicationReleaseOf(name); ok {
		return release
	}

	return strings.TrimSuffix(strings.TrimSuffix(name, "-infra"), "-db")
}

// StaleReleases picks the CI lanes to sweep: not the current one, and idle,
// by the newest `updated` of the lane's releases (as gemaal ages a tenant): an
// old -infra next to a fresh application or database release is a lane in
// use. Each lane is returned once, by its application release name, which
// also names a lane whose application release is already gone.
func StaleReleases(listed []Listed, current string, maxAge time.Duration, now time.Time) []string {
	newest := map[string]time.Time{}

	for _, r := range listed {
		name := laneOf(r.Name)
		if !IsCILane(name) || name == current {
			continue
		}

		if r.Updated.After(newest[name]) {
			newest[name] = r.Updated
		}
	}

	var out []string

	for name, updated := range newest {
		if now.Sub(updated) >= maxAge {
			out = append(out, name)
		}
	}

	sort.Strings(out)

	return out
}

// Diagnose prints what the Kubernetes API knows about a release that did not
// come up. Best effort and read only: it runs on the way out of a failure
// that matters more.
func Diagnose(ctx context.Context, c Config) {
	// logs is what the pod log sections printed, kept for the identity
	// section to read credential errors from.
	var logs bytes.Buffer

	run := func(also io.Writer, title string, args ...string) {
		fmt.Fprintf(os.Stderr, "\n==== %s ====\n", title)

		cmd := kubectl(ctx, append([]string{"-n", c.Namespace}, args...)...)
		cmd.Stdout = io.MultiWriter(os.Stderr, also)
		cmd.Stderr = os.Stderr

		if err := cmd.Run(); err != nil {
			fmt.Fprintf(os.Stderr, "(%v)\n", err)
		}
	}
	section := func(title string, args ...string) { run(io.Discard, title, args...) }
	captured := func(title string, args ...string) { run(&logs, title, args...) }

	sel := c.Names.Selector()

	section("pods", "get", "pods", "-l", sel, "-o", "wide")
	section("jobs", "get", "jobs", "-l", sel)
	section("database", "get", "cluster.postgresql.cnpg.io/"+c.Cluster())
	section("database objects", "get", "databases.postgresql.cnpg.io,databaseroles.postgresql.cnpg.io,certificates.cert-manager.io", "-o", "wide")
	section("database release jobs logs", "logs", "-l", "app.kubernetes.io/instance="+c.DBRelease(), "--all-containers", "--tail=100", "--prefix", "--ignore-errors")
	section("counters' database release jobs logs", "logs", "-l", "app.kubernetes.io/instance="+c.AtoomDBRelease(), "--all-containers", "--tail=100", "--prefix", "--ignore-errors")
	section("stream", "get", "streams.jetstream.nats.io", "-l", sel)
	section("route", "get", "httproute", "-l", sel)
	section("events", "get", "events", "--sort-by=.lastTimestamp")
	section("migrate logs", "logs", "-l", "app.kubernetes.io/instance="+c.Release+",app.kubernetes.io/component=migrate", "--all-containers", "--tail=200", "--prefix")
	// What a pod that is not ready said, and what the one that crashed said
	// before it was restarted: the first thing anybody asks of a failed run.
	captured("pod logs", "logs", "-l", "app.kubernetes.io/instance="+c.Release, "--all-containers", "--tail=60", "--prefix", "--ignore-errors")
	captured("previous pod logs", "logs", "-l", "app.kubernetes.io/instance="+c.Release, "--all-containers", "--previous", "--tail=60", "--prefix", "--ignore-errors")
	section("describe", "describe", "pods", "-l", "app.kubernetes.io/instance="+c.Release)
	// Why a pod could not get cloud credentials is in the ServiceAccount, the
	// Pod Identity association and its role, none of which the sections above
	// print.
	identityReport(ctx, os.Stderr, c, logs.String())
}

// Env is what the test process reads: the lane's public base URL, and the
// lane and namespace (so the test process does not ask the cluster who the
// person is a second time), and the switch of own-Cluster mode when it is on
// (so the names the test process derives are the ones the install used).
func Env(c Config) map[string]string {
	env := map[string]string{
		"E2E_URL":       c.BaseURL(),
		"E2E_NAMESPACE": c.Namespace,
		"E2E_LANE":      c.Lane,
	}

	if c.OwnCluster() {
		env[OwnClusterVar] = "1"
	}

	return env
}
