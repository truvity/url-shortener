package devel

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Components are the Deployments a lane runs, <release>-<component>.
var Components = []string{"redirect", "urls", "web", "stat", "log"}

// THE INTERIM SLEEP. An idle person's lane sleeps (every workload scaled to
// zero, the database hibernated, the data kept) and wakes on `just wake`. The
// sibling `gemaalctl sleep` / `gemaalctl wake` do the same for the platform;
// until a release of gemaal carries them this is plain kubectl on the lane's
// own objects and uses the same annotation, so the two interoperate.
//
// A SLEEP DOES NOT, BY ITSELF, KEEP THE DATA. gemaal's TTL sweep reads
// neither the annotation nor the hibernation; it deletes a lane whose
// releases were last updated longer ago than the tier's TTL. Sleep therefore
// stamps a keep-until hold (hold.go) first, and the data survives only as
// long as the hold. Until the platform's engine sleeps idle employee lanes
// instead of deleting them, that hold is the whole protection.
//
// TODO: replace Sleep and Wake with `gemaalctl sleep` / `gemaalctl wake`
// once released, and keep this file's Status and the replicas annotation
// contract.

// Workload is a Deployment or StatefulSet of the lane.
type Workload struct {
	Kind     string // "deployment" or "statefulset"
	Name     string
	Replicas int
	Ready    int
	// Saved is the replicas-before-sleep annotation, empty when absent.
	Saved string
	// What a rollout is judged by (see RolledOut): metadata.generation and
	// the status's observedGeneration, replicas, updatedReplicas and
	// availableReplicas.
	Generation         int
	ObservedGeneration int
	Updated            int
	Total              int
	Available          int
	// StatefulSet only: spec.updateStrategy.type ("RollingUpdate" when the
	// field is absent, the API's default) and rollingUpdate.partition, and the
	// status's currentRevision and updateRevision.
	UpdateStrategy  string
	Partition       int
	CurrentRevision string
	UpdateRevision  string
	// DeadlineExceeded is a Deployment's Progressing condition being False
	// with the reason ProgressDeadlineExceeded: the rollout has failed.
	DeadlineExceeded bool
}

// Ref is the kubectl reference of the workload.
func (w Workload) Ref() string { return w.Kind + "/" + w.Name }

// ParseWorkloads reads `kubectl get deployments,statefulsets -o json`.
func ParseWorkloads(data []byte) ([]Workload, error) {
	var list struct {
		Items []struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name        string            `json:"name"`
				Generation  int               `json:"generation"`
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
			Spec struct {
				Replicas       *int `json:"replicas"`
				UpdateStrategy struct {
					Type          string `json:"type"`
					RollingUpdate struct {
						Partition int `json:"partition"`
					} `json:"rollingUpdate"`
				} `json:"updateStrategy"`
			} `json:"spec"`
			Status struct {
				ObservedGeneration int    `json:"observedGeneration"`
				Replicas           int    `json:"replicas"`
				UpdatedReplicas    int    `json:"updatedReplicas"`
				ReadyReplicas      int    `json:"readyReplicas"`
				AvailableReplicas  int    `json:"availableReplicas"`
				CurrentRevision    string `json:"currentRevision"`
				UpdateRevision     string `json:"updateRevision"`
				Conditions         []struct {
					Type   string `json:"type"`
					Status string `json:"status"`
					Reason string `json:"reason"`
				} `json:"conditions"`
			} `json:"status"`
		} `json:"items"`
	}

	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("parse the workload list: %w", err)
	}

	out := make([]Workload, 0, len(list.Items))

	for _, it := range list.Items {
		replicas := 1 // the API's default when the field is absent

		if it.Spec.Replicas != nil {
			replicas = *it.Spec.Replicas
		}

		strategy := it.Spec.UpdateStrategy.Type
		if strategy == "" {
			strategy = "RollingUpdate"
		}

		var exceeded bool

		for _, cond := range it.Status.Conditions {
			if cond.Type == "Progressing" && cond.Status == "False" && cond.Reason == "ProgressDeadlineExceeded" {
				exceeded = true
			}
		}

		out = append(out, Workload{
			Kind:     strings.ToLower(it.Kind),
			Name:     it.Metadata.Name,
			Replicas: replicas,
			Ready:    it.Status.ReadyReplicas,
			Saved:    it.Metadata.Annotations[AnnotationReplicasBeforeSleep],

			Generation:         it.Metadata.Generation,
			ObservedGeneration: it.Status.ObservedGeneration,
			Updated:            it.Status.UpdatedReplicas,
			Total:              it.Status.Replicas,
			Available:          it.Status.AvailableReplicas,

			UpdateStrategy:   strategy,
			Partition:        it.Spec.UpdateStrategy.RollingUpdate.Partition,
			CurrentRevision:  it.Status.CurrentRevision,
			UpdateRevision:   it.Status.UpdateRevision,
			DeadlineExceeded: exceeded,
		})
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Ref() < out[j].Ref() })

	return out, nil
}

// Action is one step of putting a workload to sleep or waking it: record or
// clear the annotation, and scale.
type Action struct {
	Workload Workload
	// Annotate is the annotation value to set; empty with Clear true removes it.
	Annotate string
	Clear    bool
	// Scale is the replica count to scale to.
	Scale int
}

// SleepActions plans a sleep: every workload that is running is annotated
// with its count and scaled to zero. One already at zero is left alone (its
// annotation, if any, is the count to restore: a second sleep must not
// overwrite it with 0).
func SleepActions(ws []Workload) []Action {
	var out []Action

	for _, w := range ws {
		if w.Replicas > 0 {
			out = append(out, Action{Workload: w, Annotate: strconv.Itoa(w.Replicas), Scale: 0})
		}
	}

	return out
}

// WakeActions plans a wake: every workload with the annotation is scaled back
// to the recorded count and the annotation removed. A value that is not a
// count is an error, not a guess.
func WakeActions(ws []Workload) ([]Action, error) {
	var out []Action

	for _, w := range ws {
		if w.Saved == "" {
			continue
		}

		n, err := strconv.Atoi(w.Saved)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("%s: annotation %s=%q is not a replica count", w.Ref(), AnnotationReplicasBeforeSleep, w.Saved)
		}

		out = append(out, Action{Workload: w, Clear: true, Scale: n})
	}

	return out, nil
}

// DatabaseState is what the lane's Cluster says.
type DatabaseState struct {
	Exists     bool
	Hibernated bool
	// Ready is the Cluster's Ready condition being True.
	Ready   bool
	Phase   string
	Created time.Time
}

// ParseDatabase reads a Cluster as JSON; an empty document is "not there".
func ParseDatabase(data []byte) (DatabaseState, error) {
	if strings.TrimSpace(string(data)) == "" {
		return DatabaseState{}, nil
	}

	var cl struct {
		Metadata struct {
			Annotations       map[string]string `json:"annotations"`
			CreationTimestamp time.Time         `json:"creationTimestamp"`
		} `json:"metadata"`
		Status struct {
			Phase      string `json:"phase"`
			Conditions []struct {
				Type   string `json:"type"`
				Status string `json:"status"`
			} `json:"conditions"`
		} `json:"status"`
	}

	if err := json.Unmarshal(data, &cl); err != nil {
		return DatabaseState{}, fmt.Errorf("parse the Cluster: %w", err)
	}

	var ready bool

	for _, cond := range cl.Status.Conditions {
		if cond.Type == "Ready" {
			ready = cond.Status == "True"
		}
	}

	return DatabaseState{
		Exists:     true,
		Hibernated: cl.Metadata.Annotations[AnnotationHibernation] == "on",
		Ready:      ready,
		Phase:      cl.Status.Phase,
		Created:    cl.Metadata.CreationTimestamp,
	}, nil
}

func workloads(ctx context.Context, c Config) ([]Workload, error) {
	out, err := kubectl(ctx, "-n", c.Namespace, "get", "deployments,statefulsets", "-l", c.Names.Selector(), "-o", "json").Output()
	if err != nil {
		return nil, fmt.Errorf("list the lane's workloads: %w", err)
	}

	return ParseWorkloads(out)
}

// database reads the lane's own Cluster. On the shared test Cluster there is
// none: the Cluster is the platform's and many lanes' (sleep must not
// hibernate it, wake and install must not wait for it), so the lane has no
// database state to read or change.
func database(ctx context.Context, c Config) (DatabaseState, error) {
	if !c.OwnCluster() {
		return DatabaseState{}, nil
	}

	out, err := kubectl(ctx, "-n", c.Namespace, "get", "cluster.postgresql.cnpg.io/"+c.Cluster(), "--ignore-not-found", "-o", "json").Output()
	if err != nil {
		return DatabaseState{}, fmt.Errorf("read the database Cluster: %w", err)
	}

	return ParseDatabase(out)
}

func apply(ctx context.Context, c Config, actions []Action) error {
	for _, a := range actions {
		ref := a.Workload.Ref()

		// Record before scaling: a sleep that dies between the two leaves a
		// count to restore, never a lane that lost it.
		if a.Annotate != "" {
			if out, err := output(kubectl(ctx, "-n", c.Namespace, "annotate", ref, AnnotationReplicasBeforeSleep+"="+a.Annotate, "--overwrite")); err != nil {
				return fmt.Errorf("annotate %s: %w: %s", ref, err, out)
			}
		}

		// `kubectl scale` goes through the workload's scale subresource.
		if out, err := output(kubectl(ctx, "-n", c.Namespace, "scale", ref, "--replicas="+strconv.Itoa(a.Scale))); err != nil {
			return fmt.Errorf("scale %s: %w: %s", ref, err, out)
		}

		if a.Clear {
			if out, err := output(kubectl(ctx, "-n", c.Namespace, "annotate", ref, AnnotationReplicasBeforeSleep+"-")); err != nil {
				return fmt.Errorf("clear the annotation of %s: %w: %s", ref, err, out)
			}
		}
	}

	return nil
}

// Sleep holds the lane against the platform's TTL sweep (keep-until, for
// SleepHold), scales its workloads to zero (the count kept in the
// replicas-before-sleep annotation) and hibernates its database Cluster, when
// the lane has one of its own (on the shared test Cluster the lane's data just
// stays in it). The
// hold goes first: a sleep that dies half way must not leave an idle lane
// that the sweep may take. A lane already asleep stays so, and its hold is
// renewed.
func Sleep(ctx context.Context, c Config) error {
	ws, err := workloads(ctx, c)
	if err != nil {
		return err
	}

	db, err := database(ctx, c)
	if err != nil {
		return err
	}

	if len(ws) == 0 && !db.Exists {
		return fmt.Errorf("lane %s has no install in %s: nothing to put to sleep", c.Lane, c.Namespace)
	}

	hold := c.SleepHold
	if hold <= 0 {
		hold = DefaultSleepHold
	}

	if err := Hold(ctx, c, hold); err != nil {
		return err
	}

	step("scaling %d workload(s) of %s to zero", len(SleepActions(ws)), c.Lane)

	if err := apply(ctx, c, SleepActions(ws)); err != nil {
		return err
	}

	if db.Exists && !db.Hibernated {
		step("hibernating the database %s", c.Cluster())

		if out, err := output(kubectl(ctx, "-n", c.Namespace, "annotate", "cluster.postgresql.cnpg.io/"+c.Cluster(), AnnotationHibernation+"=on", "--overwrite")); err != nil {
			return fmt.Errorf("hibernate %s: %w: %s", c.Cluster(), err, out)
		}
	}

	return nil
}

// Wake undoes Sleep: the database first (and a wait for it), then every
// workload back to its recorded count, and the sleep's long hold is replaced
// by WakeHold, a grace to work in: the lane's releases were last updated
// before it slept, so without the grace the next sweep would take it at once.
// A lane that is awake, or has no install, is left alone.
func Wake(ctx context.Context, c Config) error {
	db, err := database(ctx, c)
	if err != nil {
		return err
	}

	ws, err := workloads(ctx, c)
	if err != nil {
		return err
	}

	wasAsleep := Asleep(ws, db)

	if db.Hibernated {
		step("waking the database %s", c.Cluster())

		// Removed, not set to off: the Cluster is as if never hibernated.
		if out, err := output(kubectl(ctx, "-n", c.Namespace, "annotate", "cluster.postgresql.cnpg.io/"+c.Cluster(), AnnotationHibernation+"-")); err != nil {
			return fmt.Errorf("wake %s: %w: %s", c.Cluster(), err, out)
		}

		if err := waitDatabase(ctx, c, clusterTimeout, pollInterval); err != nil {
			return fmt.Errorf("the database did not become ready: %w", err)
		}
	}

	actions, err := WakeActions(ws)
	if err != nil {
		return err
	}

	if len(actions) > 0 {
		step("scaling %d workload(s) of %s back up", len(actions), c.Lane)
	}

	if err := apply(ctx, c, actions); err != nil {
		return err
	}

	for _, a := range actions {
		if a.Scale == 0 {
			continue
		}

		if err := waitRollout(ctx, c, a.Workload.Ref(), clusterTimeout, pollInterval); err != nil {
			return fmt.Errorf("%s did not come back: %w", a.Workload.Ref(), err)
		}
	}

	if !wasAsleep {
		return nil
	}

	grace := c.WakeHold
	if grace <= 0 {
		grace = DefaultWakeHold
	}

	// A grace that could not be written must not fail a wake, or an `up`
	// that begins with one: the lane is awake, which is what was asked.
	if err := Hold(ctx, c, grace); err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not leave the lane a grace against the TTL sweep: %v\n", err)
	}

	return nil
}

// Asleep reports whether any part of the lane is put to sleep.
func Asleep(ws []Workload, db DatabaseState) bool {
	if db.Hibernated {
		return true
	}

	for _, w := range ws {
		if w.Saved != "" {
			return true
		}
	}

	return false
}

// CheckInstalled is the precondition of `test`: the lane's four releases
// are deployed and nothing of it sleeps. It says what to run otherwise.
func CheckInstalled(listed []Listed, n Names, namespace string, asleep bool) error {
	have := map[string]string{}
	for _, r := range listed {
		have[r.Name] = r.Status
	}

	var problems []string

	for _, name := range []string{n.Infra, n.DB, n.AtoomDB, n.Release} {
		switch status, ok := have[name]; {
		case !ok:
			problems = append(problems, name+" is not installed")
		case status != "deployed":
			problems = append(problems, name+" is "+status)
		}
	}

	if len(problems) > 0 {
		return fmt.Errorf("lane %s has no working install in %s (%s): run `just up` (it also repairs a half-finished release)", n.Lane, namespace, strings.Join(problems, "; "))
	}

	if asleep {
		return fmt.Errorf("lane %s in %s is asleep: run `just wake`", n.Lane, namespace)
	}

	return nil
}

// Require checks the lane has an install the suite can run against.
func Require(ctx context.Context, c Config) error {
	listed, err := listReleases(ctx, c.Namespace)
	if err != nil {
		return err
	}

	ws, err := workloads(ctx, c)
	if err != nil {
		return err
	}

	db, err := database(ctx, c)
	if err != nil {
		return err
	}

	return CheckInstalled(listed, c.Names, c.Namespace, Asleep(ws, db))
}

// Reset clears the lane's data and keeps its infrastructure release (the
// stream, and in own-Cluster mode the database Cluster): the application and the database
// releases are recycled, so the database is dropped (reclaim delete) and made
// again empty, and the migration runs again. It needs the packaged charts, as
// Install does.
func Reset(ctx context.Context, c Config) error {
	appTgz, _, err := ChartTgzs(c.ChartsDir)
	if err != nil {
		return err
	}

	c = c.WithHelmFlags(ctx)

	if err := Wake(ctx, c); err != nil {
		return err
	}

	for _, release := range []string{c.Release, c.AtoomDBRelease(), c.DBRelease()} {
		step("uninstalling %s", release)

		if out, err := output(helm(ctx, uninstallArgs(c, release)...)); err != nil {
			return fmt.Errorf("helm uninstall %s: %w: %s", release, err, out)
		}
	}

	step("database release %s", c.DBRelease())

	if err := helmInstall(ctx, c, c.DBRelease(), CNPGDatabaseChart, CNPGDatabaseVersion, c.DBSet()); err != nil {
		Diagnose(ctx, c)

		return err
	}

	step("counters' database release %s", c.AtoomDBRelease())

	if err := helmInstall(ctx, c, c.AtoomDBRelease(), CNPGDatabaseChart, CNPGDatabaseVersion, c.AtoomDBSet()); err != nil {
		Diagnose(ctx, c)

		return err
	}

	step("application release %s", c.Release)

	if err := helmInstall(ctx, c, c.Release, appTgz, "", c.AppSet()); err != nil {
		Diagnose(ctx, c)

		return err
	}

	releaseHold(ctx, c)

	return nil
}

// Logs prints the lane's pod logs: one component's Deployment, or every pod
// of the application release. Read only.
func Logs(ctx context.Context, c Config, component string, follow bool) error {
	args := []string{"-n", c.Namespace, "logs", "--tail=200", "--prefix", "--ignore-errors"}

	if component == "" {
		args = append(args, "-l", "app.kubernetes.io/instance="+c.Release, "--all-containers", "--max-log-requests=10")
	} else {
		known := false

		for _, k := range Components {
			known = known || k == component
		}

		if !known {
			return fmt.Errorf("unknown component %q: one of %s", component, strings.Join(Components, ", "))
		}

		args = append(args, "deployment/"+c.Release+"-"+component, "--all-containers")
	}

	if follow {
		args = append(args, "-f")
	}

	cmd := kubectl(ctx, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	return cmd.Run()
}

// StatusReport is what `status` prints, gathered read only.
type StatusReport struct {
	Lane      string
	Namespace string
	Host      string
	Releases  []Listed
	Workloads []Workload
	Database  DatabaseState
	// Hold is the newest keep-until on the lane's releases, if any, whoever
	// set it; HoldOurs says whether `sleep` or `wake` did.
	Hold     string
	HoldOurs bool
	Now      time.Time
}

// Status gathers and prints the lane's state: lane, namespace, releases,
// readiness and age. Nothing is written to the cluster.
func Status(ctx context.Context, c Config, w io.Writer) error {
	listed, err := listReleases(ctx, c.Namespace)
	if err != nil {
		return err
	}

	ws, err := workloads(ctx, c)
	if err != nil {
		return err
	}

	db, err := database(ctx, c)
	if err != nil {
		return err
	}

	r := StatusReport{Lane: c.Lane, Namespace: c.Namespace, Workloads: ws, Database: db, Now: time.Now()}

	if c.InstallsDomain != "" {
		r.Host = c.Host()
	}

	for _, l := range listed {
		switch l.Name {
		case c.Release, c.DBRelease(), c.AtoomDBRelease(), c.InfraRelease():
			r.Releases = append(r.Releases, l)
		}
	}

	if secrets, err := releaseSecrets(ctx, c); err == nil {
		r.Hold, r.HoldOurs = NewestHold(secrets)
	}

	_, err = io.WriteString(w, r.Render())

	return err
}

// Render lays the report out for a person.
func (r StatusReport) Render() string {
	var b strings.Builder

	state := "awake"
	if Asleep(r.Workloads, r.Database) {
		state = "asleep (run `just wake`)"
	}

	if len(r.Releases) == 0 {
		state = "not installed (run `just up`)"
	}

	fmt.Fprintf(&b, "lane       %s\nnamespace  %s\n", r.Lane, r.Namespace)

	if r.Host != "" {
		fmt.Fprintf(&b, "host       https://%s\n", r.Host)
	}

	fmt.Fprintf(&b, "state      %s\n", state)

	switch {
	case r.Hold != "" && r.HoldOurs:
		fmt.Fprintf(&b, "hold       ours (sleep or wake), against the platform's TTL sweep until %s (UTC)\n", r.Hold)
	case r.Hold != "":
		fmt.Fprintf(&b, "hold       somebody else's keep-until, against the platform's TTL sweep until %s (UTC); not set by this tooling\n", r.Hold)
	}

	if len(r.Releases) > 0 {
		b.WriteString("\nreleases\n")

		for _, l := range r.Releases {
			fmt.Fprintf(&b, "  %-40s %-10s rev %-3s %-28s updated %s ago\n", l.Name, l.Status, l.Revision, l.Chart, age(r.Now.Sub(l.Updated)))
		}
	}

	if len(r.Workloads) > 0 {
		b.WriteString("\nworkloads\n")

		for _, w := range r.Workloads {
			note := ""
			if w.Saved != "" {
				note = "  (asleep, was " + w.Saved + ")"
			}

			fmt.Fprintf(&b, "  %-52s %d/%d ready%s\n", w.Ref(), w.Ready, w.Replicas, note)
		}
	}

	if r.Database.Exists {
		phase := r.Database.Phase
		if r.Database.Hibernated {
			phase = "hibernated (data kept)"
		}

		fmt.Fprintf(&b, "\ndatabase   %s, created %s ago\n", phase, age(r.Now.Sub(r.Database.Created)))
	}

	return b.String()
}

// age is a duration as a person reads it: 3h12m, 2d4h, 40s.
func age(d time.Duration) string {
	switch {
	case d < 0:
		return "0s"
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh%dm", int(d.Hours()), int(d.Minutes())%60)
	default:
		return fmt.Sprintf("%dd%dh", int(d.Hours())/24, int(d.Hours())%24)
	}
}
