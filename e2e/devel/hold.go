package devel

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// THE HOLD. gemaal's sweeper expires a tenant (the lane's three releases) when
// the newest `updated` of its releases is older than the tier's TTL, and
// nothing in it reads the sleep annotations or the database's hibernation: a
// lane that sleeps overnight is deleted, data and all. The only things that
// spare a tenant are a claim Lease and a keep-until, and keep-until is the
// one a person's tooling can write (gemaal v0.27.0, pkg/engine):
//
//   - a LABEL, `gemaal.io/keep-until`, on the helm release Secret
//     (`sh.helm.release.v1.<release>.v<N>`, the owner=helm Secret);
//   - read from the newest revision of each release; per label the app
//     release's stamp wins over the infra release's over the database's;
//   - the value is a UTC time in the layout 20060102T150405Z (a label cannot
//     hold a colon), and a value that does not parse HOLDS the tenant;
//   - written with `kubectl label secret <name> --overwrite`.
//
// `sleep` stamps it on all three releases at now + SleepHold, before it
// scales anything. Until gemaal's engine sleeps idle employee lanes instead
// of deleting them (the platform owns that), that hold is the only reason a
// sleeping lane keeps its data, and only for as long as it lasts.
//
// A HELM UPGRADE CARRIES THE LABEL FORWARD. Helm 4 loads a release's Secret
// labels into release.Labels (pkg/storage/driver/secrets.go) and an upgrade
// writes the next revision with them merged (pkg/action/upgrade.go,
// mergeCustomLabels), so keep-until survives every upgrade, and a sleep that
// died after the hold must not leave it. Install therefore clears the hold
// explicitly (Release) once the application release is upgraded; the upgrade
// has by then refreshed `updated`, the TTL's clock. (`--labels
// gemaal.io/keep-until=null` would clear it in the upgrade, but a FIRST
// install stores the literal "null", which gemaal cannot parse and holds the
// tenant for.)
const (
	// LabelKeepUntil holds a tenant against the TTL sweep.
	LabelKeepUntil = LedgerDomain + "/keep-until"

	// LabelSleepHold marks a keep-until that THIS tooling wrote, and carries
	// the exact keep-until value it wrote. A bare marker would outlive a later
	// overwrite of keep-until by a person or by the engine, and clearing would
	// then remove THEIR hold; so a keep-until is ours only while it still
	// equals the marker. A mismatch is a stale marker: only the marker goes.
	// (A label value takes the layout's letters and digits as they are.)
	LabelSleepHold = LedgerDomain + "/sleep-hold"

	// KeepUntilLayout is gemaal's label-safe timestamp layout.
	KeepUntilLayout = "20060102T150405Z"

	// MaxHold is gemaal's Hold.Max, which only its Extend RPC enforces: a
	// hold longer than this is one gemaal would refuse to grant, so none is
	// written. Running `sleep` again renews the hold from then.
	MaxHold = 7 * 24 * time.Hour

	// DefaultSleepHold is an interim value, until the owner decides what
	// cleans up a lane that has been asleep for long.
	DefaultSleepHold = 7 * 24 * time.Hour

	// DefaultWakeHold is what `wake` leaves a woken lane: its releases'
	// `updated` is as old as the sleep, so without a grace the next sweep
	// would delete it the moment the hold is gone. It mirrors devel's
	// employee TTL; the next `just up` refreshes the real clock.
	DefaultWakeHold = 14 * time.Hour
)

var daysShape = regexp.MustCompile(`^([0-9]+)d$`)

// ParseHold reads a duration: Go's ("36h") or whole days ("7d"). It must be
// positive: a hold of nothing is no hold.
func ParseHold(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)

	var d time.Duration

	if m := daysShape.FindStringSubmatch(raw); m != nil {
		n, err := strconv.Atoi(m[1])
		if err != nil {
			return 0, fmt.Errorf("%q: %w", raw, err)
		}

		d = time.Duration(n) * 24 * time.Hour
	} else {
		var err error
		if d, err = time.ParseDuration(raw); err != nil {
			return 0, fmt.Errorf("%q is not a duration (36h, 7d): %w", raw, err)
		}
	}

	if d <= 0 {
		return 0, fmt.Errorf("%q must be positive", raw)
	}

	return d, nil
}

func holdFromEnv(env func(string) string, name string, def time.Duration) (time.Duration, error) {
	raw := strings.TrimSpace(env(name))
	if raw == "" {
		return def, nil
	}

	d, err := ParseHold(raw)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", name, err)
	}

	if d > MaxHold {
		return 0, fmt.Errorf("%s: %s is over 7d, the longest hold gemaal grants (its Hold.Max); run `just sleep` again to renew a hold", name, raw)
	}

	return d, nil
}

// KeepUntilValue is the label value for a hold ending at t.
func KeepUntilValue(t time.Time) string { return t.UTC().Format(KeepUntilLayout) }

// ReleaseSecret is the newest revision Secret of one release.
type ReleaseSecret struct {
	Release string
	Name    string
	Version int
	// KeepUntil is the label's current value, empty when absent.
	KeepUntil string
	// SleepHold is the marker's value (the keep-until it was written with),
	// empty when absent.
	SleepHold string
}

// NewestReleaseSecrets reads `kubectl get secrets --show-labels --no-headers`
// (name, type, data count, age, labels) and keeps, for each wanted release,
// the Secret with the highest revision: the one gemaal reads the ledger from.
// The table carries no release payload, which the JSON of a Secret would.
func NewestReleaseSecrets(table []byte, releases []string) ([]ReleaseSecret, error) {
	want := map[string]bool{}
	for _, r := range releases {
		want[r] = true
	}

	newest := map[string]ReleaseSecret{}

	for _, line := range strings.Split(string(table), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}

		if len(fields) < 5 {
			return nil, fmt.Errorf("parse the release Secrets: unexpected row %q", line)
		}

		labels := map[string]string{}

		for _, kv := range strings.Split(fields[len(fields)-1], ",") {
			if k, v, ok := strings.Cut(kv, "="); ok {
				labels[k] = v
			}
		}

		release := labels["name"]
		if !want[release] {
			continue
		}

		version, _ := strconv.Atoi(labels["version"])

		if cur, seen := newest[release]; !seen || version > cur.Version {
			newest[release] = ReleaseSecret{Release: release, Name: fields[0], Version: version, KeepUntil: labels[LabelKeepUntil], SleepHold: labels[LabelSleepHold]}
		}
	}

	out := make([]ReleaseSecret, 0, len(newest))
	for _, s := range newest {
		out = append(out, s)
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Release < out[j].Release })

	return out, nil
}

// OurHold reports whether the Secret's keep-until is the one this tooling
// wrote: the marker is present and still equals it. A keep-until without the
// marker, or that differs from it, is somebody's (a person's, or the engine's)
// and is left alone.
func (s ReleaseSecret) OurHold() bool { return s.SleepHold != "" && s.SleepHold == s.KeepUntil }

// StaleMarker reports a marker whose keep-until was overwritten or removed.
func (s ReleaseSecret) StaleMarker() bool { return s.SleepHold != "" && s.SleepHold != s.KeepUntil }

// PlanHold decides which Secrets get the hold until `until`: a Secret with no
// keep-until, or with our own, is written; somebody else's is never shortened
// (one at or after `until` is left), and one that does not parse is left,
// because gemaal holds on it as it is. A foreign hold that ends earlier is
// extended, and becomes ours.
func PlanHold(secrets []ReleaseSecret, until time.Time) []ReleaseSecret {
	var out []ReleaseSecret

	for _, s := range secrets {
		if s.KeepUntil != "" && !s.OurHold() {
			theirs, err := time.Parse(KeepUntilLayout, s.KeepUntil)
			if err != nil || !theirs.Before(until) {
				continue
			}
		}

		out = append(out, s)
	}

	return out
}

func releaseSecrets(ctx context.Context, c Config) ([]ReleaseSecret, error) {
	// Only this lane's three releases, and only the table: `-o json` would
	// bring every revision's release payload.
	selector := "owner=helm,name in (" + c.Release + "," + c.InfraRelease() + "," + c.DBRelease() + ")"

	out, err := kubectl(ctx, "-n", c.Namespace, "get", "secrets", "-l", selector, "--show-labels", "--no-headers").Output()
	if err != nil {
		return nil, fmt.Errorf("list the lane's release Secrets: %w", err)
	}

	return NewestReleaseSecrets(out, []string{c.Release, c.InfraRelease(), c.DBRelease()})
}

// Hold stamps keep-until = now + d, and the marker with the same value, on the
// newest revision of each of the lane's releases that PlanHold selects, so the
// platform's TTL sweep spares the lane until then. A longer hold somebody else
// put on a release stays.
func Hold(ctx context.Context, c Config, d time.Duration) error {
	secrets, err := releaseSecrets(ctx, c)
	if err != nil {
		return err
	}

	if len(secrets) == 0 {
		return fmt.Errorf("lane %s has no release Secrets in %s to hold", c.Lane, c.Namespace)
	}

	at := time.Now().Add(d)
	until := KeepUntilValue(at)

	step("holding %s against the TTL sweep until %s", c.Lane, until)

	for _, s := range PlanHold(secrets, at.UTC().Truncate(time.Second)) {
		if out, err := output(kubectl(ctx, "-n", c.Namespace, "label", "secret", s.Name, "--overwrite", LabelKeepUntil+"="+until, LabelSleepHold+"="+until)); err != nil {
			return fmt.Errorf("hold %s: %w: %s", s.Release, err, out)
		}
	}

	return nil
}

// ReleaseLabels are the `kubectl label` removals Release makes on a Secret:
// keep-until and the marker when the keep-until is still ours, only the marker
// when it is stale, nothing otherwise.
func ReleaseLabels(s ReleaseSecret) []string {
	switch {
	case s.OurHold():
		return []string{LabelKeepUntil + "-", LabelSleepHold + "-"}
	case s.StaleMarker():
		return []string{LabelSleepHold + "-"}
	default:
		return nil
	}
}

// Release removes the hold this tooling wrote, and its marker, from every
// release of the lane whose keep-until still equals the marker. Where it does
// not (somebody overwrote it) only the stale marker goes; the keep-until
// stays. A keep-until with no marker is not touched.
func Release(ctx context.Context, c Config) error {
	secrets, err := releaseSecrets(ctx, c)
	if err != nil {
		return err
	}

	for _, s := range secrets {
		labels := ReleaseLabels(s)
		if len(labels) == 0 {
			continue
		}

		if out, err := output(kubectl(ctx, append([]string{"-n", c.Namespace, "label", "secret", s.Name}, labels...)...)); err != nil {
			return fmt.Errorf("release the hold of %s: %w: %s", s.Release, err, out)
		}
	}

	return nil
}
