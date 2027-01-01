package charts_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/truvity/url-shortener/internal/config"
)

// The values schema holds quota.customer to the form quota takes, which is the
// one of audit.customer (internal/business/admission refuses the same at start).
func TestTheQuotaCustomerHasOneForm(t *testing.T) {
	for _, good := range []string{"", "cust-1", "@team"} {
		if out, err := render(t, quotaArgs("on", "--set-string", "quota.customer="+good)...); err != nil {
			t.Errorf("%q does not render: %v\n%s", good, err, out)
		}
	}
	for name, bad := range map[string]string{
		"a slash":        "a/b",
		"129 characters": strings.Repeat("x", 129),
		"an address":     "name@example.com",
		"a pseudonym":    "x:p1.202612." + strings.Repeat("A", 22),
	} {
		out, err := render(t, quotaArgs("on", "--set-string", "quota.customer="+bad)...)
		if err == nil || !strings.Contains(out, "customer") {
			t.Errorf("%s was not refused for the customer: %v\n%s", name, err, out)
		}
	}
}

// atoomValues hands the chart the counters' database and the quota mode.
func atoomValues(mode string) []string {
	return []string{
		"--set", "quota.mode=" + mode,
		"--set", "postgres.extraDatabases.atoom.host=pg-atoom-rw",
		"--set", "postgres.extraDatabases.atoom.database=atoom_primary",
		"--set", "postgres.extraDatabases.atoom.ownerSecret=atoom-owner-cert",
		"--set", "postgres.extraDatabases.atoom.appSecret=atoom-app-cert",
		"--set", "postgres.extraDatabases.atoom.serverCASecret=atoom-server-ca",
	}
}

// quotaArgs is testdata/audit.yaml (the transport on, the prober on) with audit
// off and the quota mode given.
func quotaArgs(mode string, extra ...string) []string {
	return slices.Concat(auditOn("--set", "audit.enabled=false"), atoomValues(mode), extra)
}

// With mode on, `urls` is told which account the release's prober runs as, also
// with audit off; with no prober it is told of none.
func TestQuotaIsToldWhoTheProberIs(t *testing.T) {
	out := mustRender(t, quotaArgs("on"))
	q := load(t, out, "urls.yaml", config.LoadUrls).Quota
	if q.Prober == nil || q.Prober.Namespace != "default" || q.Prober.ServiceAccount != "example-prober" || q.ProberCaller != nil {
		t.Errorf("quota's prober is %+v, caller %+v: want the release's own account by certificate", q.Prober, q.ProberCaller)
	}

	q = load(t, mustRender(t, quotaArgs("on", "--set", "prober.enabled=false")), "urls.yaml", config.LoadUrls).Quota
	if q.Prober != nil || q.ProberCaller != nil {
		t.Errorf("with no prober, quota is told of one: %+v %+v", q.Prober, q.ProberCaller)
	}
}

// On the listener without certificates the prober is known by its token, named
// as audit names it.
func TestQuotaIsToldTheProbersTokenOnThePeerListener(t *testing.T) {
	out := mustRender(t, noCertificateValues(atoomValues("on")...))
	q := load(t, out, "urls.yaml", config.LoadUrls).Quota
	if q.Prober != nil || q.ProberCaller == nil || q.ProberCaller.Issuer != peerIssuer ||
		q.ProberCaller.Subject != "system:serviceaccount:default:example-prober" {
		t.Errorf("quota's prober is %+v, caller %+v: want the release's own account by token", q.Prober, q.ProberCaller)
	}
}

// With mode on and the prober running, a release that has no way to tell the
// prober's calls apart is refused. The other modes count nothing and need none.
func TestQuotaOnWithTheProberNeedsItsIdentity(t *testing.T) {
	base := func(mode string, extra ...string) []string {
		return slices.Concat([]string{"-f", filepath.Join("testdata", "minimal.yaml"), "--set", "prober.enabled=true"},
			atoomValues(mode), extra)
	}
	for name, args := range map[string][]string{
		"transport off":          base("on"),
		"transport off for urls": quotaArgs("on", "--set", "tls.components.urls.mode=off"),
	} {
		t.Run(name, func(t *testing.T) {
			out, err := render(t, args...)
			if err == nil || !strings.Contains(out, "quota.mode on with prober.enabled needs") {
				t.Errorf("rendered, or refused for another reason:\n%s", out)
			}
		})
	}
	for name, args := range map[string][]string{
		"no prober": base("on", "--set", "prober.enabled=false"),
		"admin":     base("admin"),
		"off":       base("off"),
	} {
		t.Run(name, func(t *testing.T) {
			if out := mustRender(t, args); strings.Contains(out, "proberCaller") {
				t.Errorf("a mode that counts nothing names the prober:\n%s", out)
			}
		})
	}
}
