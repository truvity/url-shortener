package devel_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/truvity/url-shortener/e2e/devel"
)

// fakeHelmAndKubectl puts a helm and a kubectl on PATH that record every call
// (one line of arguments each, prefixed by the tool). helm answers `version`
// with the given one and `list` with the given JSON; kubectl answers an empty
// list of workloads and nothing else. Not parallel: it changes PATH.
func fakeHelmAndKubectl(t *testing.T, helmVersion, listJSON string) (calls func() []string) {
	t.Helper()

	dir := t.TempDir()
	log := filepath.Join(dir, "calls")

	if err := os.WriteFile(filepath.Join(dir, "list.json"), []byte(listJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	scripts := map[string]string{
		"helm":    "#!/bin/sh\necho \"helm $*\" >> " + log + "\ncase \" $* \" in *\" version \"*) echo " + helmVersion + " ;; *\" list \"*) cat " + dir + "/list.json ;; esac\n",
		"kubectl": "#!/bin/sh\necho \"kubectl $*\" >> " + log + "\ncase \"$*\" in *\" get deployments,statefulsets \"*) echo '{\"items\":[]}' ;; esac\n",
	}

	for name, body := range scripts {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o700); err != nil { //nolint:gosec // a test double
			t.Fatal(err)
		}
	}

	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	return func() []string {
		raw, err := os.ReadFile(log)
		if err != nil {
			return nil
		}

		return strings.Split(strings.TrimSpace(string(raw)), "\n")
	}
}

// assertWaits checks every `helm <verb>` call that waits: --wait=legacy on
// helm 4, plain --wait on helm 3 (which cannot parse the value), and that
// there was at least one.
func assertWaits(t *testing.T, calls []string, verb string, helm4 bool) {
	t.Helper()

	var n int

	for _, call := range calls {
		fields := strings.Fields(call)
		if len(fields) < 4 || fields[0] != "helm" || fields[3] != verb { // helm --kube-context <ctx> <verb>
			continue
		}

		n++

		legacy, plain := slices.Contains(fields, "--wait=legacy"), slices.Contains(fields, "--wait")
		if helm4 && (!legacy || plain) || !helm4 && (legacy || !plain) {
			t.Errorf("helm 4=%v: %q", helm4, call)
		}
	}

	if n == 0 {
		t.Errorf("no helm %s call in %q", verb, calls)
	}
}

const staleList = `[{"name":"us-ci-7","updated":"2026-01-01 10:00:00.000000 +0000 UTC","status":"deployed","chart":"x-1","revision":"1"}]`

func stuckList(c devel.Config) string {
	return `[{"name":"` + c.Release + `","updated":"2026-12-01 10:00:00.000000 +0000 UTC","status":"pending-install","chart":"x-1","revision":"1"}]`
}

// Every `helm uninstall` the lane makes waits as the upgrades do: the same
// watcher default in helm 4, the same flag value helm 3 cannot parse.
func TestUninstallsWaitLegacyOnHelm4AndPlainOnHelm3(t *testing.T) {
	for _, tc := range []struct {
		version string
		helm4   bool
	}{{"v4.3.1", true}, {"v3.16.4", false}} {
		t.Run(tc.version, func(t *testing.T) {
			// Down: Uninstall.
			calls := fakeHelmAndKubectl(t, tc.version, "[]")

			c := laneConfig(t)
			if err := devel.Uninstall(context.Background(), c); err != nil {
				t.Fatal(err)
			}

			assertWaits(t, calls(), "uninstall", tc.helm4)

			// The sweep of other lanes' leftovers.
			calls = fakeHelmAndKubectl(t, tc.version, staleList)

			ci := config()
			if err := devel.Sweep(context.Background(), ci, time.Hour); err != nil {
				t.Fatal(err)
			}

			assertWaits(t, calls(), "uninstall", tc.helm4)

			// Repair: the half-finished release of a CI lane (the helm
			// version is the one the caller probed).
			ci.LegacyWait = tc.helm4
			calls = fakeHelmAndKubectl(t, tc.version, stuckList(ci))

			if err := devel.Repair(context.Background(), ci); err != nil {
				t.Fatal(err)
			}

			assertWaits(t, calls(), "uninstall", tc.helm4)

			// Reset: the application and database releases, and the
			// installs after them.
			calls = fakeHelmAndKubectl(t, tc.version, "[]")

			charts := t.TempDir()
			for _, name := range []string{devel.App + "-0.1.0.tgz", devel.App + "-infra-0.1.0.tgz"} {
				if err := os.WriteFile(filepath.Join(charts, name), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}

			c.ChartsDir = charts
			if err := devel.Reset(context.Background(), c); err != nil {
				t.Fatal(err)
			}

			assertWaits(t, calls(), "uninstall", tc.helm4)
			assertWaits(t, calls(), "upgrade", tc.helm4)
		})
	}
}

// helmCalls are the release names of every `helm <verb>` call, in order.
func helmCalls(calls []string, verb string) []string {
	var out []string

	for _, call := range calls {
		fields := strings.Fields(call)
		if len(fields) < 5 || fields[0] != "helm" || fields[3] != verb {
			continue
		}

		// `helm upgrade --install <release>`; `helm uninstall <release>`.
		if fields[4] == "--install" && len(fields) > 5 {
			out = append(out, fields[5])
		} else {
			out = append(out, fields[4])
		}
	}

	return out
}

// The uninstall order: the application, then the infrastructure, then every
// database release last (gemaal's lane rule). With a Cluster of the lane's own
// the infrastructure release renders it, and the databases are dropped while
// it stands, so it goes after them.
func TestUninstallTakesTheDatabasesDownLast(t *testing.T) {
	for name, tc := range map[string]struct {
		c    devel.Config
		want []string
	}{
		"shared Cluster": {laneConfig(t), []string{"us-emp-jsmit", "us-emp-jsmit-infra", "url-shortener-atom-emp-jsmit-db", "us-emp-jsmit-db"}},
		"own Cluster":    {ownLaneConfig(t), []string{"us-emp-jsmit", "url-shortener-atom-emp-jsmit-db", "us-emp-jsmit-db", "us-emp-jsmit-infra"}},
	} {
		t.Run(name, func(t *testing.T) {
			calls := fakeHelmAndKubectl(t, "v4.3.1", "[]")

			if err := devel.Uninstall(context.Background(), tc.c); err != nil {
				t.Fatal(err)
			}

			if got := helmCalls(calls(), "uninstall"); !slices.Equal(got, tc.want) {
				t.Errorf("uninstalled %q, want %q", got, tc.want)
			}
		})
	}
}

// The shared Cluster is not the lane's: an install renders no Cluster in the
// infra release, waits for none, and sleeps or wakes none; the two database
// releases go in after the infra release and before the application.
func TestInstallOnTheSharedClusterTouchesNoCluster(t *testing.T) {
	calls := fakeHelmAndKubectl(t, "v4.3.1", "[]")

	charts := t.TempDir()
	for _, name := range []string{devel.App + "-0.1.0.tgz", devel.App + "-infra-0.1.0.tgz"} {
		if err := os.WriteFile(filepath.Join(charts, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	c := laneConfig(t)
	c.ChartsDir = charts

	if err := devel.Install(context.Background(), c); err != nil {
		t.Fatal(err)
	}

	got := calls()

	if want := []string{"us-emp-jsmit-infra", "us-emp-jsmit-db", "url-shortener-atom-emp-jsmit-db", "us-emp-jsmit"}; !slices.Equal(helmCalls(got, "upgrade"), want) {
		t.Errorf("installed %q, want %q", helmCalls(got, "upgrade"), want)
	}

	for _, call := range got {
		if strings.Contains(call, "cluster.postgresql.cnpg.io") {
			t.Errorf("the lane read or changed a Cluster it does not own: %q", call)
		}

		if strings.Contains(call, "postgres.clientCA") {
			t.Errorf("the infra release was asked for a Cluster: %q", call)
		}
	}
}
