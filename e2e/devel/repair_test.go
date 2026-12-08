package devel_test

import (
	"errors"
	"fmt"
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

func rows(n devel.Names, app, db, infra string) []devel.Listed {
	var out []devel.Listed

	for name, st := range map[string]string{n.Release: app, n.DB: db, n.Infra: infra} {
		if st != "" {
			out = append(out, devel.Listed{Name: name, Status: st})
		}
	}

	return out
}

func TestACILaneWithAStuckReleaseIsRemovedWhole(t *testing.T) {
	n := lane(t, "ci-48048265300")

	// The cancelled attempt: infra deployed, db deployed, app mid-upgrade.
	plan := devel.PlanRepair(rows(n, "pending-upgrade", "deployed", "deployed"), n, true)
	if got, want := fmt.Sprint(plan.Uninstall), fmt.Sprint([]string{n.Release, n.DB, n.Infra}); got != want || len(plan.Refuse) != 0 {
		t.Errorf("got %+v, want uninstall %s", plan, want)
	}

	// Cancelled in the first install, so only infra exists, pending.
	plan = devel.PlanRepair(rows(n, "", "", "pending-install"), n, true)
	if fmt.Sprint(plan.Uninstall) != fmt.Sprint([]string{n.Infra}) {
		t.Errorf("%+v", plan)
	}

	// Another lane's stuck release is not this lane's business.
	other := lane(t, "ci-1")
	if plan := devel.PlanRepair(rows(other, "pending-install", "", ""), n, true); len(plan.Uninstall) != 0 || len(plan.Refuse) != 0 {
		t.Errorf("another lane's release was planned: %+v", plan)
	}
}

func TestAHealthyOrFailedLaneNeedsNoRepair(t *testing.T) {
	n := lane(t, "ci-5")

	for _, app := range []string{"deployed", "failed"} {
		if plan := devel.PlanRepair(rows(n, app, "deployed", "deployed"), n, true); len(plan.Uninstall) != 0 || len(plan.Refuse) != 0 {
			t.Errorf("app %s: %+v", app, plan)
		}
	}

	if plan := devel.PlanRepair(nil, n, false); len(plan.Uninstall) != 0 {
		t.Errorf("an empty lane: %+v", plan)
	}
}

// A person's database and Cluster are not thrown away to unblock an upgrade.
func TestAPersonsDataIsNotDroppedToRepairARelease(t *testing.T) {
	n := lane(t, "emp-jsmit")

	plan := devel.PlanRepair(rows(n, "pending-upgrade", "deployed", "deployed"), n, false)
	if fmt.Sprint(plan.Uninstall) != fmt.Sprint([]string{n.Release}) || len(plan.Refuse) != 0 {
		t.Errorf("a stuck application release holds no data: %+v", plan)
	}

	plan = devel.PlanRepair(rows(n, "deployed", "pending-upgrade", "deployed"), n, false)
	if len(plan.Uninstall) != 0 || len(plan.Refuse) != 1 || !strings.Contains(plan.Refuse[0], n.DB+" is pending-upgrade") {
		t.Errorf("the database release would be uninstalled, and the database dropped: %+v", plan)
	}

	plan = devel.PlanRepair(rows(n, "pending-upgrade", "deployed", "pending-rollback"), n, false)
	if fmt.Sprint(plan.Uninstall) != fmt.Sprint([]string{n.Release}) || len(plan.Refuse) != 1 {
		t.Errorf("the Cluster's release was not refused: %+v", plan)
	}

	// A removal that somebody started is finished.
	plan = devel.PlanRepair(rows(n, "deployed", "uninstalling", "deployed"), n, false)
	if fmt.Sprint(plan.Uninstall) != fmt.Sprint([]string{n.DB}) || len(plan.Refuse) != 0 {
		t.Errorf("%+v", plan)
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
	if args := strings.Join(devel.HelmArgs(c, c.Release, "app.tgz", "", nil), " "); !strings.Contains(args, "--force-conflicts") || !strings.Contains(args, "upgrade --install") {
		t.Errorf("%s", args)
	}
}

func TestParseHold(t *testing.T) {
	for in, want := range map[string]time.Duration{"7d": 7 * 24 * time.Hour, "1d": 24 * time.Hour, "36h": 36 * time.Hour, " 90m ": 90 * time.Minute} {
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

// The value gemaal reads: its own layout, UTC, no colon (a label cannot hold one).
func TestKeepUntilIsInGemaalsLayout(t *testing.T) {
	at := time.Date(2026, 12, 15, 14, 30, 5, 0, time.FixedZone("x", 2*3600))

	if got := devel.KeepUntilValue(at); got != "20261215T123005Z" {
		t.Errorf("%q", got)
	}

	if devel.LabelKeepUntil != "gemaal.io/keep-until" {
		t.Errorf("the label is %q", devel.LabelKeepUntil)
	}
}

// gemaal reads the ledger from the NEWEST revision of each release.
func TestTheHoldGoesOnTheNewestRevisionOfEachRelease(t *testing.T) {
	doc := `{"items":[
	 {"metadata":{"name":"sh.helm.release.v1.us-emp-j.v1","labels":{"owner":"helm","name":"us-emp-j","version":"1"}}},
	 {"metadata":{"name":"sh.helm.release.v1.us-emp-j.v2","labels":{"owner":"helm","name":"us-emp-j","version":"2","gemaal.io/keep-until":"20261215T123005Z"}}},
	 {"metadata":{"name":"sh.helm.release.v1.us-emp-j.v10","labels":{"owner":"helm","name":"us-emp-j","version":"10"}}},
	 {"metadata":{"name":"sh.helm.release.v1.us-emp-j-db.v1","labels":{"owner":"helm","name":"us-emp-j-db","version":"1"}}},
	 {"metadata":{"name":"sh.helm.release.v1.other.v3","labels":{"owner":"helm","name":"other","version":"3"}}}
	]}`

	got, err := devel.NewestReleaseSecrets([]byte(doc), []string{"us-emp-j", "us-emp-j-db", "us-emp-j-infra"})
	if err != nil {
		t.Fatal(err)
	}

	var names []string
	for _, s := range got {
		names = append(names, s.Name+"/"+s.KeepUntil)
	}

	if want := "sh.helm.release.v1.us-emp-j.v10/ sh.helm.release.v1.us-emp-j-db.v1/"; strings.Join(names, " ") != want {
		t.Errorf("got %q, want %q", strings.Join(names, " "), want)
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

	env["E2E_SLEEP_HOLD"] = "forever"

	if _, err := devel.FromEnvIn(t.Context(), envOf(env), noCluster, false); err == nil || !strings.Contains(err.Error(), "E2E_SLEEP_HOLD") {
		t.Errorf("%v", err)
	}
}
