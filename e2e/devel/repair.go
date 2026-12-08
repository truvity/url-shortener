package devel

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// A CANCELLED ATTEMPT leaves its helm releases half-way: pending-install or
// pending-upgrade (the job was killed during --wait), or uninstalling. Helm
// refuses to upgrade such a release ("another operation is in progress"), so a
// re-run of the same lane, which reuses it, would fail the same way for ever.
// The sweep cannot help, it never touches the current lane. Install therefore
// repairs its own lane first.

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
}

// PlanRepair decides, from `helm list --all`, what to do for the lane.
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
// An `uninstalling` release is a removal somebody started: it is finished.
func PlanRepair(listed []Listed, n Names, ci bool) RepairPlan {
	status := map[string]string{}
	for _, r := range listed {
		status[r.Name] = r.Status
	}

	var plan RepairPlan

	stuck := false

	for _, name := range []string{n.Release, n.DB, n.Infra} {
		if IsStuck(status[name]) {
			stuck = true
		}
	}

	if !stuck {
		return plan
	}

	if ci {
		for _, name := range []string{n.Release, n.DB, n.Infra} {
			if _, ok := status[name]; ok {
				plan.Uninstall = append(plan.Uninstall, name)
			}
		}

		return plan
	}

	for _, name := range []string{n.Release, n.DB, n.Infra} {
		st := status[name]

		switch {
		case !IsStuck(st):
		case name == n.Release || st == "uninstalling":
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

	plan := PlanRepair(listed, c.Names, c.CI)

	if len(plan.Refuse) > 0 {
		return fmt.Errorf("lane %s in %s has half-finished releases that hold its data (%s): "+
			"`helm rollback` them to keep the data, or `just down` to start again", c.Lane, c.Namespace, strings.Join(plan.Refuse, "; "))
	}

	for _, name := range plan.Uninstall {
		step("removing the half-finished release %s", name)

		if out, err := output(helm(ctx, "uninstall", name, "--namespace", c.Namespace, "--wait", "--timeout", helmTimeout, "--ignore-not-found")); err != nil {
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

// WithHelmFlags probes `helm version` once and sets ForceConflicts. A probe
// that fails is a warning, and the flag stays off.
func (c Config) WithHelmFlags(ctx context.Context) Config {
	if c.CI {
		return c
	}

	out, err := output(helm(ctx, "version", "--template", "{{.Version}}"))

	major := 0
	if err == nil {
		major, err = HelmMajor(out)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not read helm's version (%v): not passing --force-conflicts; "+
			"an upgrade whose replica count differs from the live one may fail on a field-manager conflict\n", err)
	}

	c.ForceConflicts = WantsForceConflicts(c.CI, major, err)

	return c
}
