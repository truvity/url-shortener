package devel_test

import (
	"strings"
	"testing"
	"time"

	"github.com/truvity/url-shortener/e2e/devel"
)

const workloadList = `{"items":[
 {"kind":"Deployment","metadata":{"name":"us-emp-jsmit-web"},"spec":{"replicas":2},"status":{"readyReplicas":2}},
 {"kind":"Deployment","metadata":{"name":"us-emp-jsmit-log"},"spec":{"replicas":1},"status":{"readyReplicas":1}},
 {"kind":"StatefulSet","metadata":{"name":"us-emp-jsmit-infra-x"},"spec":{"replicas":1},"status":{}},
 {"kind":"Deployment","metadata":{"name":"us-emp-jsmit-stat","annotations":{"gemaal.io/replicas-before-sleep":"3"}},"spec":{"replicas":0},"status":{}}
]}`

func TestSleepRecordsEveryRunningWorkloadAndScalesItToZero(t *testing.T) {
	ws, err := devel.ParseWorkloads([]byte(workloadList))
	if err != nil {
		t.Fatal(err)
	}

	var got []string

	for _, a := range devel.SleepActions(ws) {
		if a.Scale != 0 || a.Clear {
			t.Errorf("%s: %+v", a.Workload.Ref(), a)
		}

		got = append(got, a.Workload.Ref()+"="+a.Annotate)
	}

	want := "deployment/us-emp-jsmit-log=1 deployment/us-emp-jsmit-web=2 statefulset/us-emp-jsmit-infra-x=1"
	if strings.Join(got, " ") != want {
		t.Errorf("got %v\nwant %s", got, want)
	}
}

// A second sleep must not replace the recorded count with the zero it finds.
func TestASecondSleepKeepsTheRecordedCount(t *testing.T) {
	ws, err := devel.ParseWorkloads([]byte(`{"items":[{"kind":"Deployment","metadata":{"name":"w","annotations":{"gemaal.io/replicas-before-sleep":"2"}},"spec":{"replicas":0}}]}`))
	if err != nil {
		t.Fatal(err)
	}

	if a := devel.SleepActions(ws); len(a) != 0 {
		t.Errorf("a sleeping workload is planned for another sleep: %+v", a)
	}
}

func TestWakeRestoresTheRecordedCountAndClearsTheRecord(t *testing.T) {
	ws, err := devel.ParseWorkloads([]byte(workloadList))
	if err != nil {
		t.Fatal(err)
	}

	actions, err := devel.WakeActions(ws)
	if err != nil {
		t.Fatal(err)
	}

	if len(actions) != 1 || actions[0].Workload.Name != "us-emp-jsmit-stat" || actions[0].Scale != 3 || !actions[0].Clear {
		t.Errorf("%+v", actions)
	}

	bad, _ := devel.ParseWorkloads([]byte(`{"items":[{"kind":"Deployment","metadata":{"name":"w","annotations":{"gemaal.io/replicas-before-sleep":"many"}},"spec":{"replicas":0}}]}`))
	if _, err := devel.WakeActions(bad); err == nil {
		t.Error("an annotation that is not a count was accepted")
	}
}

func TestAWorkloadWithoutReplicasDefaultsToOne(t *testing.T) {
	ws, err := devel.ParseWorkloads([]byte(`{"items":[{"kind":"Deployment","metadata":{"name":"w"},"spec":{}}]}`))
	if err != nil || len(ws) != 1 || ws[0].Replicas != 1 {
		t.Errorf("%+v %v", ws, err)
	}
}

func TestTheDatabaseState(t *testing.T) {
	db, err := devel.ParseDatabase([]byte(`{"metadata":{"annotations":{"cnpg.io/hibernation":"on"},"creationTimestamp":"2026-12-08T10:00:00Z"},"status":{"phase":"Cluster in healthy state"}}`))
	if err != nil || !db.Exists || !db.Hibernated || db.Created.IsZero() {
		t.Errorf("%+v %v", db, err)
	}

	db, err = devel.ParseDatabase([]byte("  \n"))
	if err != nil || db.Exists {
		t.Errorf("an absent Cluster: %+v %v", db, err)
	}

	db, _ = devel.ParseDatabase([]byte(`{"metadata":{"annotations":{"cnpg.io/hibernation":"off"}}}`))
	if db.Hibernated {
		t.Error("hibernation off read as on")
	}
}

func TestALaneWithASleepingPartIsAsleep(t *testing.T) {
	ws, _ := devel.ParseWorkloads([]byte(workloadList))

	if !devel.Asleep(ws, devel.DatabaseState{}) {
		t.Error("a workload with a recorded count is asleep")
	}

	if !devel.Asleep(nil, devel.DatabaseState{Exists: true, Hibernated: true}) {
		t.Error("a hibernated database is asleep")
	}

	if devel.Asleep([]devel.Workload{ws[0], ws[2]}, devel.DatabaseState{Exists: true}) {
		t.Error("running workloads and a running database are awake")
	}
}

func TestTestFailsClearlyWithoutAnInstall(t *testing.T) {
	n, err := devel.NewNames(devel.Component, "emp-jsmit")
	if err != nil {
		t.Fatal(err)
	}

	err = devel.CheckInstalled(nil, n, "emp-jsmit", false)
	if err == nil || !strings.Contains(err.Error(), "just up") || !strings.Contains(err.Error(), n.Release+" is not installed") {
		t.Errorf("no releases: %v", err)
	}

	all := []devel.Listed{{Name: n.Infra, Status: "deployed"}, {Name: n.DB, Status: "deployed"}, {Name: n.AtoomDB, Status: "deployed"}, {Name: n.Release, Status: "failed"}}
	if err := devel.CheckInstalled(all, n, "emp-jsmit", false); err == nil || !strings.Contains(err.Error(), n.Release+" is failed") {
		t.Errorf("a failed release: %v", err)
	}

	// A lane installed before the counters' database existed has no release for it.
	if err := devel.CheckInstalled(append([]devel.Listed{}, all[0], all[1], devel.Listed{Name: n.Release, Status: "deployed"}), n, "emp-jsmit", false); err == nil || !strings.Contains(err.Error(), n.AtoomDB+" is not installed") {
		t.Errorf("no counters' database release: %v", err)
	}

	all[3].Status = "deployed"

	if err := devel.CheckInstalled(all, n, "emp-jsmit", false); err != nil {
		t.Errorf("a working install: %v", err)
	}

	if err := devel.CheckInstalled(all, n, "emp-jsmit", true); err == nil || !strings.Contains(err.Error(), "just wake") {
		t.Errorf("an asleep lane: %v", err)
	}
}

func TestStatusIsReadable(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	r := devel.StatusReport{
		Lane: "emp-jsmit", Namespace: "emp-jsmit", Host: "us-emp-jsmit.installs.example.test", Now: now,
		Releases:  []devel.Listed{{Name: "us-emp-jsmit", Status: "deployed", Chart: "url-shortener-0.1.0", Revision: "3", Updated: now.Add(-90 * time.Minute)}},
		Workloads: []devel.Workload{{Kind: "deployment", Name: "us-emp-jsmit-web", Replicas: 0, Saved: "2"}},
		Database:  devel.DatabaseState{Exists: true, Hibernated: true, Created: now.Add(-50 * time.Hour)},
		Hold:      "20261215T123005Z",
		HoldOurs:  true,
	}

	out := r.Render()
	for _, want := range []string{"lane       emp-jsmit", "namespace  emp-jsmit", "https://us-emp-jsmit.installs.example.test", "asleep (run `just wake`)", "TTL sweep until 20261215T123005Z", "deployed", "updated 1h30m ago", "0/0 ready  (asleep, was 2)", "hibernated (data kept), created 2d2h ago"} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}

	if out := (devel.StatusReport{Lane: "l", Namespace: "n", Now: now}).Render(); !strings.Contains(out, "not installed (run `just up`)") {
		t.Errorf("an empty lane:\n%s", out)
	}
}

func TestParseReleases(t *testing.T) {
	got, err := devel.ParseReleases([]byte(`[{"name":"us-ci-1","updated":"2026-10-22 21:00:00.123456 +0000 UTC","status":"deployed","chart":"url-shortener-1.0.0","revision":"2"},{"name":"bad","updated":"yesterday"}]`))
	if err != nil || len(got) != 1 || got[0].Status != "deployed" || got[0].Revision != "2" || got[0].Updated.Hour() != 21 {
		t.Errorf("%+v %v", got, err)
	}
}

func TestFromEnvResolvesTheLane(t *testing.T) {
	env := map[string]string{
		"E2E_INSTALLS_DOMAIN": "installs.example.test", "SLUIS_ISSUER": "https://issuer.example.test",
		"E2E_ARCHIVE_BUCKET": "b", "E2E_ARCHIVE_REGION": "r", "GITHUB_RUN_ID": "48048265",
	}

	c, err := devel.FromEnvIn(t.Context(), envOf(env), noCluster, true)
	if err != nil {
		t.Fatal(err)
	}

	if c.Lane != "ci-48048265" || c.Namespace != devel.DefaultNamespace || c.Release != "us-ci-48048265" || c.Host() != "us-ci-48048265.installs.example.test" {
		t.Errorf("%+v", c)
	}

	if c.OwnCluster() || c.Cluster() != "test-pg" {
		t.Errorf("a lane does not default to the shared Cluster: %+v", c)
	}

	// The opt-out: a Cluster of the lane's own, in this repository's former CI
	// namespace, with the names of that shape.
	env["E2E_OWN_CLUSTER"] = "1"

	c, err = devel.FromEnvIn(t.Context(), envOf(env), noCluster, true)
	if err != nil || !c.OwnCluster() || c.Namespace != devel.OwnClusterCINamespace || c.Cluster() != "us-ci-48048265-infra-pg" {
		t.Errorf("%+v %v", c, err)
	}

	delete(env, "E2E_OWN_CLUSTER")

	// The namespace is the variable and nothing else.
	env["E2E_NAMESPACE"] = "shared-test"

	c, err = devel.FromEnvIn(t.Context(), envOf(env), noCluster, true)
	if err != nil || c.Namespace != "shared-test" || c.Release != "us-ci-48048265" {
		t.Errorf("%+v %v", c, err)
	}

	env["E2E_TTL"] = "soon"
	if _, err := devel.FromEnvIn(t.Context(), envOf(env), noCluster, true); err == nil {
		t.Error("a ttl that is not a duration was accepted")
	}

	delete(env, "E2E_TTL")

	env["E2E_QUOTA_MODE"] = "sometimes"
	if _, err := devel.FromEnvIn(t.Context(), envOf(env), noCluster, true); err == nil {
		t.Error("a quota mode that is not off, admin or on was accepted")
	}

	env["E2E_QUOTA_MODE"] = "on"
	if c, err := devel.FromEnvIn(t.Context(), envOf(env), noCluster, true); err != nil || c.QuotaMode != "on" {
		t.Errorf("quota mode on: %+v %v", c, err)
	}

	// The lane-only verbs need no estate particulars.
	c, err = devel.FromEnvIn(t.Context(), envOf(map[string]string{"GITHUB_RUN_ID": "5"}), noCluster, false)
	if err != nil || c.Lane != "ci-5" {
		t.Errorf("%+v %v", c, err)
	}
}
