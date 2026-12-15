package devel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
)

// THE LANE. An install belongs to a lane, and the lane is the unit everything
// else hangs on: `ci-<GITHUB_RUN_ID>` for a CI run (no attempt suffix: a
// re-run reuses its lane), `emp-<slug>` for a person (the slug is the one in
// the `emp:{slug}` group of the person's cluster token, as gemaal's harness
// reads it). The lane is the same in every release name, the database's
// name, the public host's label (on the shared test Cluster the host is
// exactly the lane under the installs domain, see HostLabelOf) and the gemaal
// ledger's execution id, so that one string finds everything that belongs to
// it.
//
// The component is the product's short token, in ONE place: this constant.
// The grants Job of the platform's database release is named
// <cluster>-<component>-<lane>-grants and must fit a 63-byte label. With c
// the component's length and l the lane's, that name is 2c+2l+19 bytes, so
// c+l <= 22: the product's full name (c=13) leaves 9 bytes for the lane,
// less than a CI lane (14); `us` (c=2) leaves 20.
//
// The lane has a second database release, for the quota counters. It is a
// database release like the first, so it is named <slot>-<lane>-db, the one
// shape of a lane's database releases (gemaal's pkg/lane groups a lane by it),
// with the slot component the platform gives the counters' database,
// AtoomComponent: url-shortener-atom-<lane>-db, the database
// url_shortener_atom_<lane>. Its component is long (c=18), and its grants Job
// is the longest name of the lane. In the shared test Cluster (test-pg) that
// Job is l+34 bytes, so gemaal's longest lane (16) fits with 13 bytes to
// spare. In a Cluster of the lane's own (E2E_OWN_CLUSTER,
// <component>-<lane>-infra-pg, l+12 bytes) it is 2l+39 bytes, so a lane is 12
// bytes at most there: NewNames holds a lane to the shared budget,
// NewOwnClusterNames to the narrower one. The short application component is
// a documented exception to the platform's database naming
// (url_shortener_<lane>), see docs/integration-testing.md.
const (
	// Component is the product's short token in every name of a lane.
	Component = "us"

	// AtoomComponent is the slot component of the second database release: the
	// database of the quota counters, url_shortener_atom_<lane>, with its own
	// roles. It is also the release's name (<AtoomComponent>-<lane>-db), the
	// platform's name for this database (the infra chart's cnpg-database-atom),
	// so the one token names them all.
	AtoomComponent = "url-shortener-atom"

	// LedgerDomain prefixes gemaal's ledger labels (gemaal pkg/harness).
	LedgerDomain = "gemaal.io"

	// LabelExecutionID attributes a release to its lane in the ledger.
	LabelExecutionID = LedgerDomain + "/execution-id"

	// LabelTTL is the optional time-to-live from last activity.
	LabelTTL = LedgerDomain + "/ttl"

	// AnnotationReplicasBeforeSleep records a workload's replica count while
	// its lane sleeps; gemaalctl sleep/wake use the same annotation.
	AnnotationReplicasBeforeSleep = LedgerDomain + "/replicas-before-sleep"

	// AnnotationHibernation is CloudNativePG's hibernation switch on a Cluster.
	AnnotationHibernation = "cnpg.io/hibernation"

	ciLanePrefix       = "ci-"
	employeeLanePrefix = "emp-"

	// employeeGroupPrefix marks the per-person group in a cluster token.
	employeeGroupPrefix = "emp:"

	// Kubernetes' bounds: a label value or a Job name is 63 bytes, a Helm
	// release 53 (and the infra release adds "-infra"), and the charts' own
	// installName 40.
	maxLabel       = 63
	maxHelmRelease = 53
	maxInstallName = 40
)

var (
	laneShape = regexp.MustCompile(`^[a-z][a-z0-9-]*[a-z0-9]$`)
	slugShape = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	digits    = regexp.MustCompile(`^[0-9]+$`)
)

// Names is everything derived from (component, lane). It is the only place a
// name of a lane is built; the rest of the package reads these fields.
type Names struct {
	Component string
	Lane      string

	// Release is the application release, <component>-<lane>; Infra and DB
	// are its companions <release>-infra and <release>-db. AtoomDB is the
	// database release of the quota counters, url-shortener-atom-<lane>-db:
	// like DB it is <slot>-<lane>-db, the shape gemaal reads a lane's database
	// release by, with the slot component url-shortener-atom.
	Release string
	Infra   string
	DB      string
	AtoomDB string

	// OwnCluster is true when the lane has a Cluster of its own (the infra
	// release renders it); false is the shared test Cluster.
	OwnCluster bool

	// Cluster is the database Cluster the lane's databases live in: the shared
	// test Cluster (SharedClusterName), or, with OwnCluster, the one the infra
	// chart renders, <infra>-pg.
	Cluster string

	// Database is the slot's database, <component>_<lane> with "-" as "_".
	Database string

	// AtoomDatabase is the second slot's database, the one that holds the
	// quota counters: url_shortener_atom_<lane> with "-" as "_". Its roles are
	// <AtoomDatabase>_owner and <AtoomDatabase>_app.
	AtoomDatabase string

	// HostLabel is the one label under the installs wildcard. On the shared
	// test Cluster it is the lane itself: the shared test namespace's
	// admission rule accepts a route host only when it is exactly a lane label
	// under the installs domain (ci-<run id> or emp-<slug>), with no prefix and
	// no further label. With a Cluster of the lane's own it is the application
	// release, <component>-<lane>, as it always was.
	HostLabel string

	// ExecutionID is the gemaal ledger's execution id: the lane.
	ExecutionID string

	// GrantsJob is the name of the database release's grants Job, the longest
	// name derived from the lane and the one that bounds it.
	GrantsJob string

	// AtoomGrantsJob is the same for the second database release; with the
	// component `url-shortener-atom` it is the longer of the two, so it bounds
	// the lane.
	AtoomGrantsJob string
}

// NewNames derives the names of a lane on the shared test Cluster and refuses
// a pair whose derived names would not fit Kubernetes' bounds, rather than
// cutting them: a cut name is two lanes that collide.
func NewNames(component, lane string) (Names, error) {
	return newNames(component, lane, false)
}

// NewOwnClusterNames is NewNames for a lane with a Cluster of its own
// (E2E_OWN_CLUSTER): the Cluster's name is longer, so the lane has less room.
func NewOwnClusterNames(component, lane string) (Names, error) {
	return newNames(component, lane, true)
}

func newNames(component, lane string, own bool) (Names, error) {
	for what, v := range map[string]string{"component": component, "lane": lane} {
		if !laneShape.MatchString(v) {
			return Names{}, fmt.Errorf("%s %q must be lower-case letters, digits and -, starting with a letter", what, v)
		}
	}

	if err := refuseCollidingLane(lane); err != nil {
		return Names{}, err
	}

	n := Names{Component: component, Lane: lane, OwnCluster: own}
	n.Release = component + "-" + lane
	n.Infra = n.Release + "-infra"
	n.DB = n.Release + "-db"
	n.AtoomDB = CountersDBRelease(n.Release)
	n.Cluster = SharedClusterName

	if own {
		n.Cluster = n.Infra + "-pg"
	}

	n.Database = strings.ReplaceAll(component+"_"+lane, "-", "_")
	n.HostLabel = HostLabelOf(component, lane, own)
	n.ExecutionID = lane
	n.AtoomDatabase = strings.ReplaceAll(AtoomComponent+"_"+lane, "-", "_")
	n.GrantsJob = n.Cluster + "-" + component + "-" + lane + "-grants"
	n.AtoomGrantsJob = n.Cluster + "-" + AtoomComponent + "-" + lane + "-grants"

	for _, b := range []struct {
		what  string
		value string
		max   int
	}{
		{"installName (the release)", n.Release, maxInstallName},
		{"infra release", n.Infra, maxHelmRelease},
		{"database release", n.DB, maxHelmRelease},
		{"counters' database release", n.AtoomDB, maxHelmRelease},
		{"database grants Job", n.GrantsJob, maxLabel},
		{"counters' database grants Job", n.AtoomGrantsJob, maxLabel},
		{"database owner role", n.Database + "_owner", maxLabel},
		{"counters' database owner role", n.AtoomDatabase + "_owner", maxLabel},
		{"host label", n.HostLabel, maxLabel},
		{"execution id", n.ExecutionID, maxLabel},
	} {
		if len(b.value) > b.max {
			return Names{}, fmt.Errorf("lane %q: the %s %q is %d characters, over the %d-character bound; use a shorter lane (E2E_LANE)", lane, b.what, b.value, len(b.value), b.max)
		}
	}

	return n, nil
}

// HostLabelOf is the one label a lane's public host has under the installs
// domain. The shared test namespace admits a route only when each of its hosts
// is exactly the lane label under the installs domain, so on the shared test
// Cluster the label is the lane (ci-<run id>, emp-<slug>), with no component
// in front and nothing after it; every rule of the lane's one route is served
// from that single host. With a Cluster of the lane's own (E2E_OWN_CLUSTER)
// the namespace is the lane's and carries no such rule, so the label stays the
// application release, <component>-<lane>. Every place that builds the lane's
// host or URL (the install's route, the readiness wait, the test process's E2E_URL,
// the lane report) goes through Config.Host, which reads this.
func HostLabelOf(component, lane string, own bool) string {
	if own {
		return component + "-" + lane
	}

	return lane
}

// CountersDBRelease is the counters' database release of the lane whose
// application release is given: url-shortener-atom-<lane>-db, where the application release
// is <component>-<lane>.
func CountersDBRelease(release string) string {
	return AtoomComponent + "-" + strings.TrimPrefix(release, Component+"-") + "-db"
}

// applicationReleaseOf is the inverse of CountersDBRelease: the application
// release of the lane a counters' database release belongs to.
func applicationReleaseOf(countersDB string) (string, bool) {
	lane, ok := strings.CutPrefix(countersDB, AtoomComponent+"-")
	if !ok {
		return "", false
	}

	lane, ok = strings.CutSuffix(lane, "-db")
	if !ok || lane == "" {
		return "", false
	}

	return Component + "-" + lane, true
}

// refuseCollidingLane refuses a lane whose derived names could be another
// lane's. A lane ending in -db or -infra has an application release equal to
// the database or infrastructure release of the lane without the suffix
// (<component>-<lane>-db is both emp-js-db's application and emp-js's
// database), so down, sleep and the selector would act on another lane. A lane
// with an emp or ci segment after its prefix is refused too. These are
// gemaal's lane rules: a slug may not end in -db or -infra nor contain an emp
// or ci segment. The lane is refused, never rewritten.
func refuseCollidingLane(lane string) error {
	for _, suffix := range []string{"-db", "-infra"} {
		if strings.HasSuffix(lane, suffix) {
			return fmt.Errorf("lane %q must not end in %s: its application release would be the %s release of the lane without it; use another lane (E2E_LANE)", lane, suffix, strings.TrimPrefix(suffix, "-"))
		}
	}

	segments := strings.Split(lane, "-")

	for _, segment := range segments[1:] {
		if segment == "emp" || segment == "ci" {
			return fmt.Errorf("lane %q must not contain an %q segment after its prefix: a lane's prefix names its kind; use another lane (E2E_LANE)", lane, segment)
		}
	}

	return nil
}

// Ledger is the gemaal ledger stamp of a lane, as helm --labels pairs: the
// execution id always, the ttl when one is set.
func (n Names) Ledger(ttl string) []string {
	pairs := []string{LabelExecutionID + "=" + n.ExecutionID}
	if ttl != "" {
		pairs = append(pairs, LabelTTL+"="+ttl)
	}

	return pairs
}

// Teardown is the order the lane's releases are uninstalled in, given the
// database releases to take down (the application first, every database
// release last, as gemaal's lane rule has it): in the shared test Cluster
// nothing the infra release made holds a database, so the infra release goes
// before them. In a Cluster of the lane's own the infra release renders it,
// and the databases are dropped (reclaim delete) while it still stands, so it
// goes last.
func (n Names) Teardown(dbs ...string) []string {
	return teardownOrder(n.OwnCluster, n.Release, n.Infra, dbs)
}

func teardownOrder(own bool, app, infra string, dbs []string) []string {
	if own {
		return append(append([]string{app}, dbs...), infra)
	}

	return append([]string{app, infra}, dbs...)
}

// Selector selects every object the lane's four releases made.
func (n Names) Selector() string {
	return "app.kubernetes.io/instance in (" + n.Release + "," + n.DB + "," + n.AtoomDB + "," + n.Infra + ")"
}

// Lane is where an install lives: its name and its namespace.
type Lane struct {
	Name      string
	Namespace string
	// CI is true for a CI run (GITHUB_RUN_ID set): its lane is disposable,
	// a person's is not.
	CI bool
	// OwnCluster is true when E2E_OWN_CLUSTER asks for a Cluster of the lane's
	// own instead of the shared test Cluster.
	OwnCluster bool
}

// ResolveLane decides the lane and the namespace from the environment, and
// from the cluster token only for a person who did not name the lane:
//
//	lane       E2E_LANE, else ci-<GITHUB_RUN_ID> in CI, else emp-<slug>
//	namespace  E2E_NAMESPACE, else the shared test namespace (SharedNamespace)
//
// <slug> is the one `emp:{slug}` group of the caller's own token
// (`kubectl auth whoami`). CI never reaches it, and neither does a person who
// sets E2E_LANE.
//
// With E2E_OWN_CLUSTER the lane has a Cluster of its own and the old
// namespaces apply: OwnClusterCINamespace in CI, the person's own emp-<slug>
// otherwise.
func ResolveLane(ctx context.Context, env func(string) string, whoami func(context.Context) ([]byte, error)) (Lane, error) {
	lane, err := resolveLane(ctx, env, whoami)
	if err != nil {
		return Lane{}, err
	}

	// The shared test Cluster admits a lane's roles by the lane grammar and
	// nothing wider: a lane outside it would install, and its certificates
	// would be refused late. Say so before anything is installed.
	if !lane.OwnCluster && !SharedLaneShape.MatchString(lane.Name) {
		return Lane{}, fmt.Errorf("lane %q does not fit the shared test Cluster's lane grammar %s (emp-<slug> with a slug of 2 to 12 lower-case letters and digits, starting with a letter, or ci-<run id> with 1 to 12 digits); "+
			"set E2E_LANE to a lane that does, or E2E_OWN_CLUSTER=1 for a Cluster of your own", lane.Name, SharedLaneShape)
	}

	return lane, nil
}

func resolveLane(ctx context.Context, env func(string) string, whoami func(context.Context) ([]byte, error)) (Lane, error) {
	own, err := ownClusterFromEnv(env)
	if err != nil {
		return Lane{}, err
	}

	lane := strings.TrimSpace(env("E2E_LANE"))
	namespace := strings.TrimSpace(env("E2E_NAMESPACE"))

	if run := strings.TrimSpace(env("GITHUB_RUN_ID")); run != "" {
		if !digits.MatchString(run) {
			return Lane{}, fmt.Errorf("GITHUB_RUN_ID %q is not a number", run)
		}

		if lane == "" {
			lane = ciLanePrefix + run
		}

		if namespace == "" {
			namespace = DefaultNamespace
			if own {
				namespace = OwnClusterCINamespace
			}
		}

		return Lane{Name: lane, Namespace: namespace, CI: true, OwnCluster: own}, nil
	}

	if namespace == "" && !own {
		namespace = DefaultNamespace
	}

	// In own-Cluster mode a person's namespace is their own, which needs the
	// slug as the lane does.
	if lane != "" && namespace != "" {
		return Lane{Name: lane, Namespace: namespace, OwnCluster: own}, nil
	}

	slug, err := slugFromCluster(ctx, whoami)
	if err != nil {
		return Lane{}, err
	}

	if lane == "" {
		lane = employeeLanePrefix + slug
	}

	if namespace == "" {
		namespace = employeeLanePrefix + slug
	}

	return Lane{Name: lane, Namespace: namespace, OwnCluster: own}, nil
}

func slugFromCluster(ctx context.Context, whoami func(context.Context) ([]byte, error)) (string, error) {
	out, err := whoami(ctx)
	if err != nil {
		return "", fmt.Errorf("who am I (kubectl auth whoami): %w; run `sluisctl login` and `just kubeconfig`, or set E2E_LANE and E2E_NAMESPACE", err)
	}

	return SlugFromWhoami(out)
}

// SlugFromWhoami reads the person's slug from a SelfSubjectReview document
// (`kubectl auth whoami -o json`): exactly one `emp:{slug}` group. None is
// not an employee session, several is an ambiguous identity; both refuse
// rather than guess (gemaal pkg/identity does the same).
func SlugFromWhoami(data []byte) (string, error) {
	var review struct {
		Status struct {
			UserInfo struct {
				Groups []string `json:"groups"`
			} `json:"userInfo"`
		} `json:"status"`
	}

	if err := json.Unmarshal(data, &review); err != nil {
		return "", fmt.Errorf("parse kubectl auth whoami output: %w", err)
	}

	var slugs []string

	for _, g := range review.Status.UserInfo.Groups {
		if slug, ok := strings.CutPrefix(g, employeeGroupPrefix); ok && slug != "" {
			slugs = append(slugs, slug)
		}
	}

	switch len(slugs) {
	case 0:
		return "", errors.New("the cluster token carries no emp:{slug} group: not an employee session? (set E2E_LANE and E2E_NAMESPACE to name the lane yourself)")
	case 1:
		slug := strings.ToLower(slugs[0])
		if !slugShape.MatchString(slug) {
			return "", fmt.Errorf("the emp: group %q is not a usable name (lower-case letters, digits and -); set E2E_LANE and E2E_NAMESPACE", slugs[0])
		}

		return slug, nil
	default:
		return "", fmt.Errorf("the cluster token carries %d emp:{slug} groups (%s): ambiguous identity; set E2E_LANE and E2E_NAMESPACE", len(slugs), strings.Join(slugs, ", "))
	}
}

// kubectlWhoami asks the cluster who the caller is: the caller's own token,
// through the kubeconfig the first door uses.
func kubectlWhoami(ctx context.Context) ([]byte, error) {
	cmd := kubectl(ctx, "auth", "whoami", "-o", "json")
	cmd.Stderr = os.Stderr

	return cmd.Output()
}
