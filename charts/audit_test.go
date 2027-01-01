package charts_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/truvity/policy/conformance"

	"github.com/truvity/url-shortener/internal/config"

	yaml "go.yaml.in/yaml/v3"
)

// auditOn is the render of an install that meters: testdata/audit.yaml, which turns the transport on for both components the
// prober calls.
func auditOn(extra ...string) []string {
	return append([]string{"-f", filepath.Join("testdata", "audit.yaml")}, extra...)
}

// configOf is a component's configuration file, decoded.
func configOf(t *testing.T, out, file string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := yaml.Unmarshal(conformance.ConfigMapData(t, []byte(out), file), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func hasCronJob(out string) bool { return strings.Contains(out, "\nkind: CronJob\n") }

// Audit off renders BYTE FOR BYTE what the chart rendered before `audit` existed: the goldens of TestWhatTheChartRenders are
// unchanged by it, and an explicit `audit.enabled=false`, whatever else the block says, renders the same bytes.
func TestAuditOffRendersExactlyWhatItDidBefore(t *testing.T) {
	for _, name := range []string{"minimal", "everything", "per-component", "primary", "parents-two"} {
		t.Run(name, func(t *testing.T) {
			out, err := render(t, "-f", filepath.Join("testdata", name+".yaml"),
				"--set", "audit.enabled=false", "--set", "audit.customer=internal", "--set", "audit.scope=example",
				"--set", "audit.nats.url=nats://audit:4222", "--set", "audit.nats.audience=nats")
			if err != nil {
				t.Fatalf("the chart does not render: %v\n%s", err, out)
			}
			want, err := os.ReadFile(filepath.Join("testdata", "golden", name+".yaml"))
			if err != nil {
				t.Fatal(err)
			}
			if string(want) != out {
				t.Errorf("audit off moved the render:\n%s", firstDifference(string(want), out))
			}
		})
	}
}

// What the chart renders for audit is what the binaries accept: the `audit` block of `urls` and `redirect` validates against
// the schema each binary validates its file with at start-up.
func TestWhatAuditRendersIsWhatTheBinariesAccept(t *testing.T) {
	out, err := render(t, auditOn()...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	for _, tc := range rendered() {
		t.Run(tc.file, func(t *testing.T) {
			conformance.ValidDocument(t, conformance.ConfigMapData(t, []byte(out), tc.file), tc.schema())
		})
	}
	for _, file := range []string{"urls.yaml", "redirect.yaml"} {
		a, ok := configOf(t, out, file)["audit"].(map[string]any)
		if !ok {
			t.Fatalf("%s has no audit block", file)
		}
		if a["customer"] != "internal" || a["stream"] != "url-shortener-audit" || a["subject"] != "url-shortener.audit.url-shortener" {
			t.Errorf("%s: the audit block is not the values': %v", file, a)
		}
		prober, _ := a["prober"].(map[string]any)
		if prober["serviceAccount"] != "example-prober" || prober["namespace"] != "default" {
			t.Errorf("%s: the prober is not the release's own account: %v", file, prober)
		}
	}
	for _, file := range []string{"web.yaml", "stat.yaml", "log.yaml"} {
		if _, ok := configOf(t, out, file)["audit"]; ok {
			t.Errorf("%s has an audit block: only urls and redirect send records", file)
		}
	}
}

// The rendered files also load in the binaries' own loaders, which is where an audit block that is on without its customer
// would be refused.
func TestTheRenderedAuditBlockLoads(t *testing.T) {
	out, err := render(t, auditOn()...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	dir := t.TempDir()
	for _, file := range []string{"urls.yaml", "redirect.yaml"} {
		if err := os.WriteFile(filepath.Join(dir, file), conformance.ConfigMapData(t, []byte(out), file), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	urls, err := config.LoadUrls(filepath.Join(dir, "urls.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	redirect, err := config.LoadRedirect(filepath.Join(dir, "redirect.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for name, a := range map[string]config.Audit{"urls": urls.Audit, "redirect": redirect.Audit} {
		if !a.Enabled || a.Customer != "internal" || a.Scope != "devel" || a.NATS.TokenFile != "/var/run/audit/token" || a.Prober == nil {
			t.Errorf("%s: the audit block did not decode: %+v", name, a)
		}
	}
}

// The sample runs hourly at minute 5, never two at once, as `urls sample` with urls's own file, account and database role.
func TestTheSampleIsHourlyAndNeverOverlaps(t *testing.T) {
	out, err := render(t, auditOn()...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	var job map[string]any
	for _, doc := range strings.Split(out, "\n---\n") {
		if docKind(doc) == "CronJob" {
			if err := yaml.Unmarshal([]byte(doc), &job); err != nil {
				t.Fatal(err)
			}
		}
	}
	if job == nil {
		t.Fatal("audit on renders no CronJob")
	}
	spec := job["spec"].(map[string]any)
	if spec["schedule"] != "5 * * * *" || spec["concurrencyPolicy"] != "Forbid" {
		t.Errorf("schedule %v, concurrencyPolicy %v: want hourly at :05 and Forbid", spec["schedule"], spec["concurrencyPolicy"])
	}
	pod := spec["jobTemplate"].(map[string]any)["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	if pod["serviceAccountName"] != "example-urls" {
		t.Errorf("the sample runs as %v, want urls's own account", pod["serviceAccountName"])
	}
	c := pod["containers"].([]any)[0].(map[string]any)
	args := c["args"].([]any)
	if len(args) != 3 || args[0] != "sample" || args[2] != "/etc/url-shortener/urls.yaml" {
		t.Errorf("args %v: want sample -config <urls's file>", args)
	}
	if !strings.Contains(c["image"].(string), "/urls") {
		t.Errorf("image %v: want the urls image", c["image"])
	}
	mounts := 0
	for _, v := range pod["volumes"].([]any) {
		if v.(map[string]any)["name"] == "audit-token" {
			mounts++
		}
	}
	if mounts != 1 {
		t.Error("the sample does not mount the audit token")
	}
}

// Off in an ephemeral lane and in a test namespace, whatever the values say; on in a delivered namespace.
func TestAuditIsForcedOffInEphemeralLanesAndTheTestNamespace(t *testing.T) {
	for ns, want := range map[string]bool{
		"ci-example-url-shortener":           false,
		"emp-example":                        false,
		"shared-url-shortener-internal-test": false,
		"shared-url-shortener-internal":      true,
	} {
		t.Run(ns, func(t *testing.T) {
			out, err := render(t, auditOn("--namespace", ns,
				"--set", "tls.peers.redirect[0].namespace="+ns, "--set", "tls.peers.urls[0].namespace="+ns)...)
			if err != nil {
				t.Fatalf("the chart does not render: %v\n%s", err, out)
			}
			_, has := configOf(t, out, "urls.yaml")["audit"]
			if has != want || hasCronJob(out) != want || strings.Contains(out, "audit-token") != want {
				t.Errorf("audit on = %v (block %v, CronJob %v), want %v", has && hasCronJob(out), has, hasCronJob(out), want)
			}
		})
	}
}

// With the prober on, audit needs the transport on both components the prober calls: without an identity the prober's calls
// cannot be told apart, and it would be metered.
func TestAuditWithTheProberNeedsTheTransport(t *testing.T) {
	for name, args := range map[string][]string{
		"transport off":            {"--set", "tls.mode=off"},
		"transport off for urls":   {"--set", "tls.components.urls.mode=off"},
		"transport off, no prober": {"--set", "tls.mode=off", "--set", "prober.enabled=false"},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := render(t, auditOn(args...)...)
			refused := err != nil && strings.Contains(out, "prober is never metered")
			if wantRefused := name != "transport off, no prober"; refused != wantRefused {
				t.Errorf("refused = %v, want %v:\n%s", refused, wantRefused, out)
			}
		})
	}
}

// The customer has no default: an install that meters names its own.
func TestAuditNeedsItsCustomer(t *testing.T) {
	out, err := render(t, auditOn("--set", "audit.customer=")...)
	if err == nil || !strings.Contains(out, "audit.customer is required") {
		t.Errorf("audit on without a customer rendered:\n%s", out)
	}
}

// The values schema holds the customer to the form the binaries hold it to (internal/audit tests every value): a wrong one
// does not render.
func TestTheAuditCustomerHasOneForm(t *testing.T) {
	for _, good := range []string{"cust-1", "@team"} {
		if out, err := render(t, auditOn("--set-string", "audit.customer="+good)...); err != nil {
			t.Errorf("%q does not render: %v\n%s", good, err, out)
		}
	}
	for name, bad := range map[string]string{
		"a slash":        "a/b",
		"129 characters": strings.Repeat("x", 129),
		"an address":     "name@example.com",
		"a pseudonym":    "x:p1.202612." + strings.Repeat("A", 22),
	} {
		out, err := render(t, auditOn("--set-string", "audit.customer="+bad)...)
		if err == nil || !strings.Contains(out, "customer") {
			t.Errorf("%s was not refused for the customer: %v\n%s", name, err, out)
		}
	}
}

// The values schema holds the scope to the emitter's form, which the binaries refuse a wrong one by at start.
func TestTheAuditScopeHasOneForm(t *testing.T) {
	if out, err := render(t, auditOn("--set-string", "audit.scope=a.B_c-1")...); err != nil {
		t.Errorf("a good scope does not render: %v\n%s", err, out)
	}
	for _, bad := range []string{"a/b", "-a", "a b", strings.Repeat("x", 65)} {
		out, err := render(t, auditOn("--set-string", "audit.scope="+bad)...)
		if err == nil || !strings.Contains(out, "scope") {
			t.Errorf("%q was not refused for the scope: %v\n%s", bad, err, out)
		}
	}
}

// The scope has no default either: it must be the writer's AuditLog scope.
func TestAuditNeedsItsScope(t *testing.T) {
	out, err := render(t, auditOn("--set", "audit.scope=")...)
	if err == nil || !strings.Contains(out, "audit.scope is required") {
		t.Errorf("audit on without a scope rendered:\n%s", out)
	}
}

// The stream and subject are values with defaults, never a literal of the templates.
func TestTheAuditStreamAndSubjectAreValues(t *testing.T) {
	out, err := render(t, auditOn("--set", "audit.stream=s", "--set", "audit.subject=a.b")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	a := configOf(t, out, "redirect.yaml")["audit"].(map[string]any)
	if a["stream"] != "s" || a["subject"] != "a.b" {
		t.Errorf("stream %v, subject %v: the values were not read", a["stream"], a["subject"])
	}
}
