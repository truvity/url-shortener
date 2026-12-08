package devel

import (
	"context"
	"fmt"
	"time"
)

// WHY THE LANE POLLS INSTEAD OF `kubectl wait` / `kubectl rollout status`.
// Both of them WATCH, and the role the e2e suite runs as is granted get and
// list on the lane's objects, not watch. Every wait here is therefore a bounded
// poll of a plain `get`: the same question, asked again every pollInterval
// until it is answered yes or the timeout passes.

// Timeouts and the poll period.
const (
	// clusterTimeout bounds the wait for a database Cluster to be Ready and for
	// a scaled-up workload to be rolled out.
	clusterTimeout = 10 * time.Minute
	// pollInterval is the period of a poll.
	pollInterval = 3 * time.Second
	// pollErrorsAllowed is how many consecutive failed `get`s a poll rides
	// out (a blip of the API server) before it gives up with the error.
	pollErrorsAllowed = 3
)

// checkFunc asks one question of the cluster: done, a short account of where
// it stands (for the timeout message), or an error when the question could not
// be asked.
type checkFunc func(ctx context.Context) (done bool, status string, err error)

// waitFor calls check every interval until it reports done, for at most
// timeout. A timeout names what was waited for, how long, and the last status;
// a check that fails pollErrorsAllowed times in a row ends the wait with that
// error.
func waitFor(ctx context.Context, what string, timeout, interval time.Duration, check checkFunc) error {
	deadline := time.Now().Add(timeout)

	var (
		last   string
		failed int
	)

	for {
		done, status, err := check(ctx)

		switch {
		case err != nil:
			failed++
			last = err.Error()

			if failed >= pollErrorsAllowed {
				return fmt.Errorf("%s: %d failed reads in a row: %w", what, failed, err)
			}
		case done:
			return nil
		default:
			failed = 0
			last = status
		}

		if err := ctx.Err(); err != nil {
			return err
		}

		if !time.Now().Add(interval).Before(deadline) {
			return fmt.Errorf("%s: not ready after %s: %s", what, timeout, last)
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}

// DatabaseReady reports whether the Cluster is up (its Ready condition is
// True) and, if not, where it stands.
func DatabaseReady(db DatabaseState) (bool, string) {
	switch {
	case !db.Exists:
		return false, "the Cluster does not exist yet"
	case db.Ready:
		return true, ""
	case db.Phase != "":
		return false, "phase: " + db.Phase
	default:
		return false, "no Ready condition yet"
	}
}

// RolledOut reports whether a workload has finished rolling out its current
// spec, as `kubectl rollout status` decides it: the controller has seen the
// latest generation, every replica is updated, no old one is left, and all are
// ready. When it has not, it says what is missing.
func RolledOut(w Workload) (bool, string) {
	switch {
	case w.ObservedGeneration < w.Generation:
		return false, "the controller has not yet seen the latest spec"
	case w.Updated < w.Replicas:
		return false, fmt.Sprintf("%d of %d replicas updated", w.Updated, w.Replicas)
	case w.Total > w.Updated:
		return false, fmt.Sprintf("%d old replica(s) still terminating", w.Total-w.Updated)
	case w.Ready < w.Replicas:
		return false, fmt.Sprintf("%d of %d replicas ready", w.Ready, w.Replicas)
	}

	return true, ""
}

// waitDatabase waits for the lane's Cluster to be Ready, by polling `get`.
func waitDatabase(ctx context.Context, c Config, timeout, interval time.Duration) error {
	return waitFor(ctx, "the database "+c.Cluster(), timeout, interval, func(ctx context.Context) (bool, string, error) {
		db, err := database(ctx, c)
		if err != nil {
			return false, "", err
		}

		done, status := DatabaseReady(db)

		return done, status, nil
	})
}

// waitRollout waits for one workload of the lane to be rolled out, by polling
// `get` of the lane's workloads.
func waitRollout(ctx context.Context, c Config, ref string, timeout, interval time.Duration) error {
	return waitFor(ctx, ref, timeout, interval, func(ctx context.Context) (bool, string, error) {
		ws, err := workloads(ctx, c)
		if err != nil {
			return false, "", err
		}

		for _, w := range ws {
			if w.Ref() == ref {
				done, status := RolledOut(w)

				return done, status, nil
			}
		}

		return false, "not found", nil
	})
}
