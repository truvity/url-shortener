package devel

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// repairAfter is how old a half-finished row of a person's lane must be
// before it is taken for dead: helm's --timeout (10m, helmTimeout) bounds a
// live operation, plus two minutes of slack.
const repairAfter = 12 * time.Minute

// A CANCELLED ATTEMPT leaves its helm releases half-way: pending-install or
// pending-upgrade (the job was killed during --wait), or uninstalling. Helm
// refuses to upgrade such a release ("another operation is in progress"), so a
// re-run of the same lane, which reuses it, would fail the same way for ever.
// The sweep cannot help, it never touches the current lane. Install therefore
// repairs its own lane first.
//
// DEAD OR LIVE? A stuck row is also what a LIVE operation looks like while it
// runs. In CI the lane is ci-<run id> and only that run's attempts touch it,
// one after the other, and the workflow's concurrency group (`integration`,
// cancel-in-progress false, integration.yaml) queues runs: nothing else can be
// running on the lane, so a stuck row there is dead and is repaired at once
// (a cancelled attempt is re-run within seconds). A person can run `just up`
// twice in two terminals, so on a person's lane only a row older than
// repairAfter (the helm timeout, which bounds a live operation, and some
// slack) is repaired; a younger one is somebody's work in progress.

// IsStuck reports whether a helm release status is a half-finished operation
// (not deployed, not failed: failed can be upgraded).
func IsStuck(status string) bool {
	switch status {
	case "pending-install", "pending-upgrade", "pending-rollback", "uninstalling":
		return true
	default:
		return false
	}
}

// RepairPlan is what to do about a lane's half-finished releases.
type RepairPlan struct {
	// Uninstall are the releases to remove, in order.
	Uninstall []string
	// Refuse are the releases a person's lane must not lose without being
	// asked, and why.
	Refuse []string
	// Busy is set instead of everything else when a half-finished release
	// of a person's lane is too young to be dead: another operation is
	// probably running.
	Busy *BusyLane
}

// BusyLane is a live-looking operation: when the newest half-finished row
// was updated, and which releases.
type BusyLane struct {
	Started  time.Time
	Releases []string
}

// RetryAfter is when a row that young may be taken for dead.
func (b BusyLane) RetryAfter() time.Time { return b.Started.Add(repairAfter) }

// PlanRepair decides, from `helm list`, what to do for the lane.
//
// A CI lane is disposable: if any of its releases is stuck, the whole lane
// goes (application, database, infrastructure) and is installed afresh.
//
// A person's lane holds a database. A stuck application release is removed
// (it holds no data). A stuck database or infrastructure release in a
// pending-* state is NOT: uninstalling the database release drops the
// database, and the infrastructure release owns the Cluster and its volumes.
// Those are refused with the way out, a rollback that keeps the data or
// `just down` that does not. (A rollback is not done here: whether helm
// accepts one over a pending revision is not something this can try out
// without a cluster, and a repair that guesses is worse than one that asks.)
// An `uninstalling` application release is a removal somebody started: it is
// finished. An `uninstalling` database or infrastructure release is not: the
// removal would drop the database, so it is refused like pending-*, and the
// person finishes it deliberately with `just down`. (A CI lane's data is
// disposable, and its whole lane goes.)
func PlanRepair(listed []Listed, n Names, ci bool, now time.Time) RepairPlan {
	status := map[string]string{}
	updated := map[string]time.Time{}

	for _, r := range listed {
		status[r.Name] = r.Status
		updated[r.Name] = r.Updated
	}

	var plan RepairPlan

	stuck := false

	for _, name := range []string{n.Release, n.DB, n.AtoomDB, n.Infra} {
		if IsStuck(status[name]) {
			stuck = true
		}
	}

	if !stuck {
		return plan
	}

	if !ci {
		var busy BusyLane

		for _, name := range []string{n.Release, n.DB, n.AtoomDB, n.Infra} {
			if IsStuck(status[name]) && now.Sub(updated[name]) < repairAfter {
				busy.Releases = append(busy.Releases, name)

				if updated[name].After(busy.Started) {
					busy.Started = updated[name]
				}
			}
		}

		if len(busy.Releases) > 0 {
			plan.Busy = &busy

			return plan
		}
	}

	if ci {
		// The order of an uninstall (Names.Teardown): the databases last, but
		// before the infrastructure when it holds the Cluster.
		for _, name := range n.Teardown(n.DB, n.AtoomDB) {
			if _, ok := status[name]; ok {
				plan.Uninstall = append(plan.Uninstall, name)
			}
		}

		return plan
	}

	for _, name := range []string{n.Release, n.DB, n.AtoomDB, n.Infra} {
		st := status[name]

		switch {
		case !IsStuck(st):
		case name == n.Release:
			plan.Uninstall = append(plan.Uninstall, name)
		default:
			plan.Refuse = append(plan.Refuse, fmt.Sprintf("%s is %s", name, st))
		}
	}

	return plan
}

// Repair removes the lane's half-finished releases (see PlanRepair), waiting
// for each, before an install tries to upgrade them.
func Repair(ctx context.Context, c Config) error {
	listed, err := listReleases(ctx, c.Namespace)
	if err != nil {
		return err
	}

	plan := PlanRepair(listed, c.Names, c.CI, time.Now())

	if b := plan.Busy; b != nil {
		return fmt.Errorf("another helm operation on this lane looks in progress (%s, started %s): "+
			"retry after %s, or run `just down`", strings.Join(b.Releases, ", "),
			b.Started.UTC().Format("15:04:05Z"), b.RetryAfter().UTC().Format("15:04:05Z"))
	}

	if len(plan.Refuse) > 0 {
		return fmt.Errorf("lane %s in %s has half-finished releases that hold its data (%s): "+
			"`helm rollback` them to keep the data, or `just down` to start again", c.Lane, c.Namespace, strings.Join(plan.Refuse, "; "))
	}

	for _, name := range plan.Uninstall {
		step("removing the half-finished release %s", name)

		if out, err := output(helm(ctx, uninstallArgs(c, name)...)); err != nil {
			return fmt.Errorf("helm uninstall %s: %w: %s", name, err, out)
		}
	}

	return nil
}

// HelmMajor reads the major version out of `helm version`'s "v4.2.4".
func HelmMajor(version string) (int, error) {
	v := strings.TrimPrefix(strings.TrimSpace(version), "v")
	major, _, _ := strings.Cut(v, ".")

	n, err := strconv.Atoi(major)
	if err != nil {
		return 0, fmt.Errorf("helm version %q has no major number", version)
	}

	return n, nil
}

// WantsForceConflicts is the rule for helm's --force-conflicts, as gemaal's
// own: only a person's lane (a CI lane is installed once, by a fresh runner),
// and only where helm is version 4 or newer, whose server-side apply fails
// with "conflict with kubectl (subresource scale): .spec.replicas" when the
// chart's replica count differs from the one `sleep` or `wake` scaled to. A
// helm 3 does not have the flag.
func WantsForceConflicts(ci bool, major int, probeErr error) bool {
	return !ci && probeErr == nil && major >= 4
}

// helmVersion is `helm version`'s version string: stdout only, so a warning
// helm prints on stderr cannot spoil the parse.
func helmVersion(ctx context.Context) (string, error) {
	return stdout(helm(ctx, "version", "--template", "{{.Version}}"))
}

// WantsLegacyWait is the rule for helm's --wait strategy: on helm 4 or newer
// `--wait=legacy`, on helm 3 (where the value does not parse), and wherever
// the probe failed, plain `--wait`. Unlike --force-conflicts it holds for CI
// lanes as well.
func WantsLegacyWait(major int, probeErr error) bool {
	return probeErr == nil && major >= 4
}

// WithHelmFlags probes `helm version` once and sets what depends on it:
// ForceConflicts and LegacyWait. A probe that fails is a warning, and both
// stay off.
func (c Config) WithHelmFlags(ctx context.Context) Config {
	out, err := helmVersion(ctx)

	major := 0
	if err == nil {
		major, err = HelmMajor(out)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not read helm's version (%v): not passing --force-conflicts or --wait=legacy; "+
			"an upgrade whose replica count differs from the live one may fail on a field-manager conflict, "+
			"and on helm 4 the wait may need watch permission\n", err)
	}

	c.ForceConflicts = WantsForceConflicts(c.CI, major, err)
	c.LegacyWait = WantsLegacyWait(major, err)

	return c
}
