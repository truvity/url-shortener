package devel_test

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/truvity/url-shortener/e2e/devel"
)

func config() devel.Config {
	names, err := devel.NewNames(devel.Component, "ci-42")
	if err != nil {
		panic(err)
	}

	return devel.Config{
		Namespace: "ci-example", Lane: "ci-42", Names: names, Release: names.Release,
		InstallsDomain: "installs.example.test", Issuer: "https://issuer.example.test",
		ArchiveBucket: "test-bucket", ArchiveRegion: "eu-central-1",
	}
}

// ownConfig is config() with a Cluster of the lane's own (E2E_OWN_CLUSTER).
func ownConfig() devel.Config {
	c := config()

	names, err := devel.NewOwnClusterNames(devel.Component, c.Lane)
	if err != nil {
		panic(err)
	}

	c.Names = names

	return c
}

// A lane's names on the shared test Cluster, spelled out: these are what the
// platform's namespace and Cluster fix, so a change here is a change of the
// platform's interface.
func TestTheNamesDeriveFromTheRelease(t *testing.T) {
	c := config()

	for got, want := range map[string]string{
		c.InfraRelease():           "us-ci-42-infra",
		c.Cluster():                "test-pg",
		c.DBRelease():              "us-ci-42-db",
		c.AtoomDBRelease():         "url-shortener-atom-ci-42-db",
		c.AtoomDatabaseName():      "url_shortener_atom_ci_42",
		c.AtoomRoleSecret("owner"): "test-pg-role-url-shortener-atom-ci-42-owner",
		c.AtoomRoleSecret("app"):   "test-pg-role-url-shortener-atom-ci-42-app",
		c.DatabaseHost():           "test-pg-rw.ci-example.svc." + "cluster.local",
		c.DatabaseName():           "us_ci_42",
		c.RoleSecret("owner"):      "test-pg-role-us-ci-42-owner",
		c.RoleSecret("app"):        "test-pg-role-us-ci-42-app",
		c.ServerCASecret():         "test-pg-server-ca",
		c.ClientIssuer():           "cnpg-ci-example-test-pg",
		c.ClientIssuerKind():       "ClusterIssuer",
		c.Host():                   "ci-42.installs.example.test",
		c.BaseURL():                "https://ci-42.installs.example.test",
		c.ArchivePrefix():          "ci-example/us-ci-42/url-shortener/requests",
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}

	if c.OwnCluster() {
		t.Error("the default is the shared Cluster")
	}
}

// The names in the platform's own namespace, as the platform fixed them.
func TestTheSharedClusterNamesAreThePlatforms(t *testing.T) {
	c := config()
	c.Namespace = devel.SharedNamespace

	// The broker's account is the namespace's, in the shared one too.
	if set := strings.Join(c.InfraSet(), "\n"); !strings.Contains(set, "events.account=shared-url-shortener-internal-test\n") {
		t.Errorf("the infra values do not name the namespace as the broker account: %s", set)
	}

	for got, want := range map[string]string{
		devel.SharedNamespace:   "shared-url-shortener-internal-test",
		devel.SharedClusterName: "test-pg",
		c.DatabaseHost():        "test-pg-rw.shared-url-shortener-internal-test.svc." + "cluster.local",
		c.ClientIssuer():        "cnpg-shared-url-shortener-internal-test-test-pg",
		c.ServerCASecret():      "test-pg-server-ca",
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

// The old shape, a Cluster per lane, is still what E2E_OWN_CLUSTER gives.
func TestTheOwnClusterNamesAreTheOldOnes(t *testing.T) {
	c := ownConfig()

	for got, want := range map[string]string{
		c.Cluster():                "us-ci-42-infra-pg",
		c.AtoomRoleSecret("owner"): "us-ci-42-infra-pg-role-url-shortener-atom-ci-42-owner",
		c.AtoomRoleSecret("app"):   "us-ci-42-infra-pg-role-url-shortener-atom-ci-42-app",
		c.DatabaseHost():           "us-ci-42-infra-pg-rw.ci-example.svc." + "cluster.local",
		c.RoleSecret("owner"):      "us-ci-42-infra-pg-role-us-ci-42-owner",
		c.RoleSecret("app"):        "us-ci-42-infra-pg-role-us-ci-42-app",
		c.ServerCASecret():         "us-ci-42-infra-pg-ca",
		c.ClientIssuer():           "us-ci-42-infra-pg-client",
		c.ClientIssuerKind():       "Issuer",
		c.Host():                   "us-ci-42.installs.example.test",
		c.BaseURL():                "https://us-ci-42.installs.example.test",
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}

	if !c.OwnCluster() {
		t.Error("an own-Cluster lane says it is shared")
	}
}

// On the shared Cluster the infra release renders no Cluster: it is told where
// the database is (postgres.host) and not to make a CA of its own. The own
// Cluster mode is the other way round.
func TestTheInfraReleaseRendersNoClusterOnTheSharedOne(t *testing.T) {
	shared := strings.Join(config().InfraSet(), "\n")
	if !strings.Contains(shared, "postgres.host=test-pg-rw.ci-example.svc."+"cluster.local") || strings.Contains(shared, "clientCA") {
		t.Errorf("the shared Cluster's infra values: %s", shared)
	}

	own := strings.Join(ownConfig().InfraSet(), "\n")
	if !strings.Contains(own, "postgres.clientCA=true") || strings.Contains(own, "postgres.host") {
		t.Errorf("the own Cluster's infra values: %s", own)
	}
}

// The test process is told the switch, so it derives what the install did.
func TestTheEnvCarriesTheOwnClusterSwitchOnlyWhenOn(t *testing.T) {
	if _, ok := devel.Env(config())[devel.OwnClusterVar]; ok {
		t.Error("the shared default carries a switch")
	}

	if got := devel.Env(ownConfig())[devel.OwnClusterVar]; got != "1" {
		t.Errorf("own-Cluster switch %q", got)
	}
}

// The public host is ONE label under the installs wildcard: a name with a dot
// in the release would be two labels, which the wildcard's certificate does
// not cover. In the shared test namespace that label is the lane itself.
func TestTheHostIsOneLabel(t *testing.T) {
	c := config()

	label, rest, _ := strings.Cut(c.Host(), ".")
	if label != c.Lane || rest != c.InstallsDomain || strings.Contains(c.Lane, ".") {
		t.Errorf("host %q is not lane.domain", c.Host())
	}
}

// The shared test namespace admits a route only when every host is exactly a
// lane label (an employee's emp-<slug> or a CI run's ci-<run id>) one label
// under the installs domain. Both kinds of lane, the longest of each, must
// pass that rule, from the host the install's route is given and the URL the
// test process is told; the own-Cluster mode keeps the host it always had.
func TestTheSharedHostIsTheLaneLabelUnderTheInstallsDomain(t *testing.T) {
	const domain = "installs.example.test"

	admitted := regexp.MustCompile(`^(emp-[a-z][a-z0-9]{1,11}|ci-[0-9]{1,12})\.` + regexp.QuoteMeta(domain) + `$`)

	for _, lane := range []string{
		"ci-1", "ci-49553949861", "ci-" + strings.Repeat("9", 12),
		"emp-jsmit", "emp-js", "emp-j" + strings.Repeat("z", 11),
	} {
		names, err := devel.NewNames(devel.Component, lane)
		if err != nil {
			t.Fatalf("%s: %v", lane, err)
		}

		c := devel.Config{Lane: lane, Names: names, Release: names.Release, InstallsDomain: domain}

		if !admitted.MatchString(c.Host()) {
			t.Errorf("%s: host %q would be refused by the shared test namespace", lane, c.Host())
		}

		if c.Host() != lane+"."+domain || c.BaseURL() != "https://"+lane+"."+domain {
			t.Errorf("%s: host %q, URL %q", lane, c.Host(), c.BaseURL())
		}

		// The route is told that host,
		// one host for every rule of the lane's one route.
		if !slices.Contains(c.AppSet(), "route.hostname="+c.Host()) {
			t.Errorf("%s: the route is not given the host %q", lane, c.Host())
		}

		// The test process and the readiness wait are told the same URL.
		if got := devel.Env(c)["E2E_URL"]; got != c.BaseURL() {
			t.Errorf("%s: E2E_URL %q, want %q", lane, got, c.BaseURL())
		}

		if strings.Contains(c.Host(), devel.Component+"-") {
			t.Errorf("%s: host %q still carries the component prefix", lane, c.Host())
		}

		// A lane the shared test Cluster admits is a lane the namespace admits.
		if !devel.SharedLaneShape.MatchString(lane) {
			t.Errorf("%s is not a lane of the grammar the test lists", lane)
		}
	}
}

// In a Cluster of the lane's own (E2E_OWN_CLUSTER) the namespace carries no
// such rule and the host is what it was: <component>-<lane>.
func TestTheOwnClusterHostKeepsTheComponentPrefix(t *testing.T) {
	c := ownConfig()

	if c.Host() != "us-ci-42.installs.example.test" || c.BaseURL() != "https://us-ci-42.installs.example.test" {
		t.Errorf("own-Cluster host %q, URL %q", c.Host(), c.BaseURL())
	}

	if got := devel.HostLabelOf(devel.Component, "emp-jsmit", true); got != "us-emp-jsmit" {
		t.Errorf("own-Cluster host label %q", got)
	}

	if got := devel.HostLabelOf(devel.Component, "emp-jsmit", false); got != "emp-jsmit" {
		t.Errorf("shared host label %q", got)
	}
}

func TestEveryAppAccountButTheArchiversIsMadeByTheInstall(t *testing.T) {
	c := config()
	set := strings.Join(c.AppSet(), "\n")

	for _, want := range []string{
		"serviceAccount.create=false",
		"serviceAccount.components.log.name=" + devel.StandingS3Account,
		"route.hostname=" + c.Host(),
		"exposure.parentRefs[0].kind=ListenerSet",
		"exposure.parentRefs[0].name=url-shortener-installs",
		"exposure.parentRefs[0].namespace=envoy-gateway-system",
		"exposure.parentRefs[1].kind=ListenerSet",
		"exposure.parentRefs[1].name=url-shortener-installs",
		"exposure.parentRefs[1].namespace=edge-shared-generic-cloudflare",
		"installName=" + c.Release,
		"archive.prefix=" + c.ArchivePrefix(),
	} {
		if !strings.Contains(set, want) {
			t.Errorf("the application values lack %q", want)
		}
	}

	// route.parentRef would win over the list: the install must not set it.
	if strings.Contains(set, "route.parentRef.") {
		t.Errorf("the application values set route.parentRef, which wins over exposure.parentRefs")
	}

	// The standing account must never be one the install creates or deletes.
	for _, sa := range c.Accounts() {
		if sa == devel.StandingS3Account {
			t.Errorf("the install would create and delete the standing account %s", sa)
		}
	}

	if got := len(c.Accounts()); got != 5 {
		t.Errorf("%d accounts, want redirect, urls, web, stat and the migration's", got)
	}
}

func TestBothReleasesAreToldTheSameInstallName(t *testing.T) {
	c := config()
	want := "installName=" + c.Release

	for name, set := range map[string][]string{"infra": c.InfraSet(), "app": c.AppSet()} {
		found := false

		for _, s := range set {
			found = found || s == want
		}

		if !found {
			t.Errorf("the %s release is not given %s: the stream and its consumers would be named differently on the two sides", name, want)
		}
	}
}

func TestFromEnvNamesEveryMissingVariable(t *testing.T) {
	for _, k := range []string{"E2E_INSTALLS_DOMAIN", "SLUIS_ISSUER", "E2E_ARCHIVE_BUCKET", "E2E_ARCHIVE_REGION"} {
		t.Setenv(k, "")
	}

	_, err := devel.FromEnv(t.Context())
	if err == nil {
		t.Fatal("an empty environment was accepted")
	}

	for _, k := range []string{"E2E_INSTALLS_DOMAIN", "SLUIS_ISSUER", "E2E_ARCHIVE_BUCKET", "E2E_ARCHIVE_REGION"} {
		if !strings.Contains(err.Error(), k) {
			t.Errorf("the error does not name %s: %v", k, err)
		}
	}
}

func TestStaleReleases(t *testing.T) {
	now := time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)
	old, fresh := now.Add(-5*time.Hour), now.Add(-10*time.Minute)

	got := devel.StaleReleases([]devel.Listed{
		{Name: "us-ci-1", Updated: old},
		{Name: "us-ci-1-infra", Updated: old},
		{Name: "us-ci-1-db", Updated: old},
		{Name: "url-shortener-atom-ci-1-db", Updated: old},
		{Name: "us-ci-2-infra", Updated: old}, // its application release is already gone
		{Name: "us-ci-3", Updated: fresh},     // a run in progress
		{Name: "us-ci-4", Updated: old},       // this lane
		// An old -infra next to a fresh application release: a lane in use.
		{Name: "us-ci-6-infra", Updated: old},
		{Name: "us-ci-6", Updated: fresh},
		{Name: "us-ci-6-db", Updated: old},
		// The other way round: the application release is the old one, the
		// database release is fresh, so the lane is in use as well.
		{Name: "us-ci-7", Updated: old},
		{Name: "us-ci-7-db", Updated: fresh},
		// The counters' database release (url-shortener-atom-<lane>-db) belongs to its
		// lane, and a fresh one keeps the lane.
		{Name: "us-ci-8", Updated: old},
		{Name: "url-shortener-atom-ci-8-db", Updated: fresh},
		{Name: "url-shortener-atom-ci-9-db", Updated: old}, // its application release is already gone
		{Name: "us-r5-a1", Updated: old},                   // the scheme before lanes
		{Name: "us-registry", Updated: old},                // not that scheme's shape
		{Name: "us-emp-jane", Updated: old},                // a person's, never swept
		{Name: "us-emp-jane-db", Updated: old},
		{Name: "something-else", Updated: old}, // not ours
	}, "us-ci-4", 3*time.Hour, now)

	want := []string{"us-ci-1", "us-ci-2", "us-ci-9", "us-r5-a1"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("swept %v, want %v", got, want)
	}
}

func TestChartTgzsSkipsTheInfraAndTheLegacyE2EChart(t *testing.T) {
	dir := t.TempDir()

	for _, f := range []string{"url-shortener-1.2.3.tgz", "url-shortener-infra-1.2.3.tgz", "url-shortener-e2e-1.2.3.tgz", "service-lib-1.2.3.tgz"} {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	app, infra, err := devel.ChartTgzs(dir)
	if err != nil {
		t.Fatal(err)
	}

	if filepath.Base(app) != "url-shortener-1.2.3.tgz" || filepath.Base(infra) != "url-shortener-infra-1.2.3.tgz" {
		t.Errorf("app %s infra %s", app, infra)
	}

	if _, _, err := devel.ChartTgzs(t.TempDir()); err == nil {
		t.Error("an empty directory was accepted")
	}
}

func TestATokenSourceMintsAgainBeforeTheTokenExpires(t *testing.T) {
	now := time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)
	minted := 0

	jwt := func(exp time.Time) string {
		payload := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"exp":%d}`, exp.Unix())))

		return "h." + payload + ".s"
	}

	source := devel.NewTestTokenSource(func() string {
		minted++

		return jwt(now.Add(15 * time.Minute))
	}, func() time.Time { return now })

	for range 3 {
		if _, err := source.Token(t.Context()); err != nil {
			t.Fatal(err)
		}
	}

	if minted != 1 {
		t.Fatalf("minted %d times for three calls inside the token's life", minted)
	}

	now = now.Add(12 * time.Minute) // inside the four-minute refresh margin

	if _, err := source.Token(t.Context()); err != nil {
		t.Fatal(err)
	}

	if minted != 2 {
		t.Fatalf("minted %d times, want a fresh token once the old one is near its end", minted)
	}
}

func TestArchivedLine(t *testing.T) {
	prefix := "ci-example/us-ci-42/"
	logs := strings.Join([]string{
		`{"event":"starting","component":"log"}`,
		`not json at all`,
		`{"event":"archived","key":"ci-example/other-release/o.ndjson","records":3}`,
		`{"event":"archived","key":"` + prefix + `url-shortener/requests/a.ndjson","records":0}`,
	}, "\n")

	if err := devel.ArchivedLine(logs, prefix); err == nil {
		t.Fatal("another release's object, and an empty one, were accepted")
	}

	logs += "\n" + `{"event":"archived","key":"` + prefix + `url-shortener/requests/b.ndjson","records":2}`
	if err := devel.ArchivedLine(logs, prefix); err != nil {
		t.Fatalf("a real archived line was refused: %v", err)
	}
}

func TestCountArchived(t *testing.T) {
	prefix := "ci-example/us-ci-42/"
	logs := strings.Join([]string{
		`{"event":"archived","key":"` + prefix + `a","records":1}`,
		`{"event":"archived","key":"` + prefix + `b","records":0}`,
		`{"event":"archived","key":"ci-example/other/c","records":4}`,
		`{"msg":"archived","key":"` + prefix + `d","records":2}`,
		`junk`,
	}, "\n")

	if got := devel.CountArchived(logs, prefix); got != 2 {
		t.Errorf("counted %d, want 2 (an empty batch and another release's object do not count)", got)
	}
}

// The database release fills the infra release's Cluster, and the application
// reads its names through the explicit interface: the three must name one
// Cluster, one database and the slot's two roles.
func TestTheDatabaseReleaseAndTheApplicationNameTheSameSlot(t *testing.T) {
	c := config()
	db := strings.Join(c.DBSet(), "\n")
	app := strings.Join(c.AppSet(), "\n")

	for _, want := range []string{
		"clusterName=" + c.Cluster(),
		"slot.component=us",
		"slot.lane=ci-42",
		"reclaimPolicy=delete",
		"clientCertificateIssuerRef.name=cnpg-ci-example-test-pg",
		"clientCertificateIssuerRef.kind=ClusterIssuer",
		"clientCertificateIssuerRef.group=cert-manager.io",
		"grants.serverCASecret=test-pg-server-ca",
	} {
		if !strings.Contains(db, want) {
			t.Errorf("the database release values lack %q", want)
		}
	}

	// Own Cluster: the namespaced Issuer of the infra release.
	own := ownConfig()

	for _, want := range []string{"clientCertificateIssuerRef.name=" + own.ClientIssuer(), "clientCertificateIssuerRef.kind=Issuer"} {
		if got := strings.Join(own.DBSet(), "\n") + strings.Join(own.AtoomDBSet(), "\n"); !strings.Contains(got, want) {
			t.Errorf("the own-Cluster database release values lack %q", want)
		}
	}

	for _, want := range []string{
		"postgres.host=" + c.DatabaseHost(),
		"postgres.database=" + c.DatabaseName(),
		"postgres.ownerSecret=" + c.RoleSecret("owner"),
		"postgres.appSecret=" + c.RoleSecret("app"),
		"postgres.serverCASecret=" + c.ServerCASecret(),
	} {
		if !strings.Contains(app, want) {
			t.Errorf("the application values lack %q", want)
		}
	}

	if strings.Contains(app, "passwordSecret") {
		t.Error("the application is handed a password on the shared shape")
	}

	if len(c.DatabaseName()+"_owner") > 63 {
		t.Errorf("%s_owner is over PostgreSQL's 63 characters", c.DatabaseName())
	}
}

// The second database release fills the same Cluster with the counters' slot
// (component url-shortener-atom, the lane's own), and the application is handed that slot's
// names under postgres.extraDatabases.atoom, the shape the platform delivers.
func TestTheCountersDatabaseReleaseAndTheApplicationNameTheSameSlot(t *testing.T) {
	c := config()
	db := strings.Join(c.AtoomDBSet(), "\n")
	app := strings.Join(c.AppSet(), "\n")

	for _, want := range []string{
		"clusterName=" + c.Cluster(),
		"slot.component=url-shortener-atom",
		"slot.lane=ci-42",
		"reclaimPolicy=delete",
		"clientCertificateIssuerRef.name=" + c.ClientIssuer(),
		"grants.serverCASecret=" + c.ServerCASecret(),
	} {
		if !strings.Contains(db, want) {
			t.Errorf("the counters' database release values lack %q", want)
		}
	}

	for _, want := range []string{
		"postgres.extraDatabases.atoom.host=" + c.DatabaseHost(),
		"postgres.extraDatabases.atoom.database=url_shortener_atom_ci_42",
		"postgres.extraDatabases.atoom.ownerSecret=test-pg-role-url-shortener-atom-ci-42-owner",
		"postgres.extraDatabases.atoom.appSecret=test-pg-role-url-shortener-atom-ci-42-app",
		"postgres.extraDatabases.atoom.serverCASecret=" + c.ServerCASecret(),
	} {
		if !strings.Contains(app, want) {
			t.Errorf("the application values lack %q", want)
		}
	}

	if c.DBRelease() == c.AtoomDBRelease() || c.DatabaseName() == c.AtoomDatabaseName() {
		t.Error("the two database releases share a name")
	}
}

// Quota is off in a lane unless it asks, and when it does the lane counts
// against its OWN customer (its name), never the installation's.
func TestAQuotaLaneCountsAgainstItsOwnCustomer(t *testing.T) {
	c := config()
	if got := strings.Join(c.AppSet(), "\n"); strings.Contains(got, "quota.") {
		t.Errorf("a lane that did not ask for quota is handed quota values: %s", got)
	}

	for _, mode := range []string{"admin", "on"} {
		c.QuotaMode = mode
		set := strings.Join(c.AppSet(), "\n")

		for _, want := range []string{"quota.mode=" + mode, "quota.customer=" + c.Lane} {
			if !strings.Contains(set, want) {
				t.Errorf("mode %s: the application values lack %q", mode, want)
			}
		}
	}

	c.QuotaMode = "off"
	if got := strings.Join(c.AppSet(), "\n"); strings.Contains(got, "quota.") {
		t.Errorf("quota off hands quota values: %s", got)
	}
}
