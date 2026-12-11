package devel_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/truvity/url-shortener/e2e/devel"
)

// The names are pinned: an installed lane is found by them, by gemaal's
// ledger and by every person who reads a `kubectl get`, so a change here is a
// migration, not a refactor.
func TestNamesAreCarvedInStone(t *testing.T) {
	for _, tc := range []struct {
		lane string
		want devel.Names
	}{
		{
			lane: "ci-48048265300",
			want: devel.Names{
				Component: "us", Lane: "ci-48048265300",
				Release:     "us-ci-48048265300",
				Infra:       "us-ci-48048265300-infra",
				DB:          "us-ci-48048265300-db",
				AtoomDB:     "us-ci-48048265300-atoom-db",
				Cluster:     "us-ci-48048265300-infra-pg",
				Database:    "us_ci_48048265300",
				HostLabel:   "us-ci-48048265300",
				ExecutionID: "ci-48048265300",
				GrantsJob:   "us-ci-48048265300-infra-pg-us-ci-48048265300-grants",

				AtoomDatabase:  "atoom_ci_48048265300",
				AtoomGrantsJob: "us-ci-48048265300-infra-pg-atoom-ci-48048265300-grants",
			},
		},
		{
			lane: "emp-jsmit",
			want: devel.Names{
				Component: "us", Lane: "emp-jsmit",
				Release:     "us-emp-jsmit",
				Infra:       "us-emp-jsmit-infra",
				DB:          "us-emp-jsmit-db",
				AtoomDB:     "us-emp-jsmit-atoom-db",
				Cluster:     "us-emp-jsmit-infra-pg",
				Database:    "us_emp_jsmit",
				HostLabel:   "us-emp-jsmit",
				ExecutionID: "emp-jsmit",
				GrantsJob:   "us-emp-jsmit-infra-pg-us-emp-jsmit-grants",

				AtoomDatabase:  "atoom_emp_jsmit",
				AtoomGrantsJob: "us-emp-jsmit-infra-pg-atoom-emp-jsmit-grants",
			},
		},
	} {
		got, err := devel.NewNames(devel.Component, tc.lane)
		if err != nil {
			t.Fatalf("%s: %v", tc.lane, err)
		}

		if got != tc.want {
			t.Errorf("%s:\n got %+v\nwant %+v", tc.lane, got, tc.want)
		}
	}
}

func TestTheLedgerNamesTheLane(t *testing.T) {
	n, err := devel.NewNames(devel.Component, "ci-48048265300")
	if err != nil {
		t.Fatal(err)
	}

	if got := strings.Join(n.Ledger(""), ","); got != "gemaal.io/execution-id=ci-48048265300" {
		t.Errorf("ledger %q", got)
	}

	if got := strings.Join(n.Ledger("24h"), ","); got != "gemaal.io/execution-id=ci-48048265300,gemaal.io/ttl=24h" {
		t.Errorf("ledger with a ttl %q", got)
	}
}

// All four releases are stamped, and the stamp is helm's own --labels (on the
// release Secret), which is what gemaal reads back.
func TestEveryReleaseIsStampedWithTheLedger(t *testing.T) {
	c := config()
	c.TTL = "12h"

	for _, args := range [][]string{
		devel.HelmArgs(c, c.InfraRelease(), "infra.tgz", "", c.InfraSet()),
		devel.HelmArgs(c, c.DBRelease(), devel.CNPGDatabaseChart, devel.CNPGDatabaseVersion, c.DBSet()),
		devel.HelmArgs(c, c.AtoomDBRelease(), devel.CNPGDatabaseChart, devel.CNPGDatabaseVersion, c.AtoomDBSet()),
		devel.HelmArgs(c, c.Release, "app.tgz", "", c.AppSet()),
	} {
		joined := " " + strings.Join(args, " ") + " "
		if !strings.Contains(joined, " --labels gemaal.io/execution-id=ci-42,gemaal.io/ttl=12h ") {
			t.Errorf("helm %s is not stamped with the ledger: %v", args[2], args[:6])
		}

		if args[0] != "upgrade" || args[1] != "--install" {
			t.Errorf("not an idempotent upgrade --install: %v", args[:3])
		}
	}
}

// The reason the component is short. The platform's database release names a
// Job <cluster>-<component>-<lane>-grants, whose pods carry it as a label:
// over 63 bytes and the install fails. With the product's full name as the
// component the CI lane overruns it; with the short token the lane of any
// run id fits, and what does not fit is refused instead of cut. The counters'
// database release has a grants Job of its own, three bytes longer (its
// component is atoom), and it is the one that bounds the lane.
func TestTheGrantsJobFitsAKubernetesLabel(t *testing.T) {
	if _, err := devel.NewNames("url-shortener", "ci-48048265300"); err == nil || !strings.Contains(err.Error(), "grants Job") {
		t.Fatalf("the product's full name as the component was accepted for a CI lane: %v", err)
	}

	for _, lane := range []string{
		"ci-48048265300",
		"ci-" + strings.Repeat("9", 12), // a run id one digit longer than today's
		"emp-" + strings.Repeat("s", 14),
	} {
		n, err := devel.NewNames(devel.Component, lane)
		if err != nil {
			t.Fatalf("%s: %v", lane, err)
		}

		for _, job := range []string{n.GrantsJob, n.AtoomGrantsJob} {
			if len(job) > 63 {
				t.Errorf("%s: grants Job %q is %d bytes", lane, job, len(job))
			}
		}

		for what, v := range map[string]string{
			"release":     n.Release,
			"infra":       n.Infra,
			"db":          n.DB,
			"atoom db":    n.AtoomDB,
			"cluster":     n.Cluster,
			"owner":       n.Database + "_owner",
			"atoom owner": n.AtoomDatabase + "_owner",
			"hostname":    n.HostLabel,
			"ledger":      n.ExecutionID,
		} {
			if len(v) > 63 {
				t.Errorf("%s: %s %q is %d bytes", lane, what, v, len(v))
			}
		}

		if len(n.Release) > 40 || len(n.Infra) > 53 || len(n.DB) > 53 || len(n.AtoomDB) > 53 {
			t.Errorf("%s: over the release bounds (installName 40, Helm 53): %q %q %q", lane, n.Release, n.Infra, n.DB)
		}
	}

	if _, err := devel.NewNames(devel.Component, "emp-"+strings.Repeat("s", 15)); err == nil || !strings.Contains(err.Error(), "grants Job") {
		t.Errorf("a lane whose counters' grants Job is over 63 bytes was accepted: %v", err)
	}
}

func TestANameIsRefusedNeverCut(t *testing.T) {
	for _, lane := range []string{"", "Emp-Jane", "1abc", "emp-", "emp_jane", "emp-jane.doe"} {
		if _, err := devel.NewNames(devel.Component, lane); err == nil {
			t.Errorf("lane %q was accepted", lane)
		}
	}
}

// A lane ending in -db or -infra has an application release equal to the
// database or infrastructure release of the lane without the suffix.
func TestALaneThatCollidesWithACompanionReleaseIsRefused(t *testing.T) {
	short, err := devel.NewNames(devel.Component, "emp-js")
	if err != nil {
		t.Fatal(err)
	}

	for lane, companion := range map[string]string{"emp-js-db": short.DB, "emp-js-infra": short.Infra} {
		if companion != devel.Component+"-"+lane {
			t.Fatalf("the premise: %q's companion is %q", lane, companion)
		}

		if _, err := devel.NewNames(devel.Component, lane); err == nil {
			t.Errorf("lane %q was accepted: its application release is %q, another lane's companion", lane, companion)
		}
	}

	// The counters' database release of emp-js is us-emp-js-atoom-db, which is
	// the database release of the lane emp-js-atoom.
	if short.AtoomDB != devel.Component+"-emp-js-atoom-db" {
		t.Fatalf("the premise: the counters' database release is %q", short.AtoomDB)
	}

	if _, err := devel.NewNames(devel.Component, "emp-js-atoom"); err == nil {
		t.Error("lane emp-js-atoom was accepted: its database release is another lane's counters' database release")
	}

	for _, lane := range []string{"ci-1-db", "ci-1-infra", "emp-x-emp-y", "emp-x-ci-5", "emp-ci", "ci-1-emp-2"} {
		if _, err := devel.NewNames(devel.Component, lane); err == nil {
			t.Errorf("lane %q was accepted", lane)
		}
	}

	for _, lane := range []string{"ci-48048265300", "emp-jsmit", "emp-js", "emp-dbx", "emp-infrastructure", "emp-ci2"} {
		if _, err := devel.NewNames(devel.Component, lane); err != nil {
			t.Errorf("lane %q was refused: %v", lane, err)
		}
	}
}

func whoami(groups ...string) func(context.Context) ([]byte, error) {
	quoted := make([]string, len(groups))
	for i, g := range groups {
		quoted[i] = `"` + g + `"`
	}

	doc := `{"status":{"userInfo":{"username":"j.smith@example.test","groups":[` + strings.Join(quoted, ",") + `]}}}`

	return func(context.Context) ([]byte, error) { return []byte(doc), nil }
}

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

var noCluster = func(context.Context) ([]byte, error) { return nil, errors.New("the cluster must not be asked") }

func TestALaneInCI(t *testing.T) {
	// A re-run has a new attempt and the same lane: no attempt in the name.
	for _, attempt := range []string{"", "1", "2"} {
		lane, err := devel.ResolveLane(t.Context(), envOf(map[string]string{"GITHUB_RUN_ID": "48048265300", "GITHUB_RUN_ATTEMPT": attempt}), noCluster)
		if err != nil {
			t.Fatal(err)
		}

		if lane.Name != "ci-48048265300" || lane.Namespace != devel.DefaultNamespace {
			t.Errorf("attempt %q: %+v", attempt, lane)
		}
	}

	// The shared per-installation namespace is configuration only.
	lane, err := devel.ResolveLane(t.Context(), envOf(map[string]string{"GITHUB_RUN_ID": "7", "E2E_NAMESPACE": "shared-test"}), noCluster)
	if err != nil || lane.Name != "ci-7" || lane.Namespace != "shared-test" {
		t.Errorf("%+v %v", lane, err)
	}

	if _, err := devel.ResolveLane(t.Context(), envOf(map[string]string{"GITHUB_RUN_ID": "7; rm"}), noCluster); err == nil {
		t.Error("a run id that is not a number was accepted")
	}
}

func TestALaneForAPerson(t *testing.T) {
	lane, err := devel.ResolveLane(t.Context(), envOf(nil), whoami("system:authenticated", "network:devel", "emp:jsmit"))
	if err != nil || lane.Name != "emp-jsmit" || lane.Namespace != "emp-jsmit" {
		t.Errorf("%+v %v", lane, err)
	}

	// The namespace is configuration; the lane still follows the person.
	lane, err = devel.ResolveLane(t.Context(), envOf(map[string]string{"E2E_NAMESPACE": "shared-test"}), whoami("emp:jsmit"))
	if err != nil || lane.Name != "emp-jsmit" || lane.Namespace != "shared-test" {
		t.Errorf("%+v %v", lane, err)
	}

	// A lane override keeps the person's own namespace.
	lane, err = devel.ResolveLane(t.Context(), envOf(map[string]string{"E2E_LANE": "emp-jsmit-b"}), whoami("emp:jsmit"))
	if err != nil || lane.Name != "emp-jsmit-b" || lane.Namespace != "emp-jsmit" {
		t.Errorf("%+v %v", lane, err)
	}

	// Both overrides: nothing to ask the cluster.
	lane, err = devel.ResolveLane(t.Context(), envOf(map[string]string{"E2E_LANE": "emp-x", "E2E_NAMESPACE": "ns-x"}), noCluster)
	if err != nil || lane.Name != "emp-x" || lane.Namespace != "ns-x" {
		t.Errorf("%+v %v", lane, err)
	}
}

func TestTheSlugComesFromExactlyOneEmpGroup(t *testing.T) {
	for name, tc := range map[string]struct {
		groups  []string
		want    string
		wantErr string
	}{
		"one":      {groups: []string{"system:authenticated", "emp:jsmit"}, want: "jsmit"},
		"mixed":    {groups: []string{"emp:JSmit"}, want: "jsmit"},
		"none":     {groups: []string{"system:authenticated"}, wantErr: "no emp:{slug} group"},
		"empty":    {groups: []string{"emp:"}, wantErr: "no emp:{slug} group"},
		"two":      {groups: []string{"emp:a", "emp:b"}, wantErr: "ambiguous"},
		"not a id": {groups: []string{"emp:j smith"}, wantErr: "not a usable name"},
	} {
		out, _ := whoami(tc.groups...)(t.Context())

		got, err := devel.SlugFromWhoami(out)

		switch {
		case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
			t.Errorf("%s: err %v, want %q", name, err, tc.wantErr)
		case tc.wantErr == "" && (err != nil || got != tc.want):
			t.Errorf("%s: %q %v, want %q", name, got, err, tc.want)
		}
	}

	if _, err := devel.SlugFromWhoami([]byte("not json")); err == nil {
		t.Error("garbage was accepted")
	}
}

func TestAPersonWithoutASessionIsToldWhatToDo(t *testing.T) {
	_, err := devel.ResolveLane(t.Context(), envOf(nil), func(context.Context) ([]byte, error) { return nil, errors.New("boom") })
	if err == nil || !strings.Contains(err.Error(), "sluisctl login") {
		t.Errorf("%v", err)
	}
}
