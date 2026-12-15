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
		own  bool
		want devel.Names
	}{
		{
			lane: "ci-48048265",
			want: devel.Names{
				Component: "us", Lane: "ci-48048265",
				Release:     "us-ci-48048265",
				Infra:       "us-ci-48048265-infra",
				DB:          "us-ci-48048265-db",
				AtoomDB:     "url-shortener-atom-ci-48048265-db",
				Cluster:     "test-pg",
				Database:    "us_ci_48048265",
				HostLabel:   "ci-48048265",
				ExecutionID: "ci-48048265",
				GrantsJob:   "test-pg-us-ci-48048265-grants",

				AtoomDatabase:  "url_shortener_atom_ci_48048265",
				AtoomGrantsJob: "test-pg-url-shortener-atom-ci-48048265-grants",
			},
		},
		{
			lane: "emp-jsmit",
			want: devel.Names{
				Component: "us", Lane: "emp-jsmit",
				Release:     "us-emp-jsmit",
				Infra:       "us-emp-jsmit-infra",
				DB:          "us-emp-jsmit-db",
				AtoomDB:     "url-shortener-atom-emp-jsmit-db",
				Cluster:     "test-pg",
				Database:    "us_emp_jsmit",
				HostLabel:   "emp-jsmit",
				ExecutionID: "emp-jsmit",
				GrantsJob:   "test-pg-us-emp-jsmit-grants",

				AtoomDatabase:  "url_shortener_atom_emp_jsmit",
				AtoomGrantsJob: "test-pg-url-shortener-atom-emp-jsmit-grants",
			},
		},
		{
			lane: "ci-48048265",
			own:  true,
			want: devel.Names{
				Component: "us", Lane: "ci-48048265", OwnCluster: true,
				Release:     "us-ci-48048265",
				Infra:       "us-ci-48048265-infra",
				DB:          "us-ci-48048265-db",
				AtoomDB:     "url-shortener-atom-ci-48048265-db",
				Cluster:     "us-ci-48048265-infra-pg",
				Database:    "us_ci_48048265",
				HostLabel:   "us-ci-48048265",
				ExecutionID: "ci-48048265",
				GrantsJob:   "us-ci-48048265-infra-pg-us-ci-48048265-grants",

				AtoomDatabase:  "url_shortener_atom_ci_48048265",
				AtoomGrantsJob: "us-ci-48048265-infra-pg-url-shortener-atom-ci-48048265-grants",
			},
		},
		{
			lane: "emp-jsmit",
			own:  true,
			want: devel.Names{
				Component: "us", Lane: "emp-jsmit", OwnCluster: true,
				Release:     "us-emp-jsmit",
				Infra:       "us-emp-jsmit-infra",
				DB:          "us-emp-jsmit-db",
				AtoomDB:     "url-shortener-atom-emp-jsmit-db",
				Cluster:     "us-emp-jsmit-infra-pg",
				Database:    "us_emp_jsmit",
				HostLabel:   "us-emp-jsmit",
				ExecutionID: "emp-jsmit",
				GrantsJob:   "us-emp-jsmit-infra-pg-us-emp-jsmit-grants",

				AtoomDatabase:  "url_shortener_atom_emp_jsmit",
				AtoomGrantsJob: "us-emp-jsmit-infra-pg-url-shortener-atom-emp-jsmit-grants",
			},
		},
	} {
		derive := devel.NewNames
		if tc.own {
			derive = devel.NewOwnClusterNames
		}

		got, err := derive(devel.Component, tc.lane)
		if err != nil {
			t.Fatalf("%s: %v", tc.lane, err)
		}

		if got != tc.want {
			t.Errorf("%s (own cluster %v):\n got %+v\nwant %+v", tc.lane, tc.own, got, tc.want)
		}
	}
}

func TestTheLedgerNamesTheLane(t *testing.T) {
	n, err := devel.NewNames(devel.Component, "ci-48048265")
	if err != nil {
		t.Fatal(err)
	}

	if got := strings.Join(n.Ledger(""), ","); got != "gemaal.io/execution-id=ci-48048265" {
		t.Errorf("ledger %q", got)
	}

	if got := strings.Join(n.Ledger("24h"), ","); got != "gemaal.io/execution-id=ci-48048265,gemaal.io/ttl=24h" {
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

// The reason the application's component is short. The platform's database
// release names a Job <cluster>-<component>-<lane>-grants, whose pods carry it
// as a label: over 63 bytes and the install fails. With the product's full
// name as the component the lane overruns it; with the short token it fits,
// and what does not fit is refused instead of cut. The counters' database
// release has a grants Job of its own (its component is url-shortener-atom,
// 18 bytes), and in the lane's own Cluster (E2E_OWN_CLUSTER) it is the one that
// bounds the lane: 2l+39 bytes, so a lane is 12 bytes at most there. The shared
// test Cluster's name is short; its budget is the next test.
func TestTheGrantsJobFitsAKubernetesLabelInAnOwnCluster(t *testing.T) {
	if _, err := devel.NewOwnClusterNames("url-shortener", "ci-4804826"); err == nil || !strings.Contains(err.Error(), "grants Job") {
		t.Fatalf("the product's full name as the component was accepted for a lane: %v", err)
	}

	const longest = 12

	for _, lane := range []string{"ci-48048265", "ci-" + strings.Repeat("9", longest-3), "emp-" + strings.Repeat("s", longest-4)} {
		n, err := devel.NewOwnClusterNames(devel.Component, lane)
		if err != nil {
			t.Fatalf("%s: %v", lane, err)
		}

		for _, job := range []string{n.GrantsJob, n.AtoomGrantsJob} {
			if len(job) > 63 {
				t.Errorf("%s: grants Job %q is %d bytes", lane, job, len(job))
			}
		}

		if len(n.AtoomGrantsJob) != 2*len(lane)+39 {
			t.Errorf("%s: the counters' grants Job is %d bytes, the budget says 2l+39 = %d", lane, len(n.AtoomGrantsJob), 2*len(lane)+39)
		}
	}

	if _, err := devel.NewOwnClusterNames(devel.Component, "emp-"+strings.Repeat("s", longest-3)); err == nil || !strings.Contains(err.Error(), "counters' database grants Job") {
		t.Errorf("a lane whose counters' grants Job is over 63 bytes was accepted: %v", err)
	}
}

// The failure the own-Cluster shape had on a CI run: the counters' grants Job,
// <cluster>-url-shortener-atom-<lane>-grants, was 67 characters for an 11-digit
// run id. On the shared test Cluster the Cluster's name is short, so the longest
// CI lane (ci- and 12 digits) and the longest employee lane stay within the
// 63-character bound with the run ids CI really has; in a Cluster of the lane's
// own a run id of 10 digits or more is refused up front, with the bound named.
func TestTheGrantsJobsStayWithin63ForTheLongestSharedLanes(t *testing.T) {
	for _, lane := range []string{
		"ci-49553949861",                 // a real run id, 11 digits
		"ci-" + strings.Repeat("9", 12),  // the longest CI lane of the grammar
		"emp-" + strings.Repeat("s", 12), // the longest employee lane
	} {
		n, err := devel.NewNames(devel.Component, lane)
		if err != nil {
			t.Fatalf("%s: %v", lane, err)
		}

		for what, job := range map[string]string{"grants Job": n.GrantsJob, "counters' grants Job": n.AtoomGrantsJob} {
			if len(job) > 63 {
				t.Errorf("%s: %s %q is %d characters, over the 63-character bound", lane, what, job, len(job))
			}
		}
	}

	// The same CI run id in a Cluster of the lane's own: 67 characters, refused.
	_, err := devel.NewOwnClusterNames(devel.Component, "ci-49548807193")
	if err == nil || !strings.Contains(err.Error(), "is 67 characters, over the 63-character bound") {
		t.Errorf("an 11-digit CI run id in an own Cluster: %v", err)
	}
}

// The names of a lane of gemaal's longest shapes (emp-<slug> with a 12-character
// slug, 16 characters; ci-<run id> with 12 digits, 15; and a 13-digit one, 16,
// beyond the lane grammar and kept as headroom) in the shared test
// Cluster, where the lanes live: every name derived from the lane and the
// slot is held to its Kubernetes bound. A Helm release is 53 and an
// installName 40; anything that becomes a label value is 63, the grants Job
// first. The cnpg-database chart names the Job, the Secrets, the Certificates,
// the Database and the DatabaseRoles from the slot (component and lane) and
// the Cluster, never from the release, so the counters' release name adds
// nothing to them; this holds the numbers for the token it is given. The names
// are the real ones (NewNames refuses what does not fit), and they are spelled
// out again here from the chart's grammar, so a change of either shows.
func TestTheLongestLanesFitEveryDerivedNameInTheSharedCluster(t *testing.T) {
	const cluster = devel.SharedClusterName

	for _, lane := range []string{
		"emp-" + strings.Repeat("s", 12), // gemaal's longest employee lane, 16
		"ci-" + strings.Repeat("9", 12),  // the longest CI lane the grammar admits, 15
		"ci-" + strings.Repeat("9", 13),  // headroom past the grammar, 16
	} {
		if len(lane) < 15 || len(lane) > 16 {
			t.Fatalf("%s is %d characters, the test is about 15 and 16", lane, len(lane))
		}

		n, err := devel.NewNames(devel.Component, lane)
		if err != nil {
			t.Fatalf("%s: %v", lane, err)
		}

		c := devel.Config{Names: n, Namespace: devel.SharedNamespace}
		stem := func(component string) string { return cluster + "-" + component + "-" + lane }

		for what, v := range map[string]struct {
			name string
			max  int
		}{
			// Helm releases: 53; installName: 40.
			"installName":                    {n.Release, 40},
			"application release":            {n.Release, 53},
			"infrastructure release":         {n.Infra, 53},
			"application's database release": {n.DB, 53},
			"counters' database release":     {n.AtoomDB, 53},
			// Everything in test-pg: 63.
			"grants Job":                    {stem(devel.Component) + "-grants", 63},
			"counters' grants Job":          {stem(devel.AtoomComponent) + "-grants", 63},
			"Database object":               {stem(devel.Component), 63},
			"counters' Database object":     {stem(devel.AtoomComponent), 63},
			"database":                      {n.Database, 63},
			"owner role":                    {n.Database + "_owner", 63},
			"app role":                      {n.Database + "_app", 63},
			"counters' database":            {n.AtoomDatabase, 63},
			"counters' owner role":          {n.AtoomDatabase + "_owner", 63},
			"counters' app role":            {n.AtoomDatabase + "_app", 63},
			"owner Secret and DatabaseRole": {c.RoleSecret("owner"), 63},
			"app Secret and DatabaseRole":   {c.RoleSecret("app"), 63},
			"counters' owner Secret":        {c.AtoomRoleSecret("owner"), 63},
			"counters' app Secret":          {c.AtoomRoleSecret("app"), 63},
			"public host label":             {n.HostLabel, 63},
			"ledger execution id":           {lane, 63},
		} {
			if len(v.name) > v.max {
				t.Errorf("%s: %s %q is %d bytes, over %d", lane, what, v.name, len(v.name), v.max)
			}
		}

		// The chart's grammar, as the application is told it.
		if want := stem(devel.Component) + "-grants"; n.GrantsJob != want {
			t.Errorf("%s: grants Job %q, want %q", lane, n.GrantsJob, want)
		}

		if want := stem(devel.AtoomComponent) + "-grants"; n.AtoomGrantsJob != want {
			t.Errorf("%s: counters' grants Job %q, want %q", lane, n.AtoomGrantsJob, want)
		}

		// The counters' grants Job is the longest name: l+34 bytes.
		if len(n.AtoomGrantsJob) != len(lane)+34 {
			t.Errorf("%s: the counters' grants Job is %d bytes, the budget says l+34 = %d", lane, len(n.AtoomGrantsJob), len(lane)+34)
		}

		// The counters' release is the counters' slot in the one grammar of a
		// lane's database releases, <slot>-<lane>-db.
		if want := devel.AtoomComponent + "-" + lane + "-db"; n.AtoomDB != want {
			t.Errorf("%s: counters' database release %q, want %q", lane, n.AtoomDB, want)
		}
	}

	// The room that is left, and where it ends: the counters' grants Job is
	// l+34, so 29 bytes of lane fit and 30 do not.
	if _, err := devel.NewNames(devel.Component, "emp-"+strings.Repeat("s", 25)); err != nil {
		t.Errorf("a 29-character lane was refused: %v", err)
	}

	if _, err := devel.NewNames(devel.Component, "emp-"+strings.Repeat("s", 26)); err == nil || !strings.Contains(err.Error(), "counters' database grants Job") {
		t.Errorf("a 30-character lane was accepted: %v", err)
	}
}

// The counters' database release and the lane it belongs to are one grammar,
// both ways: the sweep reads a release row back to its lane with it.
func TestTheCountersReleaseReadsBackToItsLane(t *testing.T) {
	for _, lane := range []string{"ci-1", "ci-48048265", "emp-jsmit", "emp-js-atom"} {
		n, err := devel.NewNames(devel.Component, lane)
		if err != nil {
			t.Fatal(err)
		}

		if got := devel.LaneOf(n.AtoomDB); got != n.Release {
			t.Errorf("%s: %s reads back to %q, want %q", lane, n.AtoomDB, got, n.Release)
		}

		if got := devel.CountersDBRelease(n.Release); got != n.AtoomDB {
			t.Errorf("%s: CountersDBRelease(%q) = %q, want %q", lane, n.Release, got, n.AtoomDB)
		}
	}
}

// A lane installs the counters' database as its own release. The infra
// chart's cnpg-database-atom subchart renders the same database for the
// platform's installs and is never turned on in a lane, or the lane would own
// the database twice.
func TestALaneNeverEnablesTheInfraChartsCountersDatabase(t *testing.T) {
	c := config()

	for _, set := range [][]string{c.InfraSet(), c.AppSet(), c.AtoomDBSet(), c.DBSet()} {
		for _, kv := range set {
			if strings.HasPrefix(kv, "databases.") || strings.HasPrefix(kv, "cnpg-database-atom.") {
				t.Errorf("a lane value %q reaches the infra chart's counters' database", kv)
			}
		}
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

	// The counters' database release is url-shortener-atom-<lane>-db, under no
	// other lane's application, infra or database release name, so a lane
	// ending in -atom has nothing to collide with.
	if short.AtoomDB != "url-shortener-atom-emp-js-db" {
		t.Fatalf("the premise: the counters' database release is %q", short.AtoomDB)
	}

	if _, err := devel.NewNames(devel.Component, "emp-js-atom"); err != nil {
		t.Errorf("lane emp-js-atom was refused: %v", err)
	}

	for _, lane := range []string{"ci-1-db", "ci-1-infra", "emp-x-emp-y", "emp-x-ci-5", "emp-ci", "ci-1-emp-2"} {
		if _, err := devel.NewNames(devel.Component, lane); err == nil {
			t.Errorf("lane %q was accepted", lane)
		}
	}

	for _, lane := range []string{"ci-48048265", "emp-jsmit", "emp-js", "emp-dbx", "emp-infr", "emp-ci2"} {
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

	// The namespace is the shared test one; E2E_NAMESPACE overrides it.
	lane, err := devel.ResolveLane(t.Context(), envOf(map[string]string{"GITHUB_RUN_ID": "7"}), noCluster)
	if err != nil || lane.Namespace != "shared-url-shortener-internal-test" || lane.OwnCluster {
		t.Errorf("%+v %v", lane, err)
	}

	lane, err = devel.ResolveLane(t.Context(), envOf(map[string]string{"GITHUB_RUN_ID": "7", "E2E_NAMESPACE": "other-ns"}), noCluster)
	if err != nil || lane.Name != "ci-7" || lane.Namespace != "other-ns" {
		t.Errorf("%+v %v", lane, err)
	}

	// Own Cluster: this repository's former CI namespace.
	lane, err = devel.ResolveLane(t.Context(), envOf(map[string]string{"GITHUB_RUN_ID": "7", "E2E_OWN_CLUSTER": "1"}), noCluster)
	if err != nil || lane.Name != "ci-7" || lane.Namespace != devel.OwnClusterCINamespace || !lane.OwnCluster || !lane.CI {
		t.Errorf("%+v %v", lane, err)
	}

	if _, err := devel.ResolveLane(t.Context(), envOf(map[string]string{"GITHUB_RUN_ID": "7", "E2E_OWN_CLUSTER": "maybe"}), noCluster); err == nil {
		t.Error("a switch that is not a switch was accepted")
	}

	if _, err := devel.ResolveLane(t.Context(), envOf(map[string]string{"GITHUB_RUN_ID": "7; rm"}), noCluster); err == nil {
		t.Error("a run id that is not a number was accepted")
	}
}

func TestALaneForAPerson(t *testing.T) {
	// The lane follows the person; the namespace is the shared test one.
	lane, err := devel.ResolveLane(t.Context(), envOf(nil), whoami("system:authenticated", "network:devel", "emp:jsmit"))
	if err != nil || lane.Name != "emp-jsmit" || lane.Namespace != devel.SharedNamespace || lane.CI || lane.OwnCluster {
		t.Errorf("%+v %v", lane, err)
	}

	// The namespace is configuration; the lane still follows the person.
	lane, err = devel.ResolveLane(t.Context(), envOf(map[string]string{"E2E_NAMESPACE": "other-ns"}), whoami("emp:jsmit"))
	if err != nil || lane.Name != "emp-jsmit" || lane.Namespace != "other-ns" {
		t.Errorf("%+v %v", lane, err)
	}

	// A lane override keeps the shared namespace, and the cluster is not asked.
	lane, err = devel.ResolveLane(t.Context(), envOf(map[string]string{"E2E_LANE": "emp-jsmitb"}), noCluster)
	if err != nil || lane.Name != "emp-jsmitb" || lane.Namespace != devel.SharedNamespace {
		t.Errorf("%+v %v", lane, err)
	}

	// Both overrides: nothing to ask the cluster.
	lane, err = devel.ResolveLane(t.Context(), envOf(map[string]string{"E2E_LANE": "emp-xy", "E2E_NAMESPACE": "ns-x"}), noCluster)
	if err != nil || lane.Name != "emp-xy" || lane.Namespace != "ns-x" {
		t.Errorf("%+v %v", lane, err)
	}
}

// The shared test Cluster admits a lane's roles by the platform's lane grammar
// and nothing wider; a lane outside it is refused before anything is
// installed, whether it came from the person's token, the run id or E2E_LANE.
// With a Cluster of the lane's own the old, wider shapes stay.
func TestALaneOutsideTheSharedGrammarIsRefusedEarly(t *testing.T) {
	for name, tc := range map[string]struct {
		env    map[string]string
		groups []string
		ok     bool
	}{
		"employee":                     {groups: []string{"emp:abcde"}, ok: true},
		"employee, longest slug":       {groups: []string{"emp:abcdefghijkl"}, ok: true},
		"employee with a hyphen":       {groups: []string{"emp:john-doe"}},
		"employee, leading digit":      {groups: []string{"emp:1abc"}},
		"employee, slug of one":        {groups: []string{"emp:a"}},
		"employee, slug of 13":         {groups: []string{"emp:abcdefghijklm"}},
		"CI run id":                    {env: map[string]string{"GITHUB_RUN_ID": "48974338923"}, ok: true},
		"CI run id, 12 digits":         {env: map[string]string{"GITHUB_RUN_ID": strings.Repeat("4", 12)}, ok: true},
		"CI run id, 13 digits":         {env: map[string]string{"GITHUB_RUN_ID": strings.Repeat("4", 13)}},
		"override, employee":           {env: map[string]string{"E2E_LANE": "emp-abcde"}, ok: true},
		"override, hyphen":             {env: map[string]string{"E2E_LANE": "emp-john-doe"}},
		"override, leading digit":      {env: map[string]string{"E2E_LANE": "emp-1abc"}},
		"override, CI":                 {env: map[string]string{"E2E_LANE": "ci-48974338923"}, ok: true},
		"override, CI, 13 digits":      {env: map[string]string{"E2E_LANE": "ci-" + strings.Repeat("4", 13)}},
		"override, other prefix":       {env: map[string]string{"E2E_LANE": "bob-smith"}},
		"override of a CI run":         {env: map[string]string{"GITHUB_RUN_ID": "7", "E2E_LANE": "ci-7-b"}},
		"override of a CI run, shaped": {env: map[string]string{"GITHUB_RUN_ID": "7", "E2E_LANE": "emp-abcde"}, ok: true},
	} {
		t.Run(name, func(t *testing.T) {
			lane, err := devel.ResolveLane(t.Context(), envOf(tc.env), whoami(tc.groups...))

			switch {
			case tc.ok && err != nil:
				t.Errorf("refused: %v", err)
			case !tc.ok && (err == nil || !strings.Contains(err.Error(), "lane grammar")):
				t.Errorf("accepted %+v (%v)", lane, err)
			}
		})
	}

	// A Cluster of the lane's own keeps the wider shapes.
	for _, l := range []string{"emp-john-doe", "emp-1abc", "ci-" + strings.Repeat("4", 13), "emp-jsmit-b"} {
		if _, err := devel.ResolveLane(t.Context(), envOf(map[string]string{"E2E_OWN_CLUSTER": "1", "E2E_LANE": l, "E2E_NAMESPACE": "kind"}), noCluster); err != nil {
			t.Errorf("own Cluster, lane %q: %v", l, err)
		}
	}
}

// With E2E_OWN_CLUSTER a person's namespace is their own again.
func TestALaneForAPersonWithAnOwnCluster(t *testing.T) {
	lane, err := devel.ResolveLane(t.Context(), envOf(map[string]string{"E2E_OWN_CLUSTER": "1"}), whoami("emp:jsmit"))
	if err != nil || lane.Name != "emp-jsmit" || lane.Namespace != "emp-jsmit" || !lane.OwnCluster {
		t.Errorf("%+v %v", lane, err)
	}

	// A lane override keeps the person's own namespace.
	lane, err = devel.ResolveLane(t.Context(), envOf(map[string]string{"E2E_OWN_CLUSTER": "true", "E2E_LANE": "emp-jsmit-b"}), whoami("emp:jsmit"))
	if err != nil || lane.Name != "emp-jsmit-b" || lane.Namespace != "emp-jsmit" {
		t.Errorf("%+v %v", lane, err)
	}

	lane, err = devel.ResolveLane(t.Context(), envOf(map[string]string{"E2E_OWN_CLUSTER": "on", "E2E_LANE": "emp-x", "E2E_NAMESPACE": "kind"}), noCluster)
	if err != nil || lane.Namespace != "kind" || !lane.OwnCluster {
		t.Errorf("%+v %v", lane, err)
	}

	for _, v := range []string{"", "0", "false", "off"} {
		lane, err = devel.ResolveLane(t.Context(), envOf(map[string]string{"E2E_OWN_CLUSTER": v}), whoami("emp:jsmit"))
		if err != nil || lane.OwnCluster || lane.Namespace != devel.SharedNamespace {
			t.Errorf("E2E_OWN_CLUSTER=%q: %+v %v", v, lane, err)
		}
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
