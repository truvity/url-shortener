package devel_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/truvity/url-shortener/e2e/devel"
)

func TestWhichStatusesAreHalfFinished(t *testing.T) {
	for status, want := range map[string]bool{
		"pending-install":  true,
		"pending-upgrade":  true,
		"pending-rollback": true,
		"uninstalling":     true,
		"deployed":         false,
		"failed":           false, // helm can upgrade a failed release
		"superseded":       false,
		"uninstalled":      false,
		"unknown":          false,
		"":                 false,
	} {
		if got := devel.IsStuck(status); got != want {
			t.Errorf("IsStuck(%q) = %v, want %v", status, got, want)
		}
	}
}

func lane(t *testing.T, name string) devel.Names {
	t.Helper()

	n, err := devel.NewNames(devel.Component, name)
	if err != nil {
		t.Fatal(err)
	}

	return n
}

var repairNow = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

// rows are the lane's releases, last updated an hour ago.
func rows(n devel.Names, app, db, infra string) []devel.Listed {
	return rowsAt(n, repairNow.Add(-time.Hour), app, db, infra)
}

func rowsAt(n devel.Names, updated time.Time, app, db, infra string) []devel.Listed {
	var out []devel.Listed

	for name, st := range map[string]string{n.Release: app, n.DB: db, n.Infra: infra} {
		if st != "" {
			out = append(out, devel.Listed{Name: name, Status: st, Updated: updated})
		}
	}

	return out
}

func TestACILaneWithAStuckReleaseIsRemovedWhole(t *testing.T) {
	n := lane(t, "ci-48048265")

	// The cancelled attempt: infra deployed, db deployed, app mid-upgrade.
	plan := devel.PlanRepair(rows(n, "pending-upgrade", "deployed", "deployed"), n, true, repairNow)
	if got, want := fmt.Sprint(plan.Uninstall), fmt.Sprint([]string{n.Release, n.Infra, n.DB}); got != want || len(plan.Refuse) != 0 {
		t.Errorf("got %+v, want uninstall %s", plan, want)
	}

	// With a Cluster of its own the infrastructure release holds it, so the
	// databases go first.
	own, err := devel.NewOwnClusterNames(devel.Component, "ci-48048265")
	if err != nil {
		t.Fatal(err)
	}

	plan = devel.PlanRepair(rows(own, "pending-upgrade", "deployed", "deployed"), own, true, repairNow)
	if got, want := fmt.Sprint(plan.Uninstall), fmt.Sprint([]string{own.Release, own.DB, own.Infra}); got != want {
		t.Errorf("own Cluster: got %s, want uninstall %s", got, want)
	}

	// Cancelled in the first install, so only infra exists, pending.
	plan = devel.PlanRepair(rows(n, "", "", "pending-install"), n, true, repairNow)
	if fmt.Sprint(plan.Uninstall) != fmt.Sprint([]string{n.Infra}) {
		t.Errorf("%+v", plan)
	}

	// Another lane's stuck release is not this lane's business.
	other := lane(t, "ci-1")
	if plan := devel.PlanRepair(rows(other, "pending-install", "", ""), n, true, repairNow); len(plan.Uninstall) != 0 || len(plan.Refuse) != 0 {
		t.Errorf("another lane's release was planned: %+v", plan)
	}
}

func TestAHealthyOrFailedLaneNeedsNoRepair(t *testing.T) {
	n := lane(t, "ci-5")

	for _, app := range []string{"deployed", "failed"} {
		if plan := devel.PlanRepair(rows(n, app, "deployed", "deployed"), n, true, repairNow); len(plan.Uninstall) != 0 || len(plan.Refuse) != 0 {
			t.Errorf("app %s: %+v", app, plan)
		}
	}

	if plan := devel.PlanRepair(nil, n, false, repairNow); len(plan.Uninstall) != 0 {
		t.Errorf("an empty lane: %+v", plan)
	}
}

// A person's database and Cluster are not thrown away to unblock an upgrade.
func TestAPersonsDataIsNotDroppedToRepairARelease(t *testing.T) {
	n := lane(t, "emp-jsmit")

	plan := devel.PlanRepair(rows(n, "pending-upgrade", "deployed", "deployed"), n, false, repairNow)
	if fmt.Sprint(plan.Uninstall) != fmt.Sprint([]string{n.Release}) || len(plan.Refuse) != 0 {
		t.Errorf("a stuck application release holds no data: %+v", plan)
	}

	plan = devel.PlanRepair(rows(n, "deployed", "pending-upgrade", "deployed"), n, false, repairNow)
	if len(plan.Uninstall) != 0 || len(plan.Refuse) != 1 || !strings.Contains(plan.Refuse[0], n.DB+" is pending-upgrade") {
		t.Errorf("the database release would be uninstalled, and the database dropped: %+v", plan)
	}

	plan = devel.PlanRepair(rows(n, "pending-upgrade", "deployed", "pending-rollback"), n, false, repairNow)
	if fmt.Sprint(plan.Uninstall) != fmt.Sprint([]string{n.Release}) || len(plan.Refuse) != 1 {
		t.Errorf("the Cluster's release was not refused: %+v", plan)
	}

	// An application release's removal that somebody started is finished.
	plan = devel.PlanRepair(rows(n, "uninstalling", "deployed", "deployed"), n, false, repairNow)
	if fmt.Sprint(plan.Uninstall) != fmt.Sprint([]string{n.Release}) || len(plan.Refuse) != 0 {
		t.Errorf("%+v", plan)
	}
}

// Finishing a person's database or Cluster removal would drop their data
// without them asking: it is refused like pending-*, with `just down` the way
// out. A CI lane keeps going whole.
func TestAPersonsUninstallingDataReleaseIsNotFinished(t *testing.T) {
	n := lane(t, "emp-jsmit")

	for _, c := range []struct {
		db, infra string
		refused   string
	}{
		{"uninstalling", "deployed", n.DB + " is uninstalling"},
		{"deployed", "uninstalling", n.Infra + " is uninstalling"},
	} {
		plan := devel.PlanRepair(rows(n, "deployed", c.db, c.infra), n, false, repairNow)
		if len(plan.Uninstall) != 0 || len(plan.Refuse) != 1 || !strings.Contains(plan.Refuse[0], c.refused) {
			t.Errorf("db %s, infra %s: the removal would be finished and the data dropped: %+v", c.db, c.infra, plan)
		}
	}

	ci := lane(t, "ci-48048265")

	plan := devel.PlanRepair(rows(ci, "deployed", "uninstalling", "deployed"), ci, true, repairNow)
	if len(plan.Refuse) != 0 || len(plan.Uninstall) != 3 {
		t.Errorf("a CI lane goes whole: %+v", plan)
	}
}

// A person's second `just up` in another terminal must not take the first's
// live operation for a dead one.
func TestAYoungHalfFinishedReleaseOfAPersonIsSomebodysWork(t *testing.T) {
	n := lane(t, "emp-jsmit")

	young := repairNow.Add(-3 * time.Minute)

	plan := devel.PlanRepair(rowsAt(n, young, "pending-upgrade", "deployed", "deployed"), n, false, repairNow)
	if plan.Busy == nil || len(plan.Uninstall) != 0 || len(plan.Refuse) != 0 || plan.Busy.Releases[0] != n.Release {
		t.Fatalf("a 3-minute-old pending release was taken for dead: %+v", plan)
	}

	if want := young.Add(devel.RepairAfter); !plan.Busy.RetryAfter().Equal(want) {
		t.Errorf("retry after %v, want %v", plan.Busy.RetryAfter(), want)
	}

	// Past the helm timeout and the slack, the row is dead.
	old := repairNow.Add(-devel.RepairAfter - time.Minute)

	plan = devel.PlanRepair(rowsAt(n, old, "pending-upgrade", "deployed", "deployed"), n, false, repairNow)
	if plan.Busy != nil || fmt.Sprint(plan.Uninstall) != fmt.Sprint([]string{n.Release}) {
		t.Errorf("a 13-minute-old pending release was not repaired: %+v", plan)
	}

	// A young row of a person's DEPLOYED lane is not a busy lane.
	if plan := devel.PlanRepair(rowsAt(n, young, "deployed", "deployed", "deployed"), n, false, repairNow); plan.Busy != nil {
		t.Errorf("%+v", plan)
	}
}

// A CI lane belongs to one run, whose attempts and whose workflow runs are
// serial (the `integration` concurrency group): a cancelled attempt is
// re-run within seconds and its stuck release must be repaired at once.
func TestACILaneIsRepairedAtOnceHoweverYoungTheRow(t *testing.T) {
	n := lane(t, "ci-48048265")

	plan := devel.PlanRepair(rowsAt(n, repairNow.Add(-5*time.Second), "pending-install", "", "deployed"), n, true, repairNow)
	if plan.Busy != nil || len(plan.Uninstall) != 2 {
		t.Errorf("%+v", plan)
	}
}

// What bounds a live helm operation is the helm timeout; the age rule must be
// longer than it.
func TestTheRepairAgeExceedsTheHelmTimeout(t *testing.T) {
	timeout, err := time.ParseDuration(devel.HelmTimeout)
	if err != nil || devel.RepairAfter <= timeout {
		t.Errorf("repair after %s, helm timeout %s (%v)", devel.RepairAfter, timeout, err)
	}
}

func TestHelmMajor(t *testing.T) {
	for in, want := range map[string]int{"v4.2.4": 4, "v3.18.0\n": 3, "4.0.0-rc.1": 4, "v10.1.0": 10} {
		if got, err := devel.HelmMajor(in); err != nil || got != want {
			t.Errorf("%q: %d %v", in, got, err)
		}
	}

	for _, in := range []string{"", "helm", "vX.1"} {
		if _, err := devel.HelmMajor(in); err == nil {
			t.Errorf("%q was accepted", in)
		}
	}
}

// --force-conflicts: a person's lane, helm 4 or newer, nothing else.
func TestForceConflictsOnlyForAPersonOnHelm4(t *testing.T) {
	boom := errors.New("no helm")

	for _, tc := range []struct {
		ci    bool
		major int
		err   error
		want  bool
	}{
		{false, 4, nil, true},
		{false, 5, nil, true},
		{false, 3, nil, false},
		{true, 4, nil, false},
		{false, 0, boom, false},
		{true, 0, boom, false},
	} {
		if got := devel.WantsForceConflicts(tc.ci, tc.major, tc.err); got != tc.want {
			t.Errorf("%+v: %v", tc, got)
		}
	}

	c := config()
	if args := strings.Join(devel.HelmArgs(c, c.Release, "app.tgz", "", nil), " "); strings.Contains(args, "--force-conflicts") {
		t.Errorf("a plain install is given --force-conflicts: %s", args)
	}

	c.ForceConflicts = true
	// Helm 4 refuses --force-conflicts without server-side apply on a release
	// helm 3 installed: the two go together, in this order, or neither does.
	args := strings.Join(devel.HelmArgs(c, c.Release, "app.tgz", "", nil), " ")
	if !strings.Contains(args, "--server-side=true --force-conflicts") || !strings.Contains(args, "upgrade --install") {
		t.Errorf("%s", args)
	}

	c.ForceConflicts = false
	if args := strings.Join(devel.HelmArgs(c, c.Release, "app.tgz", "", nil), " "); strings.Contains(args, "--server-side") {
		t.Errorf("--server-side without --force-conflicts: %s", args)
	}
}

// --wait=legacy: helm 4 or newer, where the default wait watches; helm 3 and
// an unreadable version keep plain --wait, which is all helm 3 parses.
func TestLegacyWaitOnlyOnHelm4(t *testing.T) {
	boom := errors.New("no helm")

	for _, tc := range []struct {
		major int
		err   error
		want  bool
	}{
		{4, nil, true},
		{5, nil, true},
		{3, nil, false},
		{0, boom, false},
	} {
		if got := devel.WantsLegacyWait(tc.major, tc.err); got != tc.want {
			t.Errorf("%+v: %v", tc, got)
		}
	}

	c := config()

	for _, ci := range []bool{false, true} {
		c.CI = ci

		c.LegacyWait = true

		args := devel.HelmArgs(c, c.Release, "app.tgz", "", nil)
		if !slices.Contains(args, "--wait=legacy") || slices.Contains(args, "--wait") {
			t.Errorf("helm 4 (ci=%v): %v", ci, args)
		}

		c.LegacyWait = false

		args = devel.HelmArgs(c, c.Release, "app.tgz", "", nil)
		if !slices.Contains(args, "--wait") || slices.Contains(args, "--wait=legacy") {
			t.Errorf("helm 3 (ci=%v): %v", ci, args)
		}
	}
}

func TestParseHold(t *testing.T) {
	for in, want := range map[string]time.Duration{"7d": 7 * 24 * time.Hour, "1d": 24 * time.Hour, "36h": 36 * time.Hour, "90m": 90 * time.Minute} {
		if got, err := devel.ParseHold(in); err != nil || got != want {
			t.Errorf("%q: %v %v", in, got, err)
		}
	}

	for _, in := range []string{"", "0", "0d", "-1h", "soon", "7 days", "1.5d"} {
		if _, err := devel.ParseHold(in); err == nil {
			t.Errorf("%q was accepted", in)
		}
	}
}

func secret(keep, marker string) devel.ReleaseSecret {
	return devel.ReleaseSecret{Release: "r", Name: "sh.helm.release.v1.r.v1", KeepUntil: keep, SleepHold: marker}
}

// The marker carries the keep-until it was written with: the hold is ours only
// while the two are equal.
func TestAHoldIsOursOnlyWhileTheMarkerEqualsIt(t *testing.T) {
	const ours, theirs = "20261215T123005Z", "20270101T000000Z"

	for name, tc := range map[string]struct {
		s      devel.ReleaseSecret
		ours   bool
		stale  bool
		remove string
	}{
		"match":              {secret(ours, ours), true, false, "gemaal.io/keep-until- gemaal.io/sleep-hold- gemaal.io/sleep-hold-prev-"},
		"mismatch":           {secret(theirs, ours), false, true, "gemaal.io/sleep-hold- gemaal.io/sleep-hold-prev-"},
		"keep-until removed": {secret("", ours), false, true, "gemaal.io/sleep-hold- gemaal.io/sleep-hold-prev-"},
		"absent":             {secret("", ""), false, false, ""},
		"theirs, no marker":  {secret(theirs, ""), false, false, ""},
	} {
		if tc.s.OurHold() != tc.ours || tc.s.StaleMarker() != tc.stale {
			t.Errorf("%s: ours %v stale %v", name, tc.s.OurHold(), tc.s.StaleMarker())
		}

		if got := strings.Join(devel.ReleaseLabels(tc.s, repairNow), " "); got != tc.remove {
			t.Errorf("%s: removes %q, want %q", name, got, tc.remove)
		}
	}
}

// Writing a hold never shortens or replaces somebody else's: wake's 14h grace
// must not replace a person's longer hold, and a hold that does not parse is
// left as it is, because gemaal holds on it.
func TestAHoldDoesNotReplaceALongerOne(t *testing.T) {
	until := time.Date(2026, 12, 9, 2, 0, 0, 0, time.UTC)

	names := func(in []devel.ReleaseSecret) string {
		var out []string
		for _, s := range in {
			out = append(out, s.Release)
		}

		return strings.Join(out, ",")
	}

	mk := func(release, keep, marker string) devel.ReleaseSecret {
		s := secret(keep, marker)
		s.Release = release

		return s
	}

	got := devel.PlanHold([]devel.ReleaseSecret{
		mk("absent", "", ""),
		mk("ours", "20261208T120000Z", "20261208T120000Z"),         // renewed, shorter or not
		mk("longer", "20261215T000000Z", ""),                       // a person's checkout: stays
		mk("longer-stale", "20261215T000000Z", "20261208T120000Z"), // overwritten after us: stays
		mk("equal", "20261209T020000Z", ""),                        // stays
		mk("shorter", "20261208T130000Z", ""),                      // extended, becomes ours
		mk("expired", "20250101T000000Z", ""),                      // protects nothing: replaced
		mk("garbage", "soon", ""),                                  // gemaal holds on it: untouched
	}, until)

	if want := "absent,ours,shorter,expired"; names(got) != want {
		t.Errorf("writes %s, want %s", names(got), want)
	}
}

// The value gemaal reads: its own layout, UTC, no colon (a label cannot hold
// one); and the three label names it reads and writes (gemaal's
// pkg/harness/sleep_hold.go), which this tooling must spell the same.
func TestKeepUntilIsInGemaalsLayout(t *testing.T) {
	at := time.Date(2026, 12, 15, 14, 30, 5, 0, time.FixedZone("x", 2*3600))

	if got := devel.KeepUntilValue(at); got != "20261215T123005Z" {
		t.Errorf("%q", got)
	}

	for got, want := range map[string]string{
		devel.LabelKeepUntil:     "gemaal.io/keep-until",
		devel.LabelSleepHold:     "gemaal.io/sleep-hold",
		devel.LabelSleepHoldPrev: "gemaal.io/sleep-hold-prev",
	} {
		if got != want {
			t.Errorf("the label is %q, want %q", got, want)
		}
	}
}

// gemaal reads the ledger from the NEWEST revision of each release. The input
// is `kubectl get secrets --show-labels --no-headers`: no release payload.
func TestTheHoldGoesOnTheNewestRevisionOfEachRelease(t *testing.T) {
	table := `sh.helm.release.v1.us-emp-j.v1      helm.sh/release.v1   1   3d   modifiedAt=1,name=us-emp-j,owner=helm,status=superseded,version=1
sh.helm.release.v1.us-emp-j.v2      helm.sh/release.v1   1   2d   gemaal.io/keep-until=20261215T123005Z,modifiedAt=2,name=us-emp-j,owner=helm,status=superseded,version=2
sh.helm.release.v1.us-emp-j.v10     helm.sh/release.v1   1   1d   gemaal.io/execution-id=emp-j,name=us-emp-j,owner=helm,status=deployed,version=10
sh.helm.release.v1.us-emp-j-db.v1   helm.sh/release.v1   1   3d   gemaal.io/keep-until=20261215T123005Z,gemaal.io/sleep-hold=20261215T123005Z,name=us-emp-j-db,owner=helm,status=deployed,version=1
sh.helm.release.v1.us-emp-j-infra.v4   helm.sh/release.v1   1   3d   gemaal.io/keep-until=20270101T000000Z,gemaal.io/sleep-hold=20261215T123005Z,name=us-emp-j-infra,owner=helm,status=deployed,version=4
sh.helm.release.v1.other.v3         helm.sh/release.v1   1   3d   name=other,owner=helm,version=3
`

	got, err := devel.NewestReleaseSecrets([]byte(table), []string{"us-emp-j", "us-emp-j-db", "us-emp-j-infra"})
	if err != nil {
		t.Fatal(err)
	}

	var names []string
	for _, s := range got {
		names = append(names, fmt.Sprintf("%s/%s/%s/%v", s.Name, s.KeepUntil, s.SleepHold, s.OurHold()))
	}

	// The db release's hold is ours (marker equals keep-until); the infra
	// release's keep-until was overwritten after our marker (a person's, or the
	// engine's): not ours, with a stale marker.
	if want := "sh.helm.release.v1.us-emp-j.v10///false sh.helm.release.v1.us-emp-j-db.v1/20261215T123005Z/20261215T123005Z/true sh.helm.release.v1.us-emp-j-infra.v4/20270101T000000Z/20261215T123005Z/false"; strings.Join(names, " ") != want {
		t.Errorf("got %q, want %q", strings.Join(names, " "), want)
	}

	if _, err := devel.NewestReleaseSecrets([]byte("garbage"), nil); err == nil {
		t.Error("a row that is not a table row was accepted")
	}

	if got, err := devel.NewestReleaseSecrets(nil, []string{"x"}); err != nil || len(got) != 0 {
		t.Errorf("no Secrets: %v %v", got, err)
	}
}

func TestTheHoldsComeFromTheEnvironment(t *testing.T) {
	env := map[string]string{"GITHUB_RUN_ID": "5"}

	c, err := devel.FromEnvIn(t.Context(), envOf(env), noCluster, false)
	if err != nil || c.SleepHold != devel.DefaultSleepHold || c.WakeHold != devel.DefaultWakeHold || !c.CI {
		t.Errorf("%+v %v", c, err)
	}

	if devel.DefaultSleepHold != 7*24*time.Hour {
		t.Errorf("the interim sleep hold is %s, want 7d", devel.DefaultSleepHold)
	}

	env["E2E_SLEEP_HOLD"], env["E2E_WAKE_HOLD"] = "3d", "2h"

	if c, err = devel.FromEnvIn(t.Context(), envOf(env), noCluster, false); err != nil || c.SleepHold != 72*time.Hour || c.WakeHold != 2*time.Hour {
		t.Errorf("%+v %v", c, err)
	}

	// gemaal's Hold.Max: nothing longer is written. 7d itself is fine.
	env["E2E_SLEEP_HOLD"] = "7d"
	if c, err = devel.FromEnvIn(t.Context(), envOf(env), noCluster, false); err != nil || c.SleepHold != devel.MaxHold {
		t.Errorf("%+v %v", c, err)
	}

	for _, over := range []string{"8d", "169h", "30d"} {
		env["E2E_SLEEP_HOLD"] = over

		if _, err := devel.FromEnvIn(t.Context(), envOf(env), noCluster, false); err == nil || !strings.Contains(err.Error(), "Hold.Max") || !strings.Contains(err.Error(), "E2E_SLEEP_HOLD") {
			t.Errorf("%s: %v", over, err)
		}
	}

	env["E2E_SLEEP_HOLD"], env["E2E_WAKE_HOLD"] = "3d", "8d"
	if _, err := devel.FromEnvIn(t.Context(), envOf(env), noCluster, false); err == nil || !strings.Contains(err.Error(), "E2E_WAKE_HOLD") {
		t.Errorf("the wake hold is capped too: %v", err)
	}

	env["E2E_WAKE_HOLD"] = "2h"
	env["E2E_SLEEP_HOLD"] = "forever"

	if _, err := devel.FromEnvIn(t.Context(), envOf(env), noCluster, false); err == nil || !strings.Contains(err.Error(), "E2E_SLEEP_HOLD") {
		t.Errorf("%v", err)
	}
}

// helm 4 has no --all on `list` (it exits 1 with "unknown flag") and lists
// every release state without it; helm 3's flag must not come back.
func TestListArgsHaveNoAllFlag(t *testing.T) {
	args := devel.ListArgs("lane-ns")

	for _, a := range args {
		if a == "--all" || a == "-a" || strings.HasPrefix(a, "--all=") {
			t.Fatalf("helm list argv %q has %q, a flag helm 4 does not have", args, a)
		}
	}

	if want := []string{"list", "--namespace", "lane-ns", "--output", "json"}; !slices.Equal(args, want) {
		t.Errorf("helm list argv = %q, want %q", args, want)
	}
}
