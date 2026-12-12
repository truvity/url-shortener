package devel_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/truvity/url-shortener/e2e/devel"
)

const tick = time.Millisecond

func TestWaitForReturnsWhenTheCheckIsDone(t *testing.T) {
	var n int

	err := devel.WaitFor(context.Background(), "x", time.Minute, tick, func(context.Context) (bool, string, error) {
		n++

		return n == 3, "not yet", nil
	})
	if err != nil || n != 3 {
		t.Fatalf("n=%d err=%v", n, err)
	}
}

func TestWaitForTimesOutSayingWhatAndHowLongAndWhere(t *testing.T) {
	err := devel.WaitFor(context.Background(), "the database us-x-pg", 30*time.Millisecond, tick, func(context.Context) (bool, string, error) {
		return false, "phase: Setting up primary", nil
	})
	if err == nil {
		t.Fatal("a check that never completes must time out")
	}

	for _, want := range []string{"the database us-x-pg", "not ready after 30ms", "phase: Setting up primary"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q lacks %q", err, want)
		}
	}
}

// A blip of the API server does not end a ten minute wait, three in a row do.
func TestWaitForRidesOutAFewFailedReadsOnly(t *testing.T) {
	boom := errors.New("connection refused")

	var n int

	err := devel.WaitFor(context.Background(), "x", time.Minute, tick, func(context.Context) (bool, string, error) {
		n++
		if n <= 2 {
			return false, "", boom
		}

		return true, "", nil
	})
	if err != nil {
		t.Errorf("two failed reads then done: %v", err)
	}

	n = 0

	err = devel.WaitFor(context.Background(), "x", time.Minute, tick, func(context.Context) (bool, string, error) {
		n++

		return false, "", boom
	})
	if !errors.Is(err, boom) || n != 3 {
		t.Errorf("three failed reads in a row end the wait with the error: n=%d err=%v", n, err)
	}

	// A good read in between resets the count.
	n = 0

	err = devel.WaitFor(context.Background(), "x", time.Minute, tick, func(context.Context) (bool, string, error) {
		n++

		switch {
		case n == 5:
			return true, "", nil
		case n%3 == 0:
			return false, "waiting", nil
		}

		return false, "", boom
	})
	if err != nil {
		t.Errorf("failures separated by good reads: %v", err)
	}
}

func TestWaitForStopsWithTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())

	err := devel.WaitFor(ctx, "x", time.Minute, time.Hour, func(context.Context) (bool, string, error) {
		cancel()

		return false, "waiting", nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
}

func TestDatabaseReadyReadsTheReadyCondition(t *testing.T) {
	parse := func(doc string) devel.DatabaseState {
		t.Helper()

		db, err := devel.ParseDatabase([]byte(doc))
		if err != nil {
			t.Fatal(err)
		}

		return db
	}

	for name, tc := range map[string]struct {
		db   devel.DatabaseState
		done bool
		say  string
	}{
		"absent":  {parse(""), false, "does not exist"},
		"no cond": {parse(`{"status":{}}`), false, "no Ready condition"},
		"phase":   {parse(`{"status":{"phase":"Setting up primary","conditions":[{"type":"Ready","status":"False"}]}}`), false, "phase: Setting up primary"},
		"other":   {parse(`{"status":{"conditions":[{"type":"ContinuousArchiving","status":"True"}]}}`), false, "no Ready condition"},
		"ready":   {parse(`{"status":{"phase":"Cluster in healthy state","conditions":[{"type":"ContinuousArchiving","status":"False"},{"type":"Ready","status":"True"}]}}`), true, ""},
	} {
		done, say := devel.DatabaseReady(tc.db)
		if done != tc.done || !strings.Contains(say, tc.say) {
			t.Errorf("%s: got %v %q, want %v %q", name, done, say, tc.done, tc.say)
		}
	}
}

func TestRolledOutIsWhatRolloutStatusSaysOfADeployment(t *testing.T) {
	ok := devel.Workload{Kind: "deployment", Replicas: 2, Ready: 2, Available: 2, Updated: 2, Total: 2, Generation: 4, ObservedGeneration: 4}

	if done, say, err := devel.RolledOut(ok); !done || err != nil {
		t.Fatalf("a settled workload: %q %v", say, err)
	}

	for name, tc := range map[string]struct {
		mod func(*devel.Workload)
		say string
	}{
		"spec not yet seen": {func(w *devel.Workload) { w.ObservedGeneration = 3 }, "not yet seen"},
		"not updated":       {func(w *devel.Workload) { w.Updated = 1 }, "1 of 2 replicas updated"},
		"old ones left":     {func(w *devel.Workload) { w.Total = 3 }, "1 old replica(s)"},
		// Ready but not yet available (minReadySeconds).
		"not available": {func(w *devel.Workload) { w.Available = 1 }, "1 of 2 replicas available"},
	} {
		w := ok
		tc.mod(&w)

		if done, say, err := devel.RolledOut(w); done || err != nil || !strings.Contains(say, tc.say) {
			t.Errorf("%s: got %v %q %v", name, done, say, err)
		}
	}
}

func TestRolledOutFailsAtOnceForADeploymentPastItsProgressDeadline(t *testing.T) {
	w := devel.Workload{Kind: "deployment", Replicas: 2, Updated: 2, Total: 2, Available: 1, Generation: 3, ObservedGeneration: 3, DeadlineExceeded: true}

	if done, _, err := devel.RolledOut(w); done || err == nil || !strings.Contains(err.Error(), "ProgressDeadlineExceeded") {
		t.Errorf("done=%v err=%v", done, err)
	}
}

// A ProgressDeadlineExceeded left by an earlier stalled rollout says nothing
// about a spec the controller has not yet seen: keep waiting, no error.
func TestRolledOutIgnoresAStaleDeadlineUntilTheSpecIsObserved(t *testing.T) {
	for name, tc := range map[string]struct {
		w    devel.Workload
		done bool
		err  bool
		say  string
	}{
		"not observed, stale deadline": {devel.Workload{Kind: "deployment", Replicas: 2, Updated: 2, Total: 2, Available: 2, Generation: 4, ObservedGeneration: 3, DeadlineExceeded: true}, false, false, "not yet seen"},
		"observed, deadline":           {devel.Workload{Kind: "deployment", Replicas: 2, Updated: 2, Total: 2, Available: 1, Generation: 4, ObservedGeneration: 4, DeadlineExceeded: true}, false, true, ""},
	} {
		done, say, err := devel.RolledOut(tc.w)
		if done != tc.done || (err != nil) != tc.err || !strings.Contains(say, tc.say) {
			t.Errorf("%s: got %v %q %v", name, done, say, err)
		}
	}
}

// A call cut off by its own deadline does not replace the last status read in
// the timeout message.
func TestWaitForKeepsTheLastStatusWhenTheFinalCallIsCutOff(t *testing.T) {
	var n int

	err := devel.WaitFor(context.Background(), "x", 300*time.Millisecond, tick, func(ctx context.Context) (bool, string, error) {
		n++
		if n == 1 {
			return false, "2 of 3 replicas ready", nil
		}

		<-ctx.Done()

		return false, "", ctx.Err()
	})
	if err == nil || !strings.Contains(err.Error(), "not ready after 300ms") || !strings.Contains(err.Error(), "2 of 3 replicas ready") {
		t.Errorf("got %v", err)
	}
}

func TestRolledOutIsWhatRolloutStatusSaysOfAStatefulSet(t *testing.T) {
	settled := devel.Workload{
		Kind: "statefulset", Replicas: 3, Ready: 3, Updated: 3, Generation: 5, ObservedGeneration: 5,
		UpdateStrategy: "RollingUpdate", CurrentRevision: "pg-7", UpdateRevision: "pg-7",
	}

	for name, tc := range map[string]struct {
		mod  func(*devel.Workload)
		done bool
		say  string
	}{
		"rolling, settled":          {func(*devel.Workload) {}, true, ""},
		"rolling, spec not seen":    {func(w *devel.Workload) { w.ObservedGeneration = 4 }, false, "not yet seen"},
		"rolling, never observed":   {func(w *devel.Workload) { w.Generation, w.ObservedGeneration = 0, 0 }, false, "not yet seen"},
		"rolling, not ready":        {func(w *devel.Workload) { w.Ready = 2 }, false, "2 of 3 replicas ready"},
		"rolling, revisions differ": {func(w *devel.Workload) { w.UpdateRevision = "pg-8" }, false, "updating to revision pg-8 (current pg-7)"},

		// A partition: done at updated >= replicas - partition, revisions
		// staying apart for good.
		"partition, reached": {func(w *devel.Workload) { w.Partition, w.Updated, w.UpdateRevision = 2, 1, "pg-8" }, true, ""},
		"partition, beyond":  {func(w *devel.Workload) { w.Partition, w.Updated, w.UpdateRevision = 2, 3, "pg-8" }, true, ""},
		"partition, short":   {func(w *devel.Workload) { w.Partition, w.Updated, w.UpdateRevision = 2, 0, "pg-8" }, false, "0 of 1 replicas updated (partition 2)"},
		"partition, unready": {func(w *devel.Workload) { w.Partition, w.Updated, w.Ready = 1, 2, 1 }, false, "1 of 3 replicas ready"},
		"partition, unseen":  {func(w *devel.Workload) { w.Partition, w.Updated, w.ObservedGeneration = 1, 2, 4 }, false, "not yet seen"},

		// OnDelete: nothing replaces a pod by itself, so only readiness.
		"ondelete, ready": {func(w *devel.Workload) {
			w.UpdateStrategy, w.UpdateRevision, w.ObservedGeneration = "OnDelete", "pg-8", 1
		}, true, ""},
		"ondelete, not ready": {func(w *devel.Workload) { w.UpdateStrategy, w.Ready = "OnDelete", 1 }, false, "1 of 3 replicas ready"},
	} {
		w := settled
		tc.mod(&w)

		if done, say, err := devel.RolledOut(w); done != tc.done || err != nil || !strings.Contains(say, tc.say) {
			t.Errorf("%s: got %v %q %v, want %v %q", name, done, say, err, tc.done, tc.say)
		}
	}
}

func TestParseWorkloadsReadsTheRolloutFields(t *testing.T) {
	ws, err := devel.ParseWorkloads([]byte(`{"items":[
 {"kind":"Deployment","metadata":{"name":"d","generation":7},"spec":{"replicas":2},"status":{"observedGeneration":7,"replicas":2,"updatedReplicas":2,"readyReplicas":2,"availableReplicas":2}},
 {"kind":"Deployment","metadata":{"name":"late"},"spec":{"replicas":1},"status":{"conditions":[{"type":"Available","status":"True"},{"type":"Progressing","status":"False","reason":"ProgressDeadlineExceeded"}]}},
 {"kind":"StatefulSet","metadata":{"name":"s","generation":3},"spec":{"replicas":3,"updateStrategy":{"type":"RollingUpdate","rollingUpdate":{"partition":2}}},"status":{"observedGeneration":3,"readyReplicas":3,"updatedReplicas":1,"currentRevision":"s-1","updateRevision":"s-2"}},
 {"kind":"StatefulSet","metadata":{"name":"od"},"spec":{"updateStrategy":{"type":"OnDelete"}},"status":{}},
 {"kind":"StatefulSet","metadata":{"name":"plain"},"spec":{},"status":{}}
]}`))
	if err != nil || len(ws) != 5 {
		t.Fatal(ws, err)
	}

	by := map[string]devel.Workload{}
	for _, w := range ws {
		by[w.Name] = w
	}

	if d := by["d"]; d.Generation != 7 || d.ObservedGeneration != 7 || d.Total != 2 || d.Updated != 2 || d.Ready != 2 || d.Available != 2 || d.DeadlineExceeded {
		t.Errorf("deployment: %+v", d)
	}

	if !by["late"].DeadlineExceeded {
		t.Errorf("Progressing=False, ProgressDeadlineExceeded not read: %+v", by["late"])
	}

	if s := by["s"]; s.UpdateStrategy != "RollingUpdate" || s.Partition != 2 || s.CurrentRevision != "s-1" || s.UpdateRevision != "s-2" || s.Updated != 1 {
		t.Errorf("statefulset: %+v", s)
	}

	if by["od"].UpdateStrategy != "OnDelete" || by["plain"].UpdateStrategy != "RollingUpdate" {
		t.Errorf("strategies: %q %q", by["od"].UpdateStrategy, by["plain"].UpdateStrategy)
	}
}

// pollKubectl puts a kubectl on PATH that records its calls and answers a get
// of the Cluster and of the workloads with the Nth document of a sequence
// (the last one repeats). Any call of a verb that is not `get` fails the test
// through the log: the poll must need no watch.
func pollKubectl(t *testing.T, clusters, deployments []string) (calls func() []string) {
	t.Helper()

	dir := t.TempDir()

	for i, docs := range [][]string{clusters, deployments} {
		for n, doc := range docs {
			name := []string{"cluster", "workloads"}[i]
			if err := os.WriteFile(filepath.Join(dir, name+"."+string(rune('0'+n))), []byte(doc), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}

	script := `#!/bin/sh
dir=` + dir + `
echo "$*" >> $dir/calls
case "$*" in
  *" get cluster.postgresql.cnpg.io/"*) kind=cluster ;;
  *" get deployments,statefulsets "*) kind=workloads ;;
  *) echo "unexpected: $*" >&2; exit 1 ;;
esac
n=$(cat $dir/$kind.n 2>/dev/null || echo 0)
f=$dir/$kind.$n
[ -f $f ] || { n=$((n-1)); f=$dir/$kind.$n; }
echo $((n+1)) > $dir/$kind.n
cat $f
`
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil { //nolint:gosec // a test double
		t.Fatal(err)
	}

	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	return func() []string {
		raw, err := os.ReadFile(filepath.Join(dir, "calls"))
		if err != nil {
			return nil
		}

		return strings.Split(strings.TrimSpace(string(raw)), "\n")
	}
}

func assertOnlyGets(t *testing.T, calls []string) {
	t.Helper()

	for _, call := range calls {
		if !strings.Contains(call, " get ") || strings.Contains(call, " wait ") || strings.Contains(call, " rollout ") || strings.Contains(call, "--watch") {
			t.Errorf("a wait must be a poll of get, not a watch: %q", call)
		}
	}
}

func TestWaitDatabasePollsGetUntilReady(t *testing.T) {
	c := ownLaneConfig(t)
	calls := pollKubectl(t,
		[]string{
			`{"status":{"phase":"Setting up primary"}}`,
			`{"status":{"phase":"Setting up primary","conditions":[{"type":"Ready","status":"False"}]}}`,
			`{"status":{"conditions":[{"type":"Ready","status":"True"}]}}`,
		}, []string{`{"items":[]}`})

	if err := devel.WaitDatabase(context.Background(), c, time.Minute, tick); err != nil {
		t.Fatal(err)
	}

	got := calls()
	if len(got) != 3 {
		t.Errorf("want 3 polls, got %q", got)
	}

	assertOnlyGets(t, got)
}

func TestWaitDatabaseTimeoutNamesTheDatabaseAndItsPhase(t *testing.T) {
	c := ownLaneConfig(t)
	pollKubectl(t, []string{`{"status":{"phase":"Setting up primary"}}`}, []string{`{"items":[]}`})

	err := devel.WaitDatabase(context.Background(), c, 400*time.Millisecond, tick)
	if err == nil || !strings.Contains(err.Error(), c.Cluster()) || !strings.Contains(err.Error(), "not ready after 400ms") || !strings.Contains(err.Error(), "Setting up primary") {
		t.Errorf("got %v", err)
	}
}

func TestWaitRolloutPollsGetUntilTheWorkloadIsRolledOut(t *testing.T) {
	c := laneConfig(t)
	name := c.Release + "-web"
	item := func(status string) string {
		return `{"items":[{"kind":"Deployment","metadata":{"name":"` + name + `","generation":2},"spec":{"replicas":2},"status":` + status + `}]}`
	}

	calls := pollKubectl(t, []string{`{}`}, []string{
		item(`{"observedGeneration":1}`),
		item(`{"observedGeneration":2,"replicas":2,"updatedReplicas":2,"readyReplicas":2,"availableReplicas":1}`),
		item(`{"observedGeneration":2,"replicas":2,"updatedReplicas":2,"readyReplicas":2,"availableReplicas":2}`),
	})

	if err := devel.WaitRollout(context.Background(), c, "deployment/"+name, time.Minute, tick); err != nil {
		t.Fatal(err)
	}

	got := calls()
	if len(got) != 3 {
		t.Errorf("want 3 polls, got %q", got)
	}

	assertOnlyGets(t, got)
}

func TestWaitRolloutTimeoutSaysWhatIsMissing(t *testing.T) {
	c := laneConfig(t)
	pollKubectl(t, []string{`{}`}, []string{`{"items":[{"kind":"Deployment","metadata":{"name":"w","generation":1},"spec":{"replicas":2},"status":{"observedGeneration":1,"replicas":2,"updatedReplicas":2,"readyReplicas":2,"availableReplicas":1}}]}`})

	err := devel.WaitRollout(context.Background(), c, "deployment/w", 400*time.Millisecond, tick)
	if err == nil || !strings.Contains(err.Error(), "deployment/w") || !strings.Contains(err.Error(), "1 of 2 replicas available") {
		t.Errorf("got %v", err)
	}

	err = devel.WaitRollout(context.Background(), c, "deployment/gone", 400*time.Millisecond, tick)
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("a workload that is not there: %v", err)
	}
}

// The lane's code never asks kubectl to watch: no `wait`, no `rollout status`
// anywhere in the package's sources. (The role the suite runs as has no watch.)
func TestNoSourceAsksKubectlToWatch(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}

	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}

		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}

		for i, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "//") {
				continue
			}

			for _, bad := range []string{`"wait"`, `"rollout"`, `"--watch"`, `"-w"`} {
				if strings.Contains(line, bad) {
					t.Errorf("%s:%d asks kubectl to watch: %s", f, i+1, strings.TrimSpace(line))
				}
			}
		}
	}
}

// Hold tries every release even when one fails, and says which ones failed.
func TestHoldTriesEveryReleaseAndJoinsTheFailures(t *testing.T) {
	c := laneConfig(t)
	table := secretRow(c.Release, 3, "") + secretRow(c.DBRelease(), 1, "") + secretRow(c.InfraRelease(), 2, "")

	dir := t.TempDir()
	log, tab := filepath.Join(dir, "calls"), filepath.Join(dir, "table")

	if err := os.WriteFile(tab, []byte(table), 0o600); err != nil {
		t.Fatal(err)
	}

	// Labelling the application's and the infrastructure's Secrets fails; the
	// database's succeeds.
	script := "#!/bin/sh\necho \"$*\" >> " + log + "\n" +
		"case \"$*\" in\n" +
		"  *\" get secrets \"*) cat " + tab + " ;;\n" +
		"  *\" label secret sh.helm.release.v1." + c.DBRelease() + ".\"*) ;;\n" +
		"  *\" label secret \"*) echo \"forbidden: cannot patch\" >&2; exit 1 ;;\n" +
		"esac\n"
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil { //nolint:gosec // a test double
		t.Fatal(err)
	}

	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	err := devel.Hold(context.Background(), c, time.Hour)
	if err == nil {
		t.Fatal("two of the three labels failed")
	}

	raw, _ := os.ReadFile(log)

	var labels int

	for _, call := range strings.Split(string(raw), "\n") {
		if strings.Contains(call, " label ") {
			labels++
		}
	}

	if labels != 3 {
		t.Errorf("every Secret must be tried, got %d label calls:\n%s", labels, raw)
	}

	for _, release := range []string{c.Release, c.InfraRelease()} {
		if !strings.Contains(err.Error(), "hold "+release+":") || !strings.Contains(err.Error(), "forbidden: cannot patch") {
			t.Errorf("the error lacks %s: %v", release, err)
		}
	}

	if strings.Contains(err.Error(), "hold "+c.DBRelease()+":") {
		t.Errorf("the database's hold succeeded: %v", err)
	}
}

// A permanent error ends the wait at once, whatever the number of reads.
func TestWaitForEndsAtOnceOnAPermanentError(t *testing.T) {
	c := laneConfig(t)
	name := c.Release + "-web"
	pollKubectl(t, []string{`{}`}, []string{`{"items":[{"kind":"Deployment","metadata":{"name":"` + name + `","generation":1},"spec":{"replicas":1},"status":{"observedGeneration":1,"conditions":[{"type":"Progressing","status":"False","reason":"ProgressDeadlineExceeded"}]}}]}`})

	start := time.Now()

	err := devel.WaitRollout(context.Background(), c, "deployment/"+name, time.Minute, time.Hour)
	if err == nil || !strings.Contains(err.Error(), "ProgressDeadlineExceeded") || !strings.Contains(err.Error(), "deployment/"+name) {
		t.Errorf("got %v", err)
	}

	if time.Since(start) > 10*time.Second {
		t.Errorf("did not fail fast: %v", time.Since(start))
	}
}

// A kubectl that hangs is cut off with the wait's deadline: it cannot hold the
// wait past it.
func TestAHungGetDoesNotOutliveTheDeadline(t *testing.T) {
	dir := t.TempDir()

	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte("#!/bin/sh\nexec sleep 60\n"), 0o700); err != nil { //nolint:gosec // a test double
		t.Fatal(err)
	}

	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	start := time.Now()

	err := devel.WaitDatabase(context.Background(), laneConfig(t), 300*time.Millisecond, tick)
	if err == nil {
		t.Fatal("a hung get is not a ready database")
	}

	if time.Since(start) > 10*time.Second {
		t.Errorf("the wait outlived its deadline: %v", time.Since(start))
	}
}
