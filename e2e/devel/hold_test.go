package devel_test

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/truvity/url-shortener/e2e/devel"
)

// The foreign hold (a person's `kubectl label ... keep-until=T1`) that our
// hold extends to T2 is saved as sleep-hold-prev=T1 in the same write, and
// given back when ours ends.
func TestExtendingAForeignHoldSavesIt(t *testing.T) {
	const t1, t2 = "20261209T000000Z", "20261215T000000Z"

	for name, tc := range map[string]struct {
		s    devel.ReleaseSecret
		want string
	}{
		"none":                {secret("", ""), "--overwrite gemaal.io/keep-until=" + t2 + " gemaal.io/sleep-hold=" + t2},
		"foreign, no marker":  {secret(t1, ""), "--overwrite gemaal.io/keep-until=" + t2 + " gemaal.io/sleep-hold=" + t2 + " gemaal.io/sleep-hold-prev=" + t1},
		"foreign, stale":      {secret(t1, "20261201T000000Z"), "--overwrite gemaal.io/keep-until=" + t2 + " gemaal.io/sleep-hold=" + t2 + " gemaal.io/sleep-hold-prev=" + t1},
		"ours renewed":        {withPrev(secret(t1, t1), "20270101T000000Z"), "--overwrite gemaal.io/keep-until=" + t2 + " gemaal.io/sleep-hold=" + t2}, // keeps what it saved
		"left by an old hold": {withPrev(secret("", ""), t1), "--overwrite gemaal.io/keep-until=" + t2 + " gemaal.io/sleep-hold=" + t2 + " gemaal.io/sleep-hold-prev-"},
		"ours, nothing saved": {secret(t1, t1), "--overwrite gemaal.io/keep-until=" + t2 + " gemaal.io/sleep-hold=" + t2},
	} {
		if got := strings.Join(devel.HoldLabels(tc.s, t2), " "); got != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, tc.want)
		}
	}
}

func withPrev(s devel.ReleaseSecret, prev string) devel.ReleaseSecret {
	s.SleepHoldPrev = prev

	return s
}

// Ending our hold: a saved foreign hold still in the future is restored, a
// passed one is removed with ours, no foreign hold means keep-until goes, a
// marker mismatch leaves the keep-until alone, and the marker and the saved
// value always go.
func TestEndingOurHoldGivesBackTheForeignOne(t *testing.T) {
	const (
		ours   = "20261215T000000Z"
		future = "20261210T000000Z" // after repairNow (2026-12-08 12:00)
		past   = "20261201T000000Z"
	)

	for name, tc := range map[string]struct {
		s    devel.ReleaseSecret
		want string
	}{
		"future T1 restored":     {withPrev(secret(ours, ours), future), "--overwrite gemaal.io/keep-until=" + future + " gemaal.io/sleep-hold- gemaal.io/sleep-hold-prev-"},
		"past T1 removed":        {withPrev(secret(ours, ours), past), "gemaal.io/keep-until- gemaal.io/sleep-hold- gemaal.io/sleep-hold-prev-"},
		"no foreign hold":        {secret(ours, ours), "gemaal.io/keep-until- gemaal.io/sleep-hold- gemaal.io/sleep-hold-prev-"},
		"saved value unparsable": {withPrev(secret(ours, ours), "soon"), "gemaal.io/keep-until- gemaal.io/sleep-hold- gemaal.io/sleep-hold-prev-"},
		"mismatch left alone":    {withPrev(secret("20270101T000000Z", ours), future), "gemaal.io/sleep-hold- gemaal.io/sleep-hold-prev-"},
		"no marker, untouched":   {withPrev(secret(future, ""), future), ""},
	} {
		if got := strings.Join(devel.ReleaseLabels(tc.s, repairNow), " "); got != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, tc.want)
		}
	}

	// A mismatch must never touch keep-until, not even to restore.
	for _, l := range devel.ReleaseLabels(withPrev(secret("20270101T000000Z", ours), future), repairNow) {
		if strings.Contains(l, "keep-until") {
			t.Errorf("a mismatch writes %q", l)
		}
	}
}

func TestStatusShowsTheRealHold(t *testing.T) {
	const ours, theirs = "20261215T000000Z", "20270101T000000Z"

	for name, tc := range map[string]struct {
		in      []devel.ReleaseSecret
		value   string
		ourHold bool
	}{
		"none":                      {nil, "", false},
		"ours":                      {[]devel.ReleaseSecret{secret(ours, ours)}, ours, true},
		"a person's":                {[]devel.ReleaseSecret{secret(theirs, "")}, theirs, false},
		"newest wins":               {[]devel.ReleaseSecret{secret(ours, ours), secret(theirs, "")}, theirs, false},
		"ours is newer":             {[]devel.ReleaseSecret{secret(theirs, ""), secret(ours, ours), secret("", "")}, theirs, false},
		"unparsable":                {[]devel.ReleaseSecret{secret("soon", "")}, "soon", false},
		"parsable beats unparsable": {[]devel.ReleaseSecret{secret("soon", ""), secret(ours, ours)}, ours, true},
	} {
		value, isOurs := devel.NewestHold(tc.in)
		if value != tc.value || isOurs != tc.ourHold {
			t.Errorf("%s: got %q ours=%v, want %q ours=%v", name, value, isOurs, tc.value, tc.ourHold)
		}
	}

	r := devel.StatusReport{Lane: "l", Namespace: "n", Now: repairNow, Releases: []devel.Listed{{Name: "x", Status: "deployed", Updated: repairNow}}}

	r.Hold, r.HoldOurs = theirs, false
	if out := r.Render(); !strings.Contains(out, "somebody else's keep-until") || !strings.Contains(out, theirs) || strings.Contains(out, "hold       ours") {
		t.Errorf("a person's hold:\n%s", out)
	}

	r.Hold, r.HoldOurs = ours, true
	if out := r.Render(); !strings.Contains(out, "hold       ours") || !strings.Contains(out, ours) {
		t.Errorf("our hold:\n%s", out)
	}
}

// fakeKubectl puts a kubectl on PATH that records every invocation (one line
// of arguments each) and answers `get secrets` with the table. Not parallel:
// it changes the process's PATH.
func fakeKubectl(t *testing.T, table string) (calls func() []string) {
	t.Helper()

	dir := t.TempDir()
	log, tab := filepath.Join(dir, "calls"), filepath.Join(dir, "table")

	if err := os.WriteFile(tab, []byte(table), 0o600); err != nil {
		t.Fatal(err)
	}

	script := "#!/bin/sh\necho \"$*\" >> " + log + "\ncase \"$*\" in *\" get secrets \"*) cat " + tab + " ;; esac\n"
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil { //nolint:gosec // a test double
		t.Fatal(err)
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

func laneConfig(t *testing.T) devel.Config {
	t.Helper()

	n := lane(t, "emp-jsmit")

	return devel.Config{Namespace: "emp-jsmit", Lane: "emp-jsmit", Names: n, Release: n.Release}
}

// ownLaneConfig is laneConfig with a Cluster of the lane's own, the only mode
// in which the lane has a database Cluster to read, hibernate and wait for.
func ownLaneConfig(t *testing.T) devel.Config {
	t.Helper()

	n, err := devel.NewOwnClusterNames(devel.Component, "emp-jsmit")
	if err != nil {
		t.Fatal(err)
	}

	return devel.Config{Namespace: "emp-jsmit", Lane: "emp-jsmit", Names: n, Release: n.Release}
}

func secretRow(release string, version int, labels string) string {
	return "sh.helm.release.v1." + release + ".v" + string(rune('0'+version)) + "   helm.sh/release.v1   1   1d   " + labels + "name=" + release + ",owner=helm,version=" + string(rune('0'+version)) + "\n"
}

// The call site of Hold: ONE `kubectl label` per Secret carrying keep-until and
// the marker with the same value, UTC, truncated to the second, in gemaal's
// layout.
func TestHoldIsOneKubectlLabelWithBothLabels(t *testing.T) {
	c := laneConfig(t)
	calls := fakeKubectl(t, secretRow(c.Release, 3, "")+secretRow(c.DBRelease(), 1, "")+secretRow(c.AtoomDBRelease(), 1, "")+secretRow(c.InfraRelease(), 2, ""))

	before := time.Now().UTC().Truncate(time.Second)

	if err := devel.Hold(context.Background(), c, 2*time.Hour); err != nil {
		t.Fatal(err)
	}

	after := time.Now().UTC()

	var labels []string

	for _, call := range calls() {
		if strings.Contains(call, " label ") {
			labels = append(labels, call)
		}
	}

	if len(labels) != 4 {
		t.Fatalf("want one label call per release (the counters' database release too), got %d: %q", len(labels), labels)
	}

	if !strings.Contains(strings.Join(labels, "\n"), c.AtoomDBRelease()) {
		t.Errorf("the counters' database release is not held: %q", labels)
	}

	value := regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z$`)

	for _, call := range labels {
		fields := strings.Fields(call)

		var keep, marker string

		for _, f := range fields {
			switch {
			case strings.HasPrefix(f, devel.LabelKeepUntil+"="):
				keep = strings.TrimPrefix(f, devel.LabelKeepUntil+"=")
			case strings.HasPrefix(f, devel.LabelSleepHold+"="):
				marker = strings.TrimPrefix(f, devel.LabelSleepHold+"=")
			}
		}

		if keep == "" || keep != marker || !value.MatchString(keep) {
			t.Errorf("both labels with one value in gemaal's layout, got %q", call)
		}

		if !strings.Contains(call, " --overwrite") || !strings.Contains(call, " -n emp-jsmit label secret sh.helm.release.v1.") {
			t.Errorf("not an overwriting label of a release Secret in the lane's namespace: %q", call)
		}

		at, err := time.Parse(devel.KeepUntilLayout, keep)
		if err != nil || at.Before(before.Add(2*time.Hour)) || at.After(after.Add(2*time.Hour)) {
			t.Errorf("until %q (%v) is not now+2h in UTC to the second", keep, err)
		}

		if strings.Contains(call, devel.LabelSleepHoldPrev) {
			t.Errorf("nothing was extended, yet %q", call)
		}
	}
}

// A foreign hold the call extends is saved in the same invocation.
func TestHoldExtendingAForeignHoldSavesItInTheSameCall(t *testing.T) {
	c := laneConfig(t)
	t1 := time.Now().UTC().Add(time.Hour).Truncate(time.Second).Format(devel.KeepUntilLayout)
	calls := fakeKubectl(t, secretRow(c.Release, 3, devel.LabelKeepUntil+"="+t1+","))

	if err := devel.Hold(context.Background(), c, 2*time.Hour); err != nil {
		t.Fatal(err)
	}

	var n int

	for _, call := range calls() {
		if strings.Contains(call, " label ") {
			n++

			if !strings.Contains(call, devel.LabelSleepHoldPrev+"="+t1) {
				t.Errorf("T1 %s not saved: %q", t1, call)
			}
		}
	}

	if n != 1 {
		t.Errorf("%d label calls", n)
	}
}

// Release through kubectl: the foreign hold comes back, our labels go.
func TestReleaseRestoresTheForeignHoldThroughKubectl(t *testing.T) {
	c := laneConfig(t)
	ours := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Second).Format(devel.KeepUntilLayout)
	t1 := time.Now().UTC().Add(5 * time.Hour).Truncate(time.Second).Format(devel.KeepUntilLayout)

	calls := fakeKubectl(t, secretRow(c.Release, 3,
		devel.LabelKeepUntil+"="+ours+","+devel.LabelSleepHold+"="+ours+","+devel.LabelSleepHoldPrev+"="+t1+","))

	if err := devel.Release(context.Background(), c); err != nil {
		t.Fatal(err)
	}

	var got []string

	for _, call := range calls() {
		if strings.Contains(call, " label ") {
			got = append(got, call)
		}
	}

	if len(got) != 1 || !strings.Contains(got[0], "--overwrite "+devel.LabelKeepUntil+"="+t1) ||
		!strings.Contains(got[0], devel.LabelSleepHold+"-") || !strings.Contains(got[0], devel.LabelSleepHoldPrev+"-") {
		t.Errorf("%q", got)
	}
}

// helm may print warnings on stderr; the version is what stdout says.
func TestHelmVersionReadsStdoutOnly(t *testing.T) {
	dir := t.TempDir()

	write := func(body string) {
		t.Helper()

		if err := os.WriteFile(filepath.Join(dir, "helm"), []byte("#!/bin/sh\n"+body), 0o700); err != nil { //nolint:gosec // a test double
			t.Fatal(err)
		}
	}

	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	write("echo 'WARNING: Kubernetes configuration file is group-readable' >&2\necho v4.2.4\n")

	got, err := devel.HelmVersion(context.Background())
	if err != nil || got != "v4.2.4" {
		t.Fatalf("got %q, %v", got, err)
	}

	if major, err := devel.HelmMajor(got); err != nil || major != 4 {
		t.Errorf("major %d, %v", major, err)
	}

	write("echo 'Error: cannot reach the cluster' >&2\nexit 1\n")

	if _, err := devel.HelmVersion(context.Background()); err == nil || !strings.Contains(err.Error(), "cannot reach the cluster") {
		t.Errorf("stderr should be in the error: %v", err)
	}
}
