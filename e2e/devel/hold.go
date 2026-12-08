package devel

import (
	"context"
	"encoding/json"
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
// of deleting them (the platform's INF-2365), that hold is the only reason a
// sleeping lane keeps its data, and only for as long as it lasts.
//
// A helm upgrade writes a new revision Secret from the release's own labels,
// so the hold does not survive `just up`, which is what is wanted: the
// upgrade also refreshes `updated`, the TTL's clock.
const (
	// LabelKeepUntil holds a tenant against the TTL sweep.
	LabelKeepUntil = LedgerDomain + "/keep-until"

	// KeepUntilLayout is gemaal's label-safe timestamp layout.
	KeepUntilLayout = "20060102T150405Z"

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
}

// NewestReleaseSecrets reads `kubectl get secrets -l owner=helm -o json` and
// keeps, for each wanted release, the Secret with the highest revision: the
// one gemaal reads the ledger from.
func NewestReleaseSecrets(data []byte, releases []string) ([]ReleaseSecret, error) {
	var list struct {
		Items []struct {
			Metadata struct {
				Name   string            `json:"name"`
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
		} `json:"items"`
	}

	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("parse the release Secrets: %w", err)
	}

	want := map[string]bool{}
	for _, r := range releases {
		want[r] = true
	}

	newest := map[string]ReleaseSecret{}

	for _, it := range list.Items {
		release := it.Metadata.Labels["name"]
		if !want[release] {
			continue
		}

		version, _ := strconv.Atoi(it.Metadata.Labels["version"])

		if cur, seen := newest[release]; !seen || version > cur.Version {
			newest[release] = ReleaseSecret{Release: release, Name: it.Metadata.Name, Version: version, KeepUntil: it.Metadata.Labels[LabelKeepUntil]}
		}
	}

	out := make([]ReleaseSecret, 0, len(newest))
	for _, s := range newest {
		out = append(out, s)
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Release < out[j].Release })

	return out, nil
}

func releaseSecrets(ctx context.Context, c Config) ([]ReleaseSecret, error) {
	out, err := kubectl(ctx, "-n", c.Namespace, "get", "secrets", "-l", "owner=helm", "-o", "json").Output()
	if err != nil {
		return nil, fmt.Errorf("list the lane's release Secrets: %w", err)
	}

	return NewestReleaseSecrets(out, []string{c.Release, c.InfraRelease(), c.DBRelease()})
}

// Hold stamps keep-until = now + d on the newest revision of each of the
// lane's releases, so the platform's TTL sweep spares the lane until then.
func Hold(ctx context.Context, c Config, d time.Duration) error {
	secrets, err := releaseSecrets(ctx, c)
	if err != nil {
		return err
	}

	if len(secrets) == 0 {
		return fmt.Errorf("lane %s has no release Secrets in %s to hold", c.Lane, c.Namespace)
	}

	until := KeepUntilValue(time.Now().Add(d))

	step("holding %s against the TTL sweep until %s", c.Lane, until)

	for _, s := range secrets {
		if out, err := output(kubectl(ctx, "-n", c.Namespace, "label", "secret", s.Name, "--overwrite", LabelKeepUntil+"="+until)); err != nil {
			return fmt.Errorf("hold %s: %w: %s", s.Release, err, out)
		}
	}

	return nil
}

// Release removes the hold from every release of the lane that carries one.
func Release(ctx context.Context, c Config) error {
	secrets, err := releaseSecrets(ctx, c)
	if err != nil {
		return err
	}

	for _, s := range secrets {
		if s.KeepUntil == "" {
			continue
		}

		if out, err := output(kubectl(ctx, "-n", c.Namespace, "label", "secret", s.Name, LabelKeepUntil+"-")); err != nil {
			return fmt.Errorf("release the hold of %s: %w: %s", s.Release, err, out)
		}
	}

	return nil
}
