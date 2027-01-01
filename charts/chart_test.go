package charts_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	policycharts "github.com/truvity/policy/charts"
	"github.com/truvity/policy/conformance"

	"github.com/truvity/url-shortener/charts"
	"github.com/truvity/url-shortener/internal/config"

	yaml "go.yaml.in/yaml/v3"
)

// chartDir writes the embedded charts out so `helm` can read them, and
// returns the path to the one named.
//
// They are laid out at the repository's OWN relative paths
// (`charts/<chart>`), with their dependencies already resolved from the
// committed Chart.lock, exactly as `helmctl package` does for a release: the
// library chart `service-lib` is the archive truvity/policy published at the
// pinned version, pulled once per test run from ghcr.io (anonymously; the
// package is public).
//
// The embeds are what make this test honest: Go's cache keys on the files the
// TEST package reads, not on what helm reads, so a template edit would
// otherwise leave a cached PASS behind and the contract would go unchecked.
//
// "service-lib" names the library as the policy Go module embeds it (the
// same bytes as the published archive, apart from the version a release
// stamps), for the few tests that look at the library itself.
func chartDir(t *testing.T, chart string) string {
	t.Helper()
	top := t.TempDir()
	if err := os.CopyFS(top, os.DirFS(resolvedTree)); err != nil {
		t.Fatal(err)
	}
	if chart == "service-lib" {
		return filepath.Join(top, "library", "service-lib")
	}

	return filepath.Join(top, "charts", chart)
}

// resolvedTree is the charts laid out and their dependencies resolved, once
// per test run: `helm dependency build` costs far more than a render, and
// every one of the hundreds of renders here would pay it.
var resolvedTree string

func TestMain(m *testing.M) {
	top, err := os.MkdirTemp("", "url-shortener-charts-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	resolvedTree = top
	code := 1
	defer func() { _ = os.RemoveAll(top); os.Exit(code) }()

	root := filepath.Join(top, "charts")
	if err := os.CopyFS(root, charts.Files); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return
	}
	if err := os.CopyFS(filepath.Join(top, "library"), policycharts.Library); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return
	}
	for _, chart := range []string{"url-shortener", "url-shortener-infra", "testdata/service-example"} {
		dir := filepath.Join(root, chart)
		// An archive resolved on this machine is ignored by git and so absent
		// in CI; whatever the embed picked up is replaced by what the lock says.
		if err := os.RemoveAll(filepath.Join(dir, "charts")); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return
		}
		if out, err := exec.Command("helm", "dependency", "build", "--skip-refresh", dir).CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "helm dependency build %s: %v\n%s", chart, err, out)
			return
		}
	}
	code = m.Run()
}

// defaults supplies the addresses every render needs. They are REQUIRED —
// the database and the stream belong to the infra release — so every test
// that is not about them says so once, here.
func defaults(extra ...string) []string {
	return append([]string{
		"--set", "database.host=example-pg-rw",
		"--set", "database.tls.rootCA.configMapName=example-root-ca",
		"--set", "database.migration.passwordSecret=example-pg-app",
		"--set", "database.app.passwordSecret=example-pg-runtime",
		"--set", "events.url=nats://nats.nats.svc:4222",
		"--set", "archive.bucket.name=url-shortener-archive",
	}, extra...)
}

func render(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("helm", append([]string{"template", "example", chartDir(t, "url-shortener")}, args...)...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// THE test of the configuration contract: what the chart renders is
// validated with the schema the BINARY validates against at start-up.
//
// Without it the two drift in the only direction that matters — the chart
// keeps setting a key the binary stopped reading, and the service runs on a
// default nobody chose, with no signal but behaviour.
func TestWhatTheChartRendersIsWhatTheBinariesAccept(t *testing.T) {
	out, err := render(t, defaults("--set", "images.web.tag=dev")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}

	for _, tc := range rendered() {
		t.Run(tc.file, func(t *testing.T) {
			doc := conformance.ConfigMapData(t, []byte(out), tc.file)
			conformance.ValidDocument(t, doc, tc.schema())
		})
	}
}

// Every configuration file this chart renders, with the schema the binary
// that reads it validates against.
//
// `log.yaml` belongs to a component written in Python, and it is in this
// list on exactly the same terms as the others. That is the claim worth
// testing: the configuration contract is a property of the file, not of the
// language that reads it.
func rendered() []struct {
	file   string
	schema func() []byte
} {
	return []struct {
		file   string
		schema func() []byte
	}{
		{"migrate.yaml", func() []byte { return config.Read("migrate.json") }},
		{"redirect.yaml", func() []byte { return config.Read("redirect.json") }},
		{"stat.yaml", func() []byte { return config.Read("stat.json") }},
		{"urls.yaml", func() []byte { return config.Read("urls.json") }},
		{"web.yaml", func() []byte { return config.Read("web.json") }},
		{"log.yaml", func() []byte {
			return config.ReadPython("log/src/url_shortener_log/log.schema.json")
		}},
	}
}

// The same for a digest-pinned install, which is what a release produces.
// Different values, so a different chance to be wrong.
func TestADigestPinnedRenderAlsoProducesWhatTheBinariesAccept(t *testing.T) {
	out, err := render(t, defaults(
		"--set", "images.migrate.digest=sha256:1111111111111111111111111111111111111111111111111111111111111111",
		"--set", "images.redirect.digest=sha256:2222222222222222222222222222222222222222222222222222222222222222",
		"--set", "images.urls.digest=sha256:3333333333333333333333333333333333333333333333333333333333333333",
		"--set", "images.stat.digest=sha256:4444444444444444444444444444444444444444444444444444444444444444",
		"--set", "images.log.digest=sha256:5555555555555555555555555555555555555555555555555555555555555555",
		"--set", "images.web.digest=sha256:6666666666666666666666666666666666666666666666666666666666666666",
	)...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	for _, tc := range rendered() {
		t.Run(tc.file, func(t *testing.T) {
			conformance.ValidDocument(t, conformance.ConfigMapData(t, []byte(out), tc.file), tc.schema())
		})
	}
}

// What the chart renders, byte for byte, for two sets of values.
//
// The goldens are the check that nothing moved that nobody meant to move. A
// test that asserts a particular key is a test that says nothing about the
// other four hundred lines; a golden says something about all of them, and
// says it in a review rather than in a cluster.
//
// TWO cases, because they fail on different things. `minimal` is what the
// defaults render to, so a changed default shows up here. `everything` sets
// every value to something other than its default, so a template that
// stopped reading one shows up as a diff — which nothing else in this
// package would catch.
//
// Regenerate with `just golden` after reading the diff, never before.
func TestWhatTheChartRenders(t *testing.T) {
	for _, name := range []string{"minimal", "everything", "per-component", "primary", "parents-two",
		"quota-off-no-atoom", "quota-off-with-atom", "quota-admin-with-atom", "workload-token-dual", "workload-token-callers", "workload-token-no-certificate", "audit"} {
		t.Run(name, func(t *testing.T) {
			out, err := render(t, "-f", filepath.Join("testdata", name+".yaml"))
			if err != nil {
				t.Fatalf("the chart does not render: %v\n%s", err, out)
			}

			path := filepath.Join("testdata", "golden", name+".yaml")
			if os.Getenv("UPDATE_GOLDEN") != "" {
				if err := os.WriteFile(path, []byte(out), 0o644); err != nil {
					t.Fatal(err)
				}
				t.Skip("golden updated")
			}

			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("%v — run `just golden` to create it", err)
			}
			if string(want) != out {
				t.Errorf("the render moved. Read the diff, then `just golden`:\n%s",
					firstDifference(string(want), out))
			}
		})
	}
}

// firstDifference reports the first line that differs, with its number.
//
// The whole render is thousands of lines, and a test that printed all of it
// is a test whose output people stop reading — which is the same as not
// having one.
func firstDifference(want, got string) string {
	wantLines := strings.Split(want, "\n")
	gotLines := strings.Split(got, "\n")
	for i := 0; i < len(wantLines) || i < len(gotLines); i++ {
		w, g := "", ""
		if i < len(wantLines) {
			w = wantLines[i]
		}
		if i < len(gotLines) {
			g = gotLines[i]
		}
		if w != g {
			return fmt.Sprintf("  line %d\n  want: %q\n  got:  %q", i+1, w, g)
		}
	}
	return "  (the files differ only in length)"
}

// A PUBLISHED chart installs with no image values at all.
//
// This is the test that was missing, and its absence was not visible from
// inside the repository: every other test here supplies a tag or a set of
// digests, so every one of them passed while the chart as published could
// not render a single Deployment. It was found by installing it — the
// release publishes the charts and the images in the same run, a digest
// only exists once the image is built, and the chart's values therefore
// reach the registry empty.
//
// What a published chart always knows is the version its release stamped.
// That is what it falls back to, and this asserts the fallback resolves to
// a reference for every component rather than to a refusal.
func TestAPublishedChartRendersWithNoImageValues(t *testing.T) {
	out, err := render(t, defaults()...)
	if err != nil {
		t.Fatalf("a chart with no image values must still render; this is what a consumer gets:\n%v\n%s", err, out)
	}

	seen := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "image: ") {
			continue
		}
		ref := strings.TrimPrefix(trimmed, "image: ")
		if !strings.Contains(ref, ":") && !strings.Contains(ref, "@") {
			t.Errorf("%q names no version at all", ref)
		}
		seen[ref] = true
	}
	if len(seen) != 6 {
		t.Errorf("expected six image references, found %d: %v", len(seen), seen)
	}
}

// A route attaches to the parent it was GIVEN, kind included.
//
// A Gateway is not the only thing a route can attach to, and the default
// is silently wrong on a cluster that serves routes from something else.
// The failure has no good signal: the route is ACCEPTED, its status says
// so and goes on saying so, and the service answers 404. The only other
// tell is the listener reporting zero attached routes, which nobody
// watches.
//
// Found in a cluster, by a 404 on a service whose pods were all healthy.
func TestTheRouteAttachesToTheParentItWasGiven(t *testing.T) {
	out, err := render(t, defaults(
		"--set", "route.enabled=true",
		"--set", "route.hostname=example.test",
		"--set", "route.parentRef.name=business",
		"--set", "route.parentRef.kind=ListenerSet",
		"--set", "route.parentRef.group=gateway.networking.x-k8s.io",
		"--set", "route.parentRef.namespace=gateways",
	)...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}

	route := docOfKind(t, out, "HTTPRoute")
	parents, ok := route["spec"].(map[string]any)["parentRefs"].([]any)
	if !ok || len(parents) != 1 {
		t.Fatalf("expected exactly one parent, got %#v", route["spec"])
	}

	parent, _ := parents[0].(map[string]any)
	for key, want := range map[string]string{
		"name":      "business",
		"kind":      "ListenerSet",
		"group":     "gateway.networking.x-k8s.io",
		"namespace": "gateways",
	} {
		if got := parent[key]; got != want {
			t.Errorf("parentRef.%s = %v, want %v", key, got, want)
		}
	}
}

// A route names the parents it was given, one or a list, and the list is the
// way to move between gateways without an outage.
//
// A route that moves from one gateway to another with ONE parent leaves the
// old one and joins the new in the same apply: the gap is an outage (url-
// shortener on stage, 62 s). With two parents for a while there is no gap.
// route.parentRef keeps working unchanged and wins where it is set; the list
// is read only when it is not, the same interface as the other charts.
func TestARouteMayNameMoreThanOneParent(t *testing.T) {
	parentsOf := func(t *testing.T, extra ...string) []map[string]any {
		t.Helper()
		out, err := render(t, defaults(append([]string{
			"--set", "route.enabled=true", "--set", "route.hostname=example.test",
		}, extra...)...)...)
		if err != nil {
			t.Fatalf("the chart does not render: %v\n%s", err, out)
		}
		raw, _ := docOfKind(t, out, "HTTPRoute")["spec"].(map[string]any)["parentRefs"].([]any)
		var parents []map[string]any
		for _, p := range raw {
			parents = append(parents, p.(map[string]any))
		}
		return parents
	}

	t.Run("two parents render two, with their defaults written out", func(t *testing.T) {
		parents := parentsOf(t,
			"--set", "exposure.parentRefs[0].name=shared",
			"--set", "exposure.parentRefs[0].namespace=envoy-gateway-system",
			"--set", "exposure.parentRefs[1].name=shared-generic-cloudflare",
			"--set", "exposure.parentRefs[1].namespace=edge-shared-generic-cloudflare",
			"--set", "exposure.parentRefs[1].sectionName=https",
		)
		if len(parents) != 2 {
			t.Fatalf("expected two parents, got %#v", parents)
		}
		for i, want := range []map[string]any{
			{"group": "gateway.networking.k8s.io", "kind": "Gateway", "name": "shared", "namespace": "envoy-gateway-system"},
			{"group": "gateway.networking.k8s.io", "kind": "Gateway", "name": "shared-generic-cloudflare", "namespace": "edge-shared-generic-cloudflare", "sectionName": "https"},
		} {
			if !reflect.DeepEqual(parents[i], want) {
				t.Errorf("parent %d = %v, want %v", i, parents[i], want)
			}
		}
	})

	t.Run("one entry of the list renders one parent", func(t *testing.T) {
		parents := parentsOf(t, "--set", "exposure.parentRefs[0].name=shared")
		if len(parents) != 1 || parents[0]["name"] != "shared" {
			t.Errorf("expected one parent named shared, got %#v", parents)
		}
	})

	t.Run("route.parentRef wins where it is set", func(t *testing.T) {
		parents := parentsOf(t,
			"--set", "route.parentRef.name=single",
			"--set", "exposure.parentRefs[0].name=listed",
		)
		if len(parents) != 1 || parents[0]["name"] != "single" {
			t.Errorf("expected only the single parent, got %#v", parents)
		}
	})

	t.Run("an entry with no name is refused", func(t *testing.T) {
		out, err := render(t, defaults(
			"--set", "route.enabled=true",
			"--set", "exposure.parentRefs[0].namespace=gateways",
		)...)
		// The schema refuses it first, and the template says the same if it is
		// ever run without one.
		if err == nil || !strings.Contains(out, "/exposure/parentRefs/0") || !strings.Contains(out, "name") {
			t.Fatalf("expected a refusal naming the entry, got err=%v\n%s", err, out)
		}
	})

	t.Run("no parent at all is refused as it always was", func(t *testing.T) {
		out, err := render(t, defaults("--set", "route.enabled=true")...)
		if err == nil || !strings.Contains(out, "route.parentRef.name is required") {
			t.Fatalf("expected the single parent's refusal, got err=%v\n%s", err, out)
		}
	})
}

// The same single parent renders the same bytes whether the list is absent or
// empty: adding the list moved nothing for a platform that never sets it.
func TestAnEmptyParentListChangesNothing(t *testing.T) {
	args := defaults(
		"--set", "images.web.tag=dev",
		"--set", "route.enabled=true",
		"--set", "route.hostname=example.test",
		"--set", "route.parentRef.name=business",
		"--set", "route.parentRef.namespace=gateways",
	)
	without, err := render(t, args...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, without)
	}
	with, err := render(t, append(args, "--set-json", "exposure.parentRefs=[]")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, with)
	}
	if with != without {
		t.Errorf("an empty parent list moved the render:\n%s", firstDifference(without, with))
	}
}

// No endpoint means EXPORT NOTHING, in every component.
//
// Not "export to localhost and retry forever", which is what an SDK left
// to its own defaults does. That matters most where nobody is watching:
// a laptop, a test, a cluster with no collector. Decision 0006 records
// the failure this replaces -- a service that exported to a console in
// production because nothing set the environment name its code tested.
//
// Done in the chart rather than in six programs, so no component carries
// an enable flag and none of them can disagree.
func TestWithNoEndpointNothingIsExported(t *testing.T) {
	out, err := render(t, defaults()...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}

	for _, doc := range documents(t, out) {
		kind, _ := doc["kind"].(string)
		if kind != "Deployment" && kind != "Job" {
			continue
		}
		for name, value := range telemetryEnvOf(t, doc) {
			switch name {
			case "OTEL_TRACES_EXPORTER", "OTEL_METRICS_EXPORTER", "OTEL_LOGS_EXPORTER":
				if value != "none" {
					t.Errorf("%s = %q with no endpoint configured, want none", name, value)
				}
			case "OTEL_EXPORTER_OTLP_ENDPOINT":
				t.Errorf("an endpoint was rendered where none was configured: %q", value)
			}
		}
	}
}

// Every component says who it is, and logs stay on stderr.
//
// `service.name` is a log STREAM field, so it must be stable for the life
// of the pod and carry no request, tenant or version. And OTLP logs are
// off deliberately: a node agent already collects stderr into the same
// store under the same namespace, so an exporter buys a second copy of
// what is there — and logs that exist only over OTLP vanish exactly when
// the exporter is what broke.
func TestEveryComponentNamesItselfAndLeavesLogsOnStderr(t *testing.T) {
	out, err := render(t, defaults("--set", "otel.endpoint=http://gateway:4318")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}

	seen := map[string]bool{}
	for _, doc := range documents(t, out) {
		kind, _ := doc["kind"].(string)
		if kind != "Deployment" && kind != "Job" {
			continue
		}
		env := telemetryEnvOf(t, doc)

		name := env["OTEL_SERVICE_NAME"]
		if name == "" {
			t.Errorf("a %s exports with no service name", kind)
		}
		if seen[name] {
			t.Errorf("two components share the service name %q; it is a log stream field", name)
		}
		seen[name] = true

		if env["OTEL_LOGS_EXPORTER"] != "none" {
			t.Errorf("%s exports OTLP logs (%q); stderr is already collected", name, env["OTEL_LOGS_EXPORTER"])
		}
		if env["OTEL_TRACES_EXPORTER"] != "otlp" || env["OTEL_METRICS_EXPORTER"] != "otlp" {
			t.Errorf("%s does not export traces and metrics with an endpoint set", name)
		}
	}

	if len(seen) != 6 {
		t.Errorf("expected all six components to carry telemetry, found %d: %v", len(seen), seen)
	}
}

// telemetryEnvOf reads the first container's environment as a map.
func telemetryEnvOf(t *testing.T, doc map[string]any) map[string]string {
	t.Helper()

	spec, _ := doc["spec"].(map[string]any)
	template, _ := spec["template"].(map[string]any)
	podSpec, _ := template["spec"].(map[string]any)
	containers, _ := podSpec["containers"].([]any)
	if len(containers) == 0 {
		return nil
	}

	container, _ := containers[0].(map[string]any)
	env, _ := container["env"].([]any)

	out := map[string]string{}
	for _, entry := range env {
		item, _ := entry.(map[string]any)
		name, _ := item["name"].(string)
		value, _ := item["value"].(string)
		out[name] = value
	}

	return out
}

// Six components are six DIFFERENT images.
//
// The chart used to take one `image.digest` and apply it to all of them,
// which renders perfectly and deploys the same container six times, each
// under a name suggesting otherwise. Nothing caught it: a render repeats a
// digest happily, and the configuration tests only read the ConfigMap.
//
// It took a real cluster to make the question come up at all, which is the
// argument for having one.
func TestEveryComponentGetsItsOwnImage(t *testing.T) {
	out, err := render(t, defaults(
		"--set", "images.migrate.digest=sha256:1111111111111111111111111111111111111111111111111111111111111111",
		"--set", "images.redirect.digest=sha256:2222222222222222222222222222222222222222222222222222222222222222",
		"--set", "images.urls.digest=sha256:3333333333333333333333333333333333333333333333333333333333333333",
		"--set", "images.stat.digest=sha256:4444444444444444444444444444444444444444444444444444444444444444",
		"--set", "images.log.digest=sha256:5555555555555555555555555555555555555555555555555555555555555555",
		"--set", "images.web.digest=sha256:6666666666666666666666666666666666666666666666666666666666666666",
	)...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}

	seen := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "image: ") {
			continue
		}
		ref := strings.TrimPrefix(trimmed, "image: ")
		digest := ref[strings.Index(ref, "@")+1:]
		if previous, ok := seen[digest]; ok && previous != ref {
			t.Errorf("two components share the digest %s:\n  %s\n  %s", digest, previous, ref)
		}
		seen[digest] = ref
	}
	if len(seen) < 6 {
		t.Errorf("expected six distinct images, found %d: %v", len(seen), seen)
	}
}

// No secret is ever rendered. A configuration file is mounted from a
// ConfigMap, printed when somebody debugs a deployment, and committed as a
// fixture; it must survive all three being true.
func TestNoSecretIsRendered(t *testing.T) {
	out, err := render(t, defaults("--set", "images.web.tag=dev")...)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ file string }{{"migrate.yaml"}, {"redirect.yaml"}, {"stat.yaml"}} {
		body := string(conformance.ConfigMapData(t, []byte(out), tc.file))
		if strings.Contains(body, "password:") {
			t.Errorf("%s carries a password field; the file names the variable, it does not hold the value:\n%s", tc.file, body)
		}
	}
	// And the workloads read it from a Secret, mounted as a file, rather than
	// from a literal.
	if !strings.Contains(out, "secretName: example-pg-runtime") {
		t.Error("nothing mounts the password from a Secret, so something else must be supplying it")
	}
	if strings.Contains(out, "PGPASSWORD") {
		t.Error("the password is rendered as a variable; it is a mounted file the client re-reads")
	}
}

// Every refusal has a fixture, and every fixture must fail. A rule with no
// fixture is a rule that will quietly stop working.
func TestEveryRefusalRefuses(t *testing.T) {
	entries, err := os.ReadDir("testdata/invalid")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("no fixtures: a strict chart with nothing proving it is strict")
	}
	for _, e := range entries {
		t.Run(e.Name(), func(t *testing.T) {
			out, err := render(t, "-f", filepath.Join("testdata", "invalid", e.Name()))
			if err == nil {
				t.Fatalf("rendered, and should not have:\n%s", out)
			}
		})
	}
}

// The probe paths are the contract's, and the chart is where they are
// promised to the platform. A rename on one side is a pod that never becomes
// ready, or worse, one that is restarted while healthy.
func TestProbesUseTheContractPaths(t *testing.T) {
	out, err := render(t, defaults("--set", "images.web.tag=dev")...)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"/health/live", "/health/ready"} {
		if strings.Count(out, want) < 2 {
			t.Errorf("%s is not on every component that serves probes", want)
		}
	}
}

// The JVM component can take longer to listen than its liveness check waits,
// so it has a startup check: until that passes, liveness does not count. The
// others listen at once and have none.
func TestOnlyTheSlowStarterHasAStartupCheck(t *testing.T) {
	out, err := render(t, defaults("--set", "images.web.tag=dev")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	probeOf := func(component string) any {
		pod := podOf(find(t, out, "Deployment", "example-"+component))
		return dig(pod["containers"].([]any)[0], "startupProbe")
	}

	startup := probeOf("stat")
	if path := dig(startup, "httpGet", "path"); path != "/health/live" {
		t.Errorf("stat's startup check is on %v, want /health/live", path)
	}
	period, _ := dig(startup, "periodSeconds").(int)
	failures, _ := dig(startup, "failureThreshold").(int)
	if period*failures < 120 {
		t.Errorf("stat is given %d s to start, want at least 120", period*failures)
	}

	for _, component := range []string{"redirect", "urls", "web", "log"} {
		if got := probeOf(component); got != nil {
			t.Errorf("%s has a startup check: %v", component, got)
		}
	}
}

// The migration and the services must not share a credential.
//
// They are separate roles in the chart's values, but "separate" is only
// worth anything if the two actually read different secrets: a render that
// handed both the owner's password would look correct in every other test
// here while giving the request path the right to drop a table.
func TestTheMigrationAndTheServicesUseDifferentCredentials(t *testing.T) {
	out, err := render(t, defaults("--set", "images.web.tag=dev")...)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}

	var migrate, services []string

	for _, doc := range strings.Split(out, "\n---\n") {
		name := docName(doc)
		if kind := docKind(doc); kind != "Deployment" && kind != "Job" {
			continue
		}

		// The password is a Secret volume: `secret:` is followed by its name.
		for _, line := range strings.Split(doc, "\n") {
			secret, ok := strings.CutPrefix(strings.TrimSpace(line), "secretName: ")
			if !ok {
				continue
			}

			if strings.Contains(name, "migrate") {
				migrate = append(migrate, secret)
			} else {
				services = append(services, secret)
			}
		}
	}

	if len(migrate) == 0 || len(services) == 0 {
		t.Fatalf("expected the migration and the services to read a password each, got %v and %v", migrate, services)
	}

	for _, m := range migrate {
		for _, s := range services {
			if m == s {
				t.Errorf("the migration and a service both read %q: the owner's rights are on the request path", m)
			}
		}
	}
}

// A rollout must not have a gap, and the three numbers that make that true
// must agree. This is the only place it can be checked: it is a property of
// what is rendered, not of what runs.
func TestARolloutHasNoGap(t *testing.T) {
	out, err := render(t, defaults("--set", "availability=high", "--set", "images.web.tag=dev")...)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}

	for _, doc := range strings.Split(out, "\n---\n") {
		if !strings.Contains(doc, "kind: Deployment") {
			continue
		}

		name := docName(doc)

		// One instance cannot be replaced without a gap, whatever the
		// strategy says.
		if !strings.Contains(doc, "replicas: 2") {
			t.Errorf("%s: fewer than two instances, so a rollout has a gap", name)
		}

		// The default is 25%, which on two replicas removes one first.
		if !strings.Contains(doc, "maxUnavailable: 0") {
			t.Errorf("%s: the incumbent is removed before the replacement is ready", name)
		}

		if !strings.Contains(doc, "preStop") {
			t.Errorf("%s: no pre-stop delay, so traffic arrives after the process stops accepting", name)
		}

		if !strings.Contains(doc, "topologySpreadConstraints") {
			t.Errorf("%s: replicas may land on one machine, which satisfies the budget and not the intent", name)
		}
	}
}

// The grace period must exceed what the service is given to finish, or the
// orchestrator kills a draining process at the moment it would have
// succeeded. The failure looks like a network fault and is attributed to
// anything but the deploy.
func TestTheGracePeriodOutlastsTheDrain(t *testing.T) {
	out, err := render(t, defaults("--set", "images.web.tag=dev",
		"--set", "drain.seconds=30", "--set", "drain.preStopSeconds=7")...)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}

	var seen int

	for _, doc := range strings.Split(out, "\n---\n") {
		for _, line := range strings.Split(doc, "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "terminationGracePeriodSeconds:") {
				continue
			}

			seen++

			grace, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "terminationGracePeriodSeconds:")))
			if err != nil {
				t.Fatalf("%s: %v", docName(doc), err)
			}

			// 30 to finish, 7 before it starts: anything at or under 37
			// cuts the drain short.
			if grace <= 37 {
				t.Errorf("%s: grace period %d does not outlast a 30s drain behind a 7s delay", docName(doc), grace)
			}
		}
	}

	if seen == 0 {
		t.Fatal("no workload declares a grace period, so every drain is cut at the default")
	}
}

// A policy attaches to a route's rule BY NAME. A rule with no name cannot be
// targeted, and a policy that targets a name which does not exist is not
// refused — it is simply not attached, and the route keeps serving without
// it. An unauthenticated route that renders correctly is the failure this
// test exists to make impossible.
func TestEveryRouteRuleIsNamed(t *testing.T) {
	out, err := render(t, defaults("--set", "images.web.tag=dev",
		"--set", "route.enabled=true", "--set", "route.parentRef.name=gw")...)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}

	var routes int

	for _, doc := range strings.Split(out, "\n---\n") {
		if !strings.Contains(doc, "kind: HTTPRoute") {
			continue
		}

		routes++

		lines := strings.Split(doc, "\n")
		for i, line := range lines {
			if strings.TrimSpace(line) != "rules:" {
				continue
			}

			// The first entry of the list that follows must carry a name.
			for _, l := range lines[i+1:] {
				if strings.TrimSpace(l) == "" || strings.HasPrefix(strings.TrimSpace(l), "{{") {
					continue
				}

				if !strings.HasPrefix(strings.TrimSpace(l), "- name:") {
					t.Errorf("%s: the first rule is %q, which carries no name", docName(doc), strings.TrimSpace(l))
				}

				break
			}
		}
	}

	if routes == 0 {
		t.Fatal("no route rendered, so the rule name was not checked")
	}
}

// The chart grants nothing; it names an account. Every workload runs as it,
// so that a platform binding rights to that account binds them once.
func TestEveryWorkloadNamesTheAccount(t *testing.T) {
	out, err := render(t, defaults("--set", "images.web.tag=dev")...)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}

	var workloads int

	for _, doc := range strings.Split(out, "\n---\n") {
		if !strings.Contains(doc, "kind: Deployment") && !strings.Contains(doc, "kind: Job") {
			continue
		}

		workloads++

		if !strings.Contains(doc, "serviceAccountName:") {
			t.Errorf("%s: runs as the namespace's default account, which nothing can grant to", docName(doc))
		}
	}

	if workloads < 3 {
		t.Fatalf("expected the migration and both services, found %d", workloads)
	}
}

// docName pulls a manifest's metadata name out for an error message.
func docName(doc string) string {
	for _, line := range strings.Split(doc, "\n") {
		if strings.HasPrefix(line, "  name: ") {
			return strings.TrimSpace(strings.TrimPrefix(line, "  name: "))
		}
	}

	return "an unnamed document"
}

// The migration and the services must not share an account, for the same
// reason they do not share a database credential: the migration's rights
// create and grant, and nothing on the request path should have them.
func TestTheMigrationAndTheServicesUseDifferentAccounts(t *testing.T) {
	out, err := render(t, defaults("--set", "images.web.tag=dev")...)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}

	var migrate, services []string

	for _, doc := range strings.Split(out, "\n---\n") {
		if !strings.Contains(doc, "kind: Deployment") && !strings.Contains(doc, "kind: Job") {
			continue
		}

		name := docName(doc)

		for _, line := range strings.Split(doc, "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "serviceAccountName:") {
				continue
			}

			account := strings.TrimSpace(strings.TrimPrefix(line, "serviceAccountName:"))
			if strings.Contains(name, "migrate") {
				migrate = append(migrate, account)
			} else {
				services = append(services, account)
			}
		}
	}

	if len(migrate) == 0 || len(services) == 0 {
		t.Fatalf("expected the migration and the services to name an account each, got %v and %v", migrate, services)
	}

	for _, m := range migrate {
		for _, s := range services {
			if m == s {
				t.Errorf("the migration and a service both run as %q: the rights that create tables are on the request path", m)
			}
		}
	}
}

// Anything a pre-install hook REFERENCES must itself be a hook, because Helm
// applies every hook before the rest of the release. This has bitten three
// times here — a database, a configuration map, and an account — and each
// time the symptom was a hook that hung rather than an error naming a cause.
func TestWhatTheMigrationHookNeedsIsAlsoAHook(t *testing.T) {
	out, err := render(t, defaults("--set", "images.web.tag=dev")...)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}

	// A manifest is identified by KIND and name: the migration's Job and
	// the account it runs as are both called "<release>-migrate", and a
	// map keyed on the name alone silently loses one of them — which is
	// how the first version of this test passed while the install hung.
	type ref struct{ kind, name string }

	hooks := map[ref]bool{}
	needs := map[ref]bool{}

	for _, doc := range strings.Split(out, "\n---\n") {
		kind, name := docKind(doc), docName(doc)
		if kind == "" || name == "" {
			continue
		}

		if strings.Contains(doc, `"helm.sh/hook":`) {
			hooks[ref{kind, name}] = true
		}

		if kind != "Job" || !strings.Contains(name, "migrate") {
			continue
		}

		lines := strings.Split(doc, "\n")
		for i, line := range lines {
			trimmed := strings.TrimSpace(line)

			if account, ok := strings.CutPrefix(trimmed, "serviceAccountName:"); ok {
				needs[ref{"ServiceAccount", strings.TrimSpace(account)}] = true
			}

			// A volume's `configMap:` is followed by its name.
			if trimmed == "configMap:" && i+1 < len(lines) {
				if cm, ok := strings.CutPrefix(strings.TrimSpace(lines[i+1]), "name:"); ok {
					needs[ref{"ConfigMap", strings.TrimSpace(cm)}] = true
				}
			}
		}
	}

	if len(needs) < 2 {
		t.Fatalf("expected the migration to need an account and a configuration, found %v", needs)
	}

	// The root the database server is verified against is the PLATFORM's
	// ConfigMap: it exists in the namespace before any release, so it is not an
	// ordinary resource of this one that a hook could not wait for.
	delete(needs, ref{"ConfigMap", "example-root-ca"})

	for n := range needs {
		if !hooks[n] {
			t.Errorf("the migration hook needs %s/%s, which is an ordinary resource: "+
				"Helm applies hooks first, so the pod is never created and the install hangs",
				n.kind, n.name)
		}
	}
}

// docKind pulls a manifest's kind out.
func docKind(doc string) string {
	for _, line := range strings.Split(doc, "\n") {
		if kind, ok := strings.CutPrefix(line, "kind: "); ok {
			return strings.TrimSpace(kind)
		}
	}

	return ""
}

// THE test for an optional capability: with it off, the render carries no
// trace of it.
//
// This is what lets the default stay off forever. A chart is installed by
// someone whose platform provides none of this, and if turning the feature
// off still left a volume, a mount or a key behind, their pod would wait for
// something nobody serves. A golden would catch it eventually; this says so
// directly, and names what leaked.
func TestTransportOffLeavesNoTrace(t *testing.T) {
	out, err := render(t, defaults("--set", "images.web.tag=dev")...)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}

	for _, trace := range []string{
		"csi.cert-manager.io", // the driver
		"certificaterequests", // the permission to ask
		"trustDomain",         // the configuration block
		"identity",            // the volume and its mount
		"tls:",                // the block itself
	} {
		if strings.Contains(out, trace) {
			t.Errorf("the default render mentions %q; with the transport off it must carry no trace of it", trace)
		}
	}
}

// Turned on, each of those appears — otherwise the test above passes because
// the feature does not work at all.
func TestTransportOnRendersWhatThePlatformNeeds(t *testing.T) {
	out, err := render(t, defaults("--set", "images.web.tag=dev",
		"--set", "tls.mode=permissive",
		"--set", "tls.components.urls.mode=strict",
		"--set", "tls.trustDomain=example.internal",
		"--set", "tls.peers.redirect[0].namespace=shop",
		"--set", "tls.peers.redirect[0].serviceAccount=web")...)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}

	for _, want := range []string{
		"spiffe.csi.cert-manager.io",
		"certificaterequests",
		"trustDomain: example.internal",
		"serviceAccount: web",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the render is missing %q, so the platform has nothing to act on", want)
		}
	}
}

// A trust domain is required the moment the transport is on. Without it a
// peer from ANY trust domain is admitted, which is a service that looks
// authenticated and is not.
// Transport on with NOBODY on any allow-list renders configuration the
// binaries accept.
//
// That combination is the DEFAULT — an empty list is what a service nobody
// has been granted looks like — and it was broken: `peers:` followed by an
// empty range renders a key with nothing under it, which is YAML null, not
// an empty list. Every binary refused it at start-up with "tls.peers: got
// null, want array" and crash-looped, and the chart rendered, installed and
// reported progress the whole time.
//
// A render test would not have caught it; this validates what each binary
// would actually read.
func TestTransportOnWithNoPeersIsStillValid(t *testing.T) {
	// `strict` is the URL service's alone — see TestRedirectIsNeverStrict —
	// so it is reached through the per-component override.
	for name, mode := range map[string][]string{
		"permissive": {"--set", "tls.mode=permissive"},
		"strict":     {"--set", "tls.mode=permissive", "--set", "tls.components.urls.mode=strict"},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := render(t, defaults(append([]string{
				"--set", "images.web.tag=dev",
				"--set", "tls.trustDomain=example.test",
			}, mode...)...)...)
			if err != nil {
				t.Fatalf("the chart does not render: %v\n%s", err, out)
			}
			for _, tc := range rendered() {
				t.Run(tc.file, func(t *testing.T) {
					// The assertion is the binary's own: validate what
					// the chart rendered with the schema the process
					// reads at start-up. A string check on the rendered
					// YAML would be checking indentation, which is not
					// what broke.
					doc := conformance.ConfigMapData(t, []byte(out), tc.file)
					conformance.ValidDocument(t, doc, tc.schema())
				})
			}
		})
	}
}

func TestTransportOnWithoutATrustDomainIsRefused(t *testing.T) {
	out, err := render(t, defaults("--set", "images.web.tag=dev", "--set", "tls.mode=permissive")...)
	if err == nil {
		t.Fatalf("a render with no trust domain was accepted:\n%s", out)
	}

	if !strings.Contains(out, "tls.trustDomain is required") {
		t.Errorf("the refusal does not say what is missing: %s", out)
	}
}

// Permissive means two ports, on the pod and on the Service alike. One
// listener cannot be both, and a Service that exposes only one of them makes
// the migration state unusable.
func TestPermissiveServesBothPorts(t *testing.T) {
	out, err := render(t, defaults("--set", "images.web.tag=dev",
		"--set", "tls.mode=permissive",
		"--set", "tls.trustDomain=example.internal")...)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}

	var service string

	for _, doc := range strings.Split(out, "\n---\n") {
		if docKind(doc) == "Service" && strings.Contains(docName(doc), "redirect") {
			service = doc
		}
	}

	if service == "" {
		t.Fatal("no redirect Service rendered")
	}

	for _, port := range []string{"name: http", "name: https"} {
		if !strings.Contains(service, port) {
			t.Errorf("the Service does not carry %q, so one side of the migration is unreachable", port)
		}
	}
}

// The site and the resolver are DIFFERENT rules, and the named one is the
// site.
//
// A policy — for sign-in, for CSRF, for rate limiting — targets a rule by
// name. Attach it to the resolver and every short link demands a sign-in
// before it resolves, which is not a short link; leave the site unnamed and
// the policy protects nothing while reporting itself accepted. Both
// failures are silent and they are the same mistake pointing opposite ways.
//
// Found on a cluster: a policy whose target named a route this chart does
// not render, sitting "Accepted" beside a front end that answered 404
// because nothing routed to it at all.
func TestTheSiteAndTheResolverAreSeparateRules(t *testing.T) {
	out, err := render(t, defaults(
		"--set", "route.enabled=true",
		"--set", "route.hostname=example.test",
		"--set", "route.parentRef.name=business",
	)...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}

	var route map[string]any
	for _, doc := range strings.Split(out, "\n---") {
		var m map[string]any
		if err := yaml.Unmarshal([]byte(doc), &m); err != nil || m == nil {
			continue
		}
		if m["kind"] == "HTTPRoute" {
			route = m
			break
		}
	}
	if route == nil {
		t.Fatal("no HTTPRoute in the render")
	}

	// The route is named for the release. A policy targets a route by
	// name, so this is interface, not an internal detail.
	meta, _ := route["metadata"].(map[string]any)
	if got := meta["name"]; got != "example" {
		t.Errorf("the route is named %q; a platform's policy targets this name", got)
	}

	rules, _ := route["spec"].(map[string]any)["rules"].([]any)
	if len(rules) != 2 {
		t.Fatalf("expected two rules — the site and the resolver — got %d", len(rules))
	}

	backendOf := map[string]string{}
	pathOf := map[string]string{}
	for _, r := range rules {
		rule, _ := r.(map[string]any)
		name, _ := rule["name"].(string)
		refs, _ := rule["backendRefs"].([]any)
		first, _ := refs[0].(map[string]any)
		backendOf[name], _ = first["name"].(string)
		matches, _ := rule["matches"].([]any)
		m0, _ := matches[0].(map[string]any)
		path, _ := m0["path"].(map[string]any)
		pathOf[name], _ = path["value"].(string)
	}

	// `app` is the DEFAULT of route.ruleName, and it must be the site:
	// that is the rule a sign-in policy is pointed at.
	if backendOf["app"] != "example-web" {
		t.Errorf("the rule a policy attaches to serves %q, not the site", backendOf["app"])
	}
	if pathOf["app"] != "/" {
		t.Errorf("the site rule matches %q, not the site root", pathOf["app"])
	}

	// The resolver is a separate rule, so protecting the site does not
	// lock it.
	if backendOf["redirect"] != "example-redirect" {
		t.Errorf("the resolver rule serves %q", backendOf["redirect"])
	}
	if pathOf["redirect"] != "/r/" {
		t.Errorf("the resolver rule matches %q", pathOf["redirect"])
	}
}

// tlsOf reads the `tls` block out of one rendered configuration file, as the
// binary that owns it would: mode, the authenticated address (permissive
// only) and the allow-list. A file with no block returns a nil map.
func tlsOf(t *testing.T, out, file string) map[string]any {
	t.Helper()

	var doc map[string]any
	if err := yaml.Unmarshal(conformance.ConfigMapData(t, []byte(out), file), &doc); err != nil {
		t.Fatalf("%s is not YAML: %v", file, err)
	}
	block, _ := doc["tls"].(map[string]any)
	return block
}

// urlsAddressOf is the address a caller (`web`, `stat`) dials the URL service
// at, which follows the URL SERVICE's effective mode and nothing else.
func urlsAddressOf(t *testing.T, out, file string) string {
	t.Helper()

	var doc struct {
		Urls struct{ Address string } `yaml:"urls"`
	}
	if err := yaml.Unmarshal(conformance.ConfigMapData(t, []byte(out), file), &doc); err != nil {
		t.Fatalf("%s is not YAML: %v", file, err)
	}
	return doc.Urls.Address
}

// THE point of the per-component override: `urls` strict while `redirect`
// stays permissive, every file still valid against its binary's schema.
//
// The three things that have to move together are asserted separately, since
// each is a different way for the pair to disagree: the URL service's own
// mode, the port its callers dial (the ordinary one, over TLS), and the
// redirect service, which must NOT have followed it.
func TestUrlsCanBeStrictWhileRedirectStaysPermissive(t *testing.T) {
	out, err := render(t, defaults("--set", "images.web.tag=dev",
		"--set", "tls.mode=permissive",
		"--set", "tls.components.urls.mode=strict",
		"--set", "tls.trustDomain=example.internal",
		"--set", "tls.peers.urls[0].namespace=other",
		"--set", "tls.peers.urls[0].serviceAccount=reader")...)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}

	for _, tc := range rendered() {
		t.Run(tc.file, func(t *testing.T) {
			conformance.ValidDocument(t, conformance.ConfigMapData(t, []byte(out), tc.file), tc.schema())
		})
	}

	if got := tlsOf(t, out, "urls.yaml")["mode"]; got != "strict" {
		t.Errorf("urls.yaml tls.mode = %v, want strict", got)
	}
	if _, ok := tlsOf(t, out, "urls.yaml")["address"]; ok {
		t.Error("urls.yaml names a second listener under strict; there is only the ordinary one")
	}
	redirect := tlsOf(t, out, "redirect.yaml")
	if redirect["mode"] != "permissive" || redirect["address"] != ":8443" {
		t.Errorf("redirect.yaml tls = %v, want permissive on :8443", redirect)
	}

	// Callers dial the URL service's ordinary port, over TLS.
	for _, file := range []string{"web.yaml", "stat.yaml"} {
		if got := urlsAddressOf(t, out, file); got != "https://example-urls:8080" {
			t.Errorf("%s dials the URL service at %q, want https://example-urls:8080", file, got)
		}
		if got := tlsOf(t, out, file)["mode"]; got != "strict" {
			t.Errorf("%s tls.mode = %v, want strict", file, got)
		}
	}

	// The Services follow the pods: only redirect grows a second port.
	for _, doc := range strings.Split(out, "\n---\n") {
		if docKind(doc) != "Service" {
			continue
		}
		hasHTTPS := strings.Contains(doc, "name: https")
		switch {
		case strings.Contains(docName(doc), "redirect") && !hasHTTPS:
			t.Error("the redirect Service lost its authenticated port")
		case strings.Contains(docName(doc), "urls") && hasHTTPS:
			t.Error("the urls Service carries an authenticated second port under strict")
		}
	}
}

// The override defaults to tls.mode, and adding the key changes nothing a
// release that leaves it unset can see: permissive everywhere renders the
// same as permissive with `urls` named permissive explicitly.
func TestUrlsOverrideDefaultsToTheReleaseWideMode(t *testing.T) {
	base := defaults("--set", "images.web.tag=dev", "--set", "tls.mode=permissive", "--set", "tls.trustDomain=example.internal")

	implicit, err := render(t, base...)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, implicit)
	}
	explicit, err := render(t, append(base, "--set", "tls.components.urls.mode=permissive")...)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, explicit)
	}
	if implicit != explicit {
		t.Error("naming the release-wide mode explicitly for urls changed the render")
	}
}

// `urls` may be off or permissive beneath a permissive release, and the
// override may also turn a component ON under an off release.
func TestUrlsOverrideCanTurnTheTransportOnForOneComponent(t *testing.T) {
	out, err := render(t, defaults("--set", "images.web.tag=dev",
		"--set", "tls.components.urls.mode=strict",
		"--set", "tls.trustDomain=example.internal")...)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}

	if tlsOf(t, out, "redirect.yaml") != nil {
		t.Error("redirect.yaml carries a tls block although its mode is off")
	}
	if got := tlsOf(t, out, "urls.yaml")["mode"]; got != "strict" {
		t.Errorf("urls.yaml tls.mode = %v, want strict", got)
	}
	// The callers still need an identity to call a strict URL service.
	if !strings.Contains(out, "spiffe.csi.cert-manager.io") {
		t.Error("no identity volume is rendered, so nothing can present a certificate")
	}
}

// Both refusals of a strict redirect, and the two ways of spelling them.
//
// Written down, the SCHEMA refuses it. Inherited (a release-wide strict with
// nothing said for redirect) only the render can, and it says why and what
// to do instead — a bare enum error would name a value and leave the
// operator to work out that the gateway is the reason.
func TestRedirectIsNeverStrict(t *testing.T) {
	cases := map[string]struct {
		set  []string
		want string
	}{
		"explicit": {
			set:  []string{"--set", "tls.mode=permissive", "--set", "tls.components.redirect.mode=strict"},
			want: "tls/components/redirect/mode",
		},
		"inherited": {
			set:  []string{"--set", "tls.mode=strict"},
			want: "redirect cannot be strict",
		},
		"inherited past an override for urls": {
			set:  []string{"--set", "tls.mode=strict", "--set", "tls.components.urls.mode=strict"},
			want: "redirect cannot be strict",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			out, err := render(t, defaults(append([]string{
				"--set", "images.web.tag=dev",
				"--set", "tls.trustDomain=example.internal",
			}, tc.set...)...)...)
			if err == nil {
				t.Fatalf("a strict redirect was accepted:\n%s", out)
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("the refusal does not say %q: %s", tc.want, out)
			}
		})
	}

	// A release-wide strict IS fine once redirect is named, since nothing
	// is then strict that must not be.
	out, err := render(t, defaults("--set", "images.web.tag=dev",
		"--set", "tls.mode=strict",
		"--set", "tls.components.redirect.mode=permissive",
		"--set", "tls.trustDomain=example.internal")...)
	if err != nil {
		t.Fatalf("a release-wide strict with redirect named permissive was refused: %v\n%s", err, out)
	}
	if got := tlsOf(t, out, "redirect.yaml")["mode"]; got != "permissive" {
		t.Errorf("redirect.yaml tls.mode = %v, want permissive", got)
	}
}

// A per-component key is only for a component that serves. `web` and `stat`
// call out and have no mode of their own, so a key for either is a typo the
// render must refuse rather than ignore.
func TestOnlyServingComponentsHaveATLSMode(t *testing.T) {
	for _, component := range []string{"web", "stat", "log", "migrate"} {
		t.Run(component, func(t *testing.T) {
			out, err := render(t, defaults("--set", "images.web.tag=dev",
				"--set", "tls.mode=permissive",
				"--set", "tls.trustDomain=example.internal",
				"--set", "tls.components."+component+".mode=strict")...)
			if err == nil {
				t.Fatalf("tls.components.%s was accepted:\n%s", component, out)
			}
		})
	}
}

// The empty allow-list under the override renders `[]`, never null — the
// same trap TestTransportOnWithNoPeersIsStillValid guards, reached through
// the new path. `urls` always carries its own release's counter, so the list
// is never empty there; `redirect` is the one that can be, and it must still
// be an array.
func TestPerComponentModeStillRendersEmptyPeersAsAnArray(t *testing.T) {
	out, err := render(t, defaults("--set", "images.web.tag=dev",
		"--set", "tls.mode=permissive",
		"--set", "tls.components.urls.mode=strict",
		"--set", "tls.trustDomain=example.internal")...)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}

	peers, ok := tlsOf(t, out, "redirect.yaml")["peers"].([]any)
	if !ok || len(peers) != 0 {
		t.Errorf("redirect tls.peers = %#v, want an empty array", tlsOf(t, out, "redirect.yaml")["peers"])
	}
}

// serviceAccountsOf maps every Deployment and Job in a render to the account
// it runs as, keyed by component (the name after the release's own prefix).
func serviceAccountsOf(t *testing.T, out string) map[string]string {
	t.Helper()

	got := map[string]string{}

	for _, doc := range strings.Split(out, "\n---\n") {
		if !strings.Contains(doc, "kind: Deployment") && !strings.Contains(doc, "kind: Job") {
			continue
		}

		var m struct {
			Metadata struct{ Name string } `yaml:"metadata"`
			Spec     struct {
				Template struct {
					Spec struct {
						ServiceAccountName string `yaml:"serviceAccountName"`
					} `yaml:"spec"`
				} `yaml:"template"`
			} `yaml:"spec"`
		}
		if err := yaml.Unmarshal([]byte(doc), &m); err != nil {
			t.Fatalf("not YAML: %v", err)
		}

		got[strings.TrimPrefix(m.Metadata.Name, "example-")] = m.Spec.Template.Spec.ServiceAccountName
	}

	return got
}

// peerAccounts is the ServiceAccount names in one file's tls.peers.
func peerAccounts(t *testing.T, out, file string) []string {
	t.Helper()

	peers, _ := tlsOf(t, out, file)["peers"].([]any)
	names := []string{}

	for _, p := range peers {
		names = append(names, p.(map[string]any)["serviceAccount"].(string))
	}

	return names
}

func componentArgs(extra ...string) []string {
	return defaults(append([]string{
		"--set", "images.web.tag=dev",
		"--set", "tls.mode=permissive",
		"--set", "tls.components.urls.mode=strict",
		"--set", "tls.trustDomain=example.internal",
	}, extra...)...)
}

// THE point of the switch: with it on, every component has its own account,
// and the URL service's allow-list is exactly its real internal callers.
func TestEveryComponentRunsAsItsOwnAccount(t *testing.T) {
	out, err := render(t, componentArgs()...)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}

	got := serviceAccountsOf(t, out)
	want := map[string]string{
		"redirect": "example-redirect",
		"urls":     "example-urls",
		"web":      "example-web",
		"stat":     "example-stat",
		"log":      "example-log",
		"migrate":  "example-migrate",
	}

	for c, sa := range want {
		if got[c] != sa {
			t.Errorf("%s runs as %q, want %q (all: %v)", c, got[c], sa, got)
		}
	}

	if got, want := peerAccounts(t, out, "urls.yaml"), []string{"example-web", "example-stat"}; !reflect.DeepEqual(got, want) {
		t.Errorf("urls admits %v, want exactly %v", got, want)
	}

	if got := peerAccounts(t, out, "redirect.yaml"); len(got) != 0 {
		t.Errorf("redirect admits %v internally, want nobody", got)
	}

	// The callers accept an answer only from the URL service's OWN account.
	for _, f := range []string{"web.yaml", "stat.yaml"} {
		if got, want := peerAccounts(t, out, f), []string{"example-urls"}; !reflect.DeepEqual(got, want) {
			t.Errorf("%s accepts an answer from %v, want %v", f, got, want)
		}
	}

	for _, c := range rendered() {
		conformance.ValidDocument(t, conformance.ConfigMapData(t, []byte(out), c.file), c.schema())
	}

	for _, sa := range []string{"example-redirect", "example-urls", "example-web", "example-stat", "example-log"} {
		if !strings.Contains(out, "kind: ServiceAccount\nmetadata:\n  name: "+sa+"\n") {
			t.Errorf("no ServiceAccount %s is created", sa)
		}
	}

	if strings.Contains(out, "example-app") {
		t.Errorf("a shared application account is still rendered")
	}
}

// External grants are the operator's and do not move.
func TestExternalGrantsAndRenamedAccounts(t *testing.T) {
	out, err := render(t, componentArgs(
		"--set", "serviceAccount.components.stat.name=counter",
		"--set", "tls.peers.urls[0].namespace=other",
		"--set", "tls.peers.urls[0].serviceAccount=reader")...)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}

	if got, want := peerAccounts(t, out, "urls.yaml"), []string{"example-web", "counter", "reader"}; !reflect.DeepEqual(got, want) {
		t.Errorf("urls admits %v, want %v", got, want)
	}

	if got := serviceAccountsOf(t, out)["stat"]; got != "counter" {
		t.Errorf("stat runs as %q, want counter", got)
	}
}

// `serviceAccount.app.name` is the account `log` runs as, and nothing else:
// it is what a platform bound the archive bucket's cloud role to, and log is
// the only component that needs it.
func TestTheAppAccountNameIsLogsAndOnlyLogs(t *testing.T) {
	out, err := render(t, componentArgs(
		"--set", "serviceAccount.app.name=archiver",
		"--set", "serviceAccount.app.annotations.example\\.invalid/role=archive")...)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}

	for c, sa := range serviceAccountsOf(t, out) {
		if (sa == "archiver") != (c == "log") {
			t.Errorf("%s runs as %q: only log may run as the app account", c, sa)
		}
	}

	// The cloud-binding annotation lands on log's account alone.
	n := 0
	for _, doc := range strings.Split(out, "\n---\n") {
		var sa struct {
			Kind     string
			Metadata struct {
				Name        string
				Annotations map[string]string
			}
		}
		unmarshalYAML(t, []byte(doc), &sa)
		if sa.Kind == "ServiceAccount" && sa.Metadata.Annotations["example.invalid/role"] == "archive" {
			n++
			if sa.Metadata.Name != "archiver" {
				t.Errorf("the app annotations are on %q, not log's account", sa.Metadata.Name)
			}
		}
	}
	if n != 1 {
		t.Errorf("the app annotations are on %d accounts, want 1 (log's)", n)
	}
}

// THE contract rule (component.md C14): no two workloads of the chart share a
// ServiceAccount, in the default render and in a fully-set one. A workload
// identity is namespace plus account, so sharing one makes two components
// indistinguishable to an allow-list. The migration hook is NOT exempt: its
// rights create tables and must stay off the request path.
func TestNoTwoWorkloadsShareAServiceAccount(t *testing.T) {
	for name, args := range map[string][]string{
		"defaults":   defaults("--set", "images.web.tag=dev"),
		"everything": {"-f", filepath.Join("testdata", "everything.yaml")},
		"identity":   {"-f", filepath.Join("testdata", "per-component.yaml")},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := render(t, args...)
			if err != nil {
				t.Fatalf("render: %v\n%s", err, out)
			}

			byAccount := map[string]string{}

			for c, sa := range serviceAccountsOf(t, out) {
				if sa == "" {
					t.Errorf("%s names no account", c)
				}

				if other, dup := byAccount[sa]; dup {
					t.Errorf("%s and %s both run as %q", other, c, sa)
				}

				byAccount[sa] = c
			}

			if len(byAccount) < 6 {
				t.Errorf("expected five components and the migration, found %v", byAccount)
			}
		})
	}
}

// Redirect authenticates to the broker with its workload identity when asked,
// and ONLY redirect: `stat` and `log` keep their tokens, because the change
// is a pilot on one publisher and a schema that admits the key in a file
// nothing reads would be a field somebody eventually sets.
func TestEventsIdentityReplacesTheTokenForRedirectAlone(t *testing.T) {
	out, err := render(t, defaults("--set", "images.web.tag=dev",
		"--set", "events.auth.audience=nats",
		"--set", "tls.mode=permissive",
		"--set", "tls.trustDomain=example.internal",
		"--set", "events.tls.enabled=true",
		"--set", "events.tls.caConfigMap=broker-ca",
		"--set", "events.tls.serverName=broker.example.internal")...)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}

	redirect := conformance.ConfigMapData(t, []byte(out), "redirect.yaml")
	conformance.ValidDocument(t, redirect, config.Read("redirect.json"))

	for _, want := range []string{
		"caFile: /var/run/events-ca/ca-certificates.crt",
		"serverName: broker.example.internal",
	} {
		if !strings.Contains(string(redirect), want) {
			t.Errorf("redirect.yaml is missing %q:\n%s", want, redirect)
		}
	}

	if strings.Contains(string(redirect), "tokenFile") {
		t.Errorf("redirect.yaml still names a token file: the certificate must be the only credential, or a certificate the broker cannot map falls through to the token path and succeeds as somebody else:\n%s", redirect)
	}

	for _, other := range []string{"stat.yaml", "log.yaml"} {
		doc := conformance.ConfigMapData(t, []byte(out), other)
		if !strings.Contains(string(doc), "tokenFile: /var/run/events/token") {
			t.Errorf("%s lost its token: the identity is redirect's alone", other)
		}

		if strings.Contains(string(doc), "events-ca") {
			t.Errorf("%s was given the broker's trust bundle: the identity is redirect's alone", other)
		}
	}
}

// Off by default, and then the render carries no trace of it: the broker
// trust bundle volume, the config key. A golden would catch it; this names it.
func TestEventsIdentityOffLeavesNoTrace(t *testing.T) {
	out, err := render(t, defaults("--set", "images.web.tag=dev", "--set", "events.auth.audience=nats")...)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}

	for _, trace := range []string{"events-ca", "events-ca/", "serverName"} {
		if strings.Contains(out, trace) {
			t.Errorf("the default render mentions %q; with events.tls off it must carry no trace of it", trace)
		}
	}
}

// The refusals: an identity with nothing mounted, and no trust bundle for the
// broker, each name the setting rather than failing later at a handshake.
func TestEventsIdentityIsRefusedWhereItCannotWork(t *testing.T) {
	for name, tc := range map[string]struct {
		set  []string
		want string
	}{
		"redirect has no identity": {
			set:  []string{"--set", "events.tls.enabled=true", "--set", "events.tls.caConfigMap=broker-ca"},
			want: "redirect has none",
		},
		"no trust bundle for the broker": {
			set: []string{"--set", "tls.mode=permissive", "--set", "tls.trustDomain=example.internal",
				"--set", "events.tls.enabled=true"},
			want: "events.tls.caConfigMap is required",
		},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := render(t, defaults(append([]string{"--set", "images.web.tag=dev"}, tc.set...)...)...)
			if err == nil {
				t.Fatalf("the render was accepted:\n%s", out)
			}

			if !strings.Contains(out, tc.want) {
				t.Errorf("the refusal does not say what is wrong (want %q): %s", tc.want, out)
			}
		})
	}
}

// What a workload that dials the database is handed: the libpq environment the
// platform's PostgreSQL client reads, as parts. No connection URL appears
// anywhere in the render, because a URL is a string a parameter can be dropped
// from on its way to the driver.
func TestTheDatabaseIsParts(t *testing.T) {
	out, err := render(t, defaults("--namespace", "shop", "--set", "images.web.tag=dev")...)
	if err != nil {
		t.Fatalf("does not render: %v\n%s", err, out)
	}
	for _, unwanted := range []string{"postgres://", "postgresql://", "sslmode=require", "DATABASE_PASSWORD", "passwordEnv"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("%q rendered: the connection is parts, and the password is a file", unwanted)
		}
	}
	dialing := 0
	for name, doc := range workloadsOf(t, out) {
		if !dialsTheDatabase(name) {
			continue
		}
		dialing++
		env := telemetryEnvOf(t, doc)
		for key, want := range map[string]string{
			"PGHOST":                    "example-pg-rw.shop.svc." + "cluster." + "local",
			"PGDATABASE":                "url_shortener",
			"PGSSLMODE":                 "verify-full",
			"PGSSLROOTCERT":             "/etc/url-shortener-pg-ca/ca-certificates.crt",
			"CNPG_CLIENT_PASSWORD_FILE": "/etc/url-shortener-pg-password/password",
		} {
			if env[key] != want {
				t.Errorf("%s: %s is %q, want %q", name, key, env[key], want)
			}
		}
	}
	if dialing != 3 {
		t.Errorf("found %d workloads that dial the database, want 3 (urls, redirect, migrate)", dialing)
	}
}

// dialsTheDatabase says whether a workload (by name, in a release called
// "example") is one of the three that hold a database connection.
func dialsTheDatabase(name string) bool {
	return name == "example-urls" || name == "example-redirect" || name == "example-migrate"
}

// workloadsOf parses a render and returns every Deployment and Job by name.
// The tests that follow ask what a workload is HANDED, not how the YAML that
// says so happens to be spelled: a quoting or indentation change in a
// template is not a change to any of the properties below.
func workloadsOf(t *testing.T, out string) map[string]map[string]any {
	t.Helper()

	got := map[string]map[string]any{}
	for _, doc := range documents(t, out) {
		if kind, _ := doc["kind"].(string); kind != "Deployment" && kind != "Job" {
			continue
		}
		meta, _ := doc["metadata"].(map[string]any)
		name, _ := meta["name"].(string)
		got[name] = doc
	}

	return got
}

// podOf is a workload's pod spec.
func podOf(doc map[string]any) map[string]any {
	spec, _ := doc["spec"].(map[string]any)
	template, _ := spec["template"].(map[string]any)
	pod, _ := template["spec"].(map[string]any)

	return pod
}

// mountPathsOf is every path any container of a workload mounts something at.
func mountPathsOf(doc map[string]any) []string {
	var paths []string
	containers, _ := podOf(doc)["containers"].([]any)
	for _, c := range containers {
		mounts, _ := c.(map[string]any)["volumeMounts"].([]any)
		for _, m := range mounts {
			path, _ := m.(map[string]any)["mountPath"].(string)
			paths = append(paths, path)
		}
	}

	return paths
}

// secretNamesOf is every Secret a workload's volumes read.
func secretNamesOf(doc map[string]any) []string {
	var names []string
	volumes, _ := podOf(doc)["volumes"].([]any)
	for _, v := range volumes {
		secret, _ := v.(map[string]any)["secret"].(map[string]any)
		if name, ok := secret["secretName"].(string); ok {
			names = append(names, name)
		}
	}

	return names
}

// Each workload logs in as ITS role, with that role's Secret, and no other:
// the services as the runtime role, the migration as the owner.
func TestEachWorkloadGetsItsOwnRolesCredential(t *testing.T) {
	out, err := render(t, defaults("--set", "images.web.tag=dev")...)
	if err != nil {
		t.Fatal(err)
	}
	workloads := workloadsOf(t, out)
	for _, tc := range []struct {
		workload, role, secret string
	}{
		{"example-urls", "url_shortener_app", "example-pg-runtime"},
		{"example-redirect", "url_shortener_app", "example-pg-runtime"},
		{"example-migrate", "url_shortener_owner", "example-pg-app"},
	} {
		doc, ok := workloads[tc.workload]
		if !ok {
			t.Errorf("no workload named %q", tc.workload)
			continue
		}
		if got := telemetryEnvOf(t, doc)["PGUSER"]; got != tc.role {
			t.Errorf("%s: PGUSER is %q, not %s", tc.workload, got, tc.role)
		}
		if got := secretNamesOf(doc); len(got) != 1 || got[0] != tc.secret {
			t.Errorf("%s: the password Secrets are %v, not exactly %s", tc.workload, got, tc.secret)
		}
		if !strings.Contains(fmt.Sprint(podOf(doc)["volumes"]), "path:password") {
			t.Errorf("%s: the password is not projected to a file", tc.workload)
		}
	}
}

// verify-full is the only setting. `require` is refused with the reason
// rather than rendered into a Deployment the client would refuse to start,
// and a missing root is refused too: there would be nothing to verify against.
func TestDatabaseTLSIsVerifyFullOrNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"require": {
			args: []string{"--set", "database.tls.mode=require"},
			want: "verify-full",
		},
		"no root": {
			args: []string{"--set", "database.tls.rootCA.configMapName="},
			want: "database.tls.rootCA.configMapName is required",
		},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := render(t, defaults(append([]string{"--set", "images.web.tag=dev"}, tc.args...)...)...)
			if err == nil {
				t.Fatalf("the render was accepted:\n%s", out)
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("the refusal does not say what is wrong (want %q): %s", tc.want, out)
			}
		})
	}

	// A platform that already sets the one accepted value keeps rendering.
	if out, err := render(t, defaults("--set", "database.tls.mode=verify-full", "--set", "images.web.tag=dev")...); err != nil {
		t.Errorf("mode=verify-full is refused: %v\n%s", err, out)
	}
}

// The host is the fully-qualified name (the only form a server certificate
// carries) in the release's namespace, with the cluster's DNS suffix, and the
// root is mounted as a directory into exactly the three workloads that dial
// the database.
func TestDatabaseHostAndRoot(t *testing.T) {
	out, err := render(t, defaults(
		"--namespace", "shop",
		"--set", "database.clusterDomain=cluster.example",
		"--set", "images.web.tag=dev",
	)...)
	if err != nil {
		t.Fatalf("does not render: %v\n%s", err, out)
	}
	hosts, roots, passwords := 0, 0, 0
	for name, doc := range workloadsOf(t, out) {
		if telemetryEnvOf(t, doc)["PGHOST"] == "example-pg-rw.shop.svc.cluster.example" {
			hosts++
		}
		for _, path := range mountPathsOf(doc) {
			switch path {
			case "/etc/url-shortener-pg-ca":
				roots++
			case "/etc/url-shortener-pg-password":
				passwords++
			}
		}
		if !dialsTheDatabase(name) && (telemetryEnvOf(t, doc)["PGHOST"] != "" || len(secretNamesOf(doc)) != 0) {
			t.Errorf("%s holds a database connection or a password, and does not dial the database", name)
		}
	}
	if hosts != 3 {
		t.Errorf("the qualified host is set %d times, want 3 (urls, redirect, migrate)", hosts)
	}
	// urls, redirect, migrate: each mounts it; nothing else does.
	if roots != 3 {
		t.Errorf("the root is mounted %d times, want 3 (urls, redirect, migrate)", roots)
	}
	if passwords != 3 {
		t.Errorf("a password is mounted %d times, want 3 (urls, redirect, migrate)", passwords)
	}
	if strings.Contains(out, "subPath") {
		t.Error("a subPath mount does not follow a rotation of the ConfigMap or the Secret")
	}

	// A host that is already qualified is left alone.
	out, err = render(t, defaults("--set", "database.host=pg-rw.db.svc.example", "--set", "images.web.tag=dev")...)
	if err != nil {
		t.Fatal(err)
	}
	for name, doc := range workloadsOf(t, out) {
		if dialsTheDatabase(name) && telemetryEnvOf(t, doc)["PGHOST"] != "pg-rw.db.svc.example" {
			t.Errorf("%s: a qualified host was rewritten to %q", name, telemetryEnvOf(t, doc)["PGHOST"])
		}
	}
}

// stat has no database, so it must not be handed a credential for one.
func TestStatHasNoDatabasePassword(t *testing.T) {
	out, err := render(t, defaults("--set", "images.web.tag=dev")...)
	if err != nil {
		t.Fatal(err)
	}
	for _, doc := range strings.Split(out, "\n---\n") {
		if strings.Contains(doc, "app.kubernetes.io/component: stat") &&
			strings.Contains(doc, "kind: Deployment") &&
			(strings.Contains(doc, "database-password") || strings.Contains(doc, "PGHOST")) {
			t.Error("stat carries a database credential or connection")
		}
	}
}

// The cluster's DNS suffix defaults to the one every cluster has unless told
// otherwise.
func TestDatabaseClusterDomainDefault(t *testing.T) {
	out, err := render(t, defaults("--namespace", "shop")...)
	if err != nil {
		t.Fatal(err)
	}
	if want := "example-pg-rw.shop.svc." + "cluster." + "local"; !strings.Contains(out, want) {
		t.Errorf("the default suffix is not applied; want %q", want)
	}
}

// The front end's CSP is configured from the chart and rendered into the
// file the binary validates. A value that stopped reaching it would leave a
// page on the default policy with nothing to say so.
func TestTheContentSecurityPolicyReachesTheFrontEndConfiguration(t *testing.T) {
	out, err := render(t, defaults("--set", "images.web.tag=dev",
		"--set", "web.csp.mode=enforce",
		"--set", "web.csp.connectSrc[0]=https://collector.example")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	var web struct {
		Csp struct {
			Mode       string
			ConnectSrc []string `yaml:"connectSrc"`
		}
	}
	unmarshalYAML(t, conformance.ConfigMapData(t, []byte(out), "web.yaml"), &web)
	if web.Csp.Mode != "enforce" || len(web.Csp.ConnectSrc) != 1 || web.Csp.ConnectSrc[0] != "https://collector.example" {
		t.Errorf("web.yaml's csp is %+v, want mode enforce and connectSrc [https://collector.example]", web.Csp)
	}
}

func TestAnOriginThatIsNotAnOriginIsRefusedForTheContentSecurityPolicy(t *testing.T) {
	out, err := render(t, defaults("--set", "images.web.tag=dev",
		"--set", "web.csp.connectSrc[0]=https://collector.example; script-src *")...)
	if err == nil {
		t.Fatalf("a directive smuggled through connectSrc rendered:\n%s", out)
	}
}

// Browser telemetry is off unless asked for: a default render has no `faro`
// block at all, so nothing changes for anyone who does not set it.
func TestBrowserTelemetryIsOffByDefaultAndRendersWhenEnabled(t *testing.T) {
	out, err := render(t, defaults("--set", "images.web.tag=dev")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	if strings.Contains(out, "faro:") {
		t.Errorf("a default render carries a faro block")
	}

	out, err = render(t, defaults("--set", "images.web.tag=dev",
		"--set", "web.faro.enabled=true",
		"--set", "web.faro.collectorUrl=https://collector.example/collect",
		"--set-json", "web.faro.sampleRate=0.5")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	var web struct {
		Faro struct {
			Enabled      bool
			CollectorURL string  `yaml:"collectorUrl"`
			SampleRate   float64 `yaml:"sampleRate"`
		}
	}
	unmarshalYAML(t, conformance.ConfigMapData(t, []byte(out), "web.yaml"), &web)
	if !web.Faro.Enabled || web.Faro.CollectorURL != "https://collector.example/collect" || web.Faro.SampleRate != 0.5 {
		t.Errorf("web.yaml's faro is %+v, want enabled with the collector given and a sample rate of 0.5", web.Faro)
	}
}

// The header's account corner is off unless asked for: a default render has no
// `account` key, and with both paths the front end's file carries them and still
// satisfies the schema the binary validates against.
func TestTheSignedInAccountIsOffByDefaultAndRendersWhenBothPathsAreSet(t *testing.T) {
	type account struct {
		WhoamiPath  string `yaml:"whoamiPath"`
		SignOutPath string `yaml:"signOutPath"`
	}
	read := func(args ...string) *account {
		t.Helper()
		out, err := render(t, defaults(append([]string{"--set", "images.web.tag=dev"}, args...)...)...)
		if err != nil {
			t.Fatalf("the chart does not render: %v\n%s", err, out)
		}
		data := conformance.ConfigMapData(t, []byte(out), "web.yaml")
		conformance.ValidDocument(t, data, config.Read("web.json"))
		var web struct{ Account *account }
		unmarshalYAML(t, data, &web)
		return web.Account
	}

	if got := read(); got != nil {
		t.Errorf("a default render carries web.yaml account = %+v", *got)
	}
	got := read("--set", "web.account.whoamiPath=/_session/whoami", "--set", "web.account.signOutPath=/_session/signout")
	if got == nil || *got != (account{WhoamiPath: "/_session/whoami", SignOutPath: "/_session/signout"}) {
		t.Errorf("web.yaml's account is %+v, want the two session paths", got)
	}
}

func TestAnAccountPathThatIsHalfGivenOrLeavesTheOriginIsRefused(t *testing.T) {
	ok := "/_session/whoami"
	for name, paths := range map[string][2]string{
		"no sign-out":       {ok, ""},
		"no whoami":         {"", ok},
		"another origin":    {ok, "https://elsewhere.example/signout"},
		"protocol relative": {ok, "//elsewhere.example/signout"},
		"backslash":         {ok, `/\\elsewhere.example`},
		"query":             {ok, "/signout?next=x"},
		"relative":          {"whoami", ok},
	} {
		out, err := render(t, defaults("--set", "images.web.tag=dev",
			"--set-string", "web.account.whoamiPath="+paths[0],
			"--set-string", "web.account.signOutPath="+paths[1])...)
		if err == nil {
			t.Errorf("%s: rendered, want a refusal:\n%s", name, out)
		}
	}
}

// The admin endpoints of the front end are off unless asked for: a default
// render has no `admin` key at all, so nothing changes for anyone who does not
// set it, and the front end reads the absence as off.
func TestAdminEndpointsAreOffByDefaultAndRenderOnlyWhenEnabled(t *testing.T) {
	out, err := render(t, defaults("--set", "images.web.tag=dev")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	var web struct {
		Admin *struct{ Enabled bool }
	}
	unmarshalYAML(t, conformance.ConfigMapData(t, []byte(out), "web.yaml"), &web)
	if web.Admin != nil {
		t.Errorf("a default render carries web.yaml admin = %+v", *web.Admin)
	}

	out, err = render(t, defaults(append([]string{"--set", "images.web.tag=dev"}, adminOnArgs...)...)...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	web.Admin = nil
	unmarshalYAML(t, conformance.ConfigMapData(t, []byte(out), "web.yaml"), &web)
	if web.Admin == nil || !web.Admin.Enabled {
		t.Errorf("web.yaml admin = %+v, want enabled", web.Admin)
	}
	conformance.ValidDocument(t, conformance.ConfigMapData(t, []byte(out), "web.yaml"), config.Read("web.json"))

	if out, err := render(t, defaults("--set", "images.web.tag=dev", "--set", "web.admin.enabled=yes")...); err == nil {
		t.Errorf("a switch that is not a boolean was accepted:\n%s", out)
	}
}

// One rule of the HTTPRoute, as far as the admin marker is concerned.
type routeRule struct {
	Name    string `yaml:"name"`
	Matches []struct {
		Path struct{ Type, Value string }
	} `yaml:"matches"`
	Filters []struct {
		Type                  string `yaml:"type"`
		RequestHeaderModifier struct {
			Set    []struct{ Name, Value string }
			Remove []string
		} `yaml:"requestHeaderModifier"`
	} `yaml:"filters"`
	BackendRefs []struct{ Name string } `yaml:"backendRefs"`
}

// The rules of the release's one HTTPRoute, by name.
func routeRules(t *testing.T, args ...string) ([]routeRule, error) {
	t.Helper()

	out, err := render(t, defaults(append([]string{"--set", "images.web.tag=dev"}, args...)...)...)
	if err != nil {
		return nil, fmt.Errorf("%w\n%s", err, out)
	}

	for _, doc := range strings.Split(out, "\n---\n") {
		if !strings.Contains(doc, "kind: HTTPRoute") {
			continue
		}

		var route struct {
			Spec struct {
				Rules []routeRule `yaml:"rules"`
			} `yaml:"spec"`
		}
		unmarshalYAML(t, []byte(doc), &route)

		return route.Spec.Rules, nil
	}

	t.Fatalf("no HTTPRoute rendered:\n%s", out)

	return nil, nil
}

// The marker is only believable if the route sets it on one rule and removes
// it from every other: a client's own copy must not survive any path that is
// not the admin one. True even while the admin rule is not rendered.
func requireStripsTheMarker(t *testing.T, r routeRule) {
	t.Helper()

	for _, f := range r.Filters {
		if f.Type == "RequestHeaderModifier" && slices.Equal(f.RequestHeaderModifier.Remove, []string{"x-urlshortener-route"}) &&
			len(f.RequestHeaderModifier.Set) == 0 {
			return
		}
	}

	t.Errorf("rule %q does not remove x-urlshortener-route: a client could forge the admin marker through it", r.Name)
}

var routeOn = []string{"--set", "route.enabled=true", "--set", "route.parentRef.name=gw"}

// The web policy the admin endpoints require: the gateway's data plane, as one
// peer.
var webPolicyOn = []string{"--set", "networkPolicy.web.enabled=true",
	"--set", "networkPolicy.web.from[0].namespaceSelector.matchLabels.kubernetes\\.io/metadata\\.name=gateways",
	"--set", "networkPolicy.web.from[0].podSelector.matchLabels.app\\.kubernetes\\.io/name=gateway-proxy"}

// Everything the switch needs: the route, the web policy, the switch.
var adminOnArgs = slices.Concat(routeOn, webPolicyOn, []string{"--set", "web.admin.enabled=true"})

// By default there is no admin rule, and every rule that does exist removes
// the marker already, so the door is closed before anyone opens it.
func TestTheRouteHasNoAdminRuleByDefaultAndEveryRuleStripsTheMarker(t *testing.T) {
	rules, err := routeRules(t, append(routeOn[:len(routeOn):len(routeOn)],
		"--set", "route.faro.enabled=true", "--set", "route.faro.backend.name=collector",
		"--set", "route.faro.backend.port=12347", "--set", "route.faro.rewritePath=/collect")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v", err)
	}

	var names []string
	for _, r := range rules {
		names = append(names, r.Name)
		if r.Name == "admin" {
			t.Errorf("a default render carries the admin rule")
		}
		for _, m := range r.Matches {
			if strings.Contains(m.Path.Value, "admin") {
				t.Errorf("rule %q matches %q by default", r.Name, m.Path.Value)
			}
		}
		requireStripsTheMarker(t, r)
	}

	if want := []string{"redirect", "faro", "app"}; !slices.Equal(names, want) {
		t.Errorf("the rules are %v, want %v", names, want)
	}

	// The telemetry rule keeps its rewrite next to the strip: two filters of
	// two types, neither dropped.
	for _, r := range rules {
		if r.Name != "faro" {
			continue
		}

		var types []string
		for _, f := range r.Filters {
			types = append(types, f.Type)
		}

		if !slices.Equal(types, []string{"RequestHeaderModifier", "URLRewrite"}) {
			t.Errorf("the telemetry rule's filters are %v", types)
		}
	}
}

// With the switch on the route gains one more rule: both admin prefixes, the
// marker SET, the same backend as the site. Every other rule still removes it.
func TestTheAdminRuleSetsTheMarkerForBothAdminPrefixesOnly(t *testing.T) {
	rules, err := routeRules(t, adminOnArgs...)
	if err != nil {
		t.Fatalf("the chart does not render: %v", err)
	}

	var admin, app *routeRule
	for i := range rules {
		switch rules[i].Name {
		case "admin":
			admin = &rules[i]
		case "app":
			app = &rules[i]
		default:
			requireStripsTheMarker(t, rules[i])
		}
	}

	if admin == nil || app == nil {
		t.Fatalf("want an admin rule and the site's: %+v", rules)
	}
	requireStripsTheMarker(t, *app)

	var prefixes []string
	for _, m := range admin.Matches {
		if m.Path.Type != "PathPrefix" {
			t.Errorf("the admin rule matches a path of type %q", m.Path.Type)
		}
		prefixes = append(prefixes, m.Path.Value)
	}
	if !slices.Equal(prefixes, []string{"/admin/", "/api/admin/"}) {
		t.Errorf("the admin rule matches %v", prefixes)
	}

	if len(admin.Filters) != 1 || admin.Filters[0].Type != "RequestHeaderModifier" {
		t.Fatalf("the admin rule's filters are %+v", admin.Filters)
	}
	mod := admin.Filters[0].RequestHeaderModifier
	if len(mod.Set) != 1 || mod.Set[0].Name != "x-urlshortener-route" || mod.Set[0].Value != "admin" || len(mod.Remove) != 0 {
		t.Errorf("the admin rule's marker is %+v", mod)
	}

	if len(admin.BackendRefs) != 1 || len(app.BackendRefs) != 1 || admin.BackendRefs[0].Name != app.BackendRefs[0].Name {
		t.Errorf("the admin rule's backend %+v is not the site's %+v", admin.BackendRefs, app.BackendRefs)
	}
	if !strings.HasSuffix(admin.BackendRefs[0].Name, "-web") {
		t.Errorf("the admin rule does not reach the web service: %q", admin.BackendRefs[0].Name)
	}

	// The site's own rule never matches the admin prefixes by name: the
	// longer prefix wins in the API, so the site's `/` is not shadowed.
	if len(app.Matches) != 1 || app.Matches[0].Path.Value != "/" {
		t.Errorf("the site's rule matches %+v", app.Matches)
	}
}

// The name of the admin rule is the interface a policy attaches to, so it is
// a value, and it may not collide with another rule: a name two rules share is
// one the policy finds twice.
func TestTheAdminRuleNameIsAValueAndIsNotShared(t *testing.T) {
	rules, err := routeRules(t, append(adminOnArgs[:len(adminOnArgs):len(adminOnArgs)], "--set", "route.adminRuleName=operators")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v", err)
	}

	var found bool
	for _, r := range rules {
		if r.Name == "admin" {
			t.Errorf("the default name survives an override")
		}
		if r.Name == "operators" {
			found = true
			if len(r.Matches) != 2 {
				t.Errorf("the renamed rule matches %+v", r.Matches)
			}
		}
	}
	if !found {
		t.Errorf("no rule named operators: %+v", rules)
	}

	for _, clash := range []string{"route.ruleName", "route.redirectRuleName"} {
		args := slices.Concat(adminOnArgs, []string{"--set", "route.adminRuleName=taken", "--set", clash + "=taken"})
		if _, err := routeRules(t, args...); err == nil {
			t.Errorf("an admin rule named like %s rendered", clash)
		}
	}

	// The other rules may not share a name either, whatever the admin switch.
	if _, err := routeRules(t, slices.Concat(routeOn, []string{"--set", "route.redirectRuleName=app"})...); err == nil {
		t.Errorf("the resolver and the site rendered under one rule name")
	}
	if _, err := routeRules(t, slices.Concat(routeOn, []string{"--set", "route.faro.enabled=true", "--set", "route.faro.backend.name=c",
		"--set", "route.faro.backend.port=1", "--set", "route.faro.ruleName=app"})...); err == nil {
		t.Errorf("the telemetry rule and the site rendered under one rule name")
	}

	// Off, the name is not used and so cannot clash.
	if _, err := routeRules(t, append(routeOn[:len(routeOn):len(routeOn)], "--set", "route.adminRuleName=app")...); err != nil {
		t.Errorf("an unused admin rule name was refused: %v", err)
	}
}

// The switch cannot be on without what makes the marker believable: with no
// route of this chart nothing sets or strips it, and with no web policy any pod
// could write it. Both are refused, and say why.
func TestTheAdminSwitchWithoutARouteIsRefused(t *testing.T) {
	out, err := render(t, defaults(append([]string{"--set", "images.web.tag=dev", "--set", "web.admin.enabled=true"}, webPolicyOn...)...)...)
	if err == nil {
		t.Fatalf("the admin endpoints were switched on with no route to guard them:\n%s", out)
	}
	if !strings.Contains(out, "web.admin.enabled requires route.enabled") {
		t.Errorf("the refusal does not say what to do:\n%s", out)
	}

	// Off with no route is today's render and stays one.
	if out, err := render(t, defaults("--set", "images.web.tag=dev")...); err != nil {
		t.Fatalf("a default render fails: %v\n%s", err, out)
	}
}

// A pod that can call the web Service directly writes the marker itself and
// skips the gateway, the admin rule and its sign-in policy. The switch is
// therefore refused unless the web ingress policy is on and names the gateway.
func TestTheAdminSwitchWithoutTheWebPolicyIsRefused(t *testing.T) {
	base := slices.Concat([]string{"--set", "images.web.tag=dev"}, routeOn, []string{"--set", "web.admin.enabled=true"})

	for name, extra := range map[string][]string{
		"no policy":                 nil,
		"policy off, with peers":    {"--set", "networkPolicy.web.from[0].podSelector.matchLabels.app=gw"},
		"policy on, no peers":       {"--set", "networkPolicy.web.enabled=true"},
		"policy on, an empty peers": {"--set", "networkPolicy.web.enabled=true", "--set-json", "networkPolicy.web.from=[]"},
	} {
		out, err := render(t, defaults(slices.Concat(base, extra)...)...)
		if err == nil {
			t.Errorf("%s: the admin endpoints were switched on without a web policy:\n%s", name, out)
			continue
		}
		if !strings.Contains(out, "reachable from the gateway alone") && !strings.Contains(out, "requires a non-empty networkPolicy.web.from") {
			t.Errorf("%s: the refusal does not say why:\n%s", name, out)
		}
	}
}

// An empty selector means ALL. With the switch on, a peer that admits more
// than the gateway proxy pods is refused: an empty namespaceSelector (every
// namespace), a podSelector alone (this namespace), a namespaceSelector alone
// (every pod of the gateway's namespace) and an ipBlock (which cannot name the
// proxy). Both selectors, each labelled, is accepted.
func TestTheAdminSwitchRefusesPeersThatAdmitMoreThanTheGateway(t *testing.T) {
	base := slices.Concat([]string{"--set", "images.web.tag=dev"}, routeOn,
		[]string{"--set", "web.admin.enabled=true", "--set", "networkPolicy.web.enabled=true"})

	for name, peer := range map[string]string{
		"an empty namespaceSelector":                     `[{"namespaceSelector":{}}]`,
		"an empty selector pair":                         `[{"namespaceSelector":{},"podSelector":{}}]`,
		"a podSelector only":                             `[{"podSelector":{"matchLabels":{"app":"gw"}}}]`,
		"a namespaceSelector only":                       `[{"namespaceSelector":{"matchLabels":{"ns":"gw"}}}]`,
		"an ipBlock":                                     `[{"ipBlock":{"cidr":"10.0.0.0/8"}}]`,
		"a labelled pair and an empty second":            `[{"namespaceSelector":{"matchLabels":{"ns":"gw"}},"podSelector":{"matchLabels":{"app":"gw"}}},{"podSelector":{}}]`,
		"an empty podSelector with a labelled namespace": `[{"namespaceSelector":{"matchLabels":{"ns":"gw"}},"podSelector":{}}]`,
	} {
		out, err := render(t, defaults(slices.Concat(base, []string{"--set-json", "networkPolicy.web.from=" + peer})...)...)
		if err == nil {
			t.Errorf("%s: rendered with the admin endpoints on:\n%s", name, out)
			continue
		}
		// An ipBlock is refused by the values schema before the template runs;
		// the others are refused by the template, which says why.
		if name != "an ipBlock" && !strings.Contains(out, "name the gateway proxy pods") {
			t.Errorf("%s: the refusal does not say why:\n%s", name, out)
		}
	}

	// Both selectors, labelled by expression or by label, render.
	for name, peer := range map[string]string{
		"labels":      `[{"namespaceSelector":{"matchLabels":{"ns":"gw"}},"podSelector":{"matchLabels":{"app":"gw"}}}]`,
		"expressions": `[{"namespaceSelector":{"matchExpressions":[{"key":"ns","operator":"In","values":["gw"]}]},"podSelector":{"matchLabels":{"app":"gw"}}}]`,
	} {
		out, err := render(t, defaults(slices.Concat(base, []string{"--set-json", "networkPolicy.web.from=" + peer})...)...)
		if err != nil {
			t.Errorf("%s: a narrow peer was refused: %v\n%s", name, err, out)
		}
	}

	// With the switch off, the peers are passed through as they always were.
	out, err := render(t, defaults("--set", "images.web.tag=dev", "--set", "networkPolicy.web.enabled=true",
		"--set-json", `networkPolicy.web.from=[{"podSelector":{}}]`)...)
	if err != nil {
		t.Errorf("the peers were tightened without the admin switch: %v\n%s", err, out)
	}
}

// With the switch on and the policy given, the web pods, and only they, admit
// the configured peers on the one port they serve.
func TestTheWebPolicyAdmitsOnlyTheConfiguredPeers(t *testing.T) {
	out, err := render(t, defaults(append([]string{"--set", "images.web.tag=dev"}, adminOnArgs...)...)...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}

	policies := policiesOf(t, out)
	if len(policies) != 1 {
		t.Fatalf("want exactly the web policy, got %d: %v", len(policies), policies)
	}
	pol, ok := policies["example-web"]
	if !ok {
		t.Fatalf("no policy named example-web: %v", policies)
	}

	spec, _ := pol["spec"].(map[string]any)
	sel, _ := spec["podSelector"].(map[string]any)
	labels, _ := sel["matchLabels"].(map[string]any)
	if len(labels) != 2 || labels["app.kubernetes.io/component"] != "web" || labels["app.kubernetes.io/instance"] != "example" {
		t.Errorf("the policy selects %v, want the web pods of the release and nothing else", labels)
	}
	if types, _ := spec["policyTypes"].([]any); len(types) != 1 || types[0] != "Ingress" {
		t.Errorf("policyTypes = %v, want Ingress only", types)
	}

	peers, ports := peerSelectors(t, pol)
	wantPeers := []string{"namespaceSelector[kubernetes.io/metadata.name=gateways] podSelector[app.kubernetes.io/name=gateway-proxy]"}
	if !slices.Equal(peers, wantPeers) {
		t.Errorf("peers = %v, want %v", peers, wantPeers)
	}
	if !slices.Equal(ports, []string{"TCP/8080"}) {
		t.Errorf("ports = %v, want TCP/8080 only", ports)
	}
}

// The policy is the platform's to turn on: by default there is none, and an
// enabled one with no peers is refused whatever the admin switch says, because
// a rule with no peers admits every source.
func TestTheWebPolicyIsOffByDefaultAndNeverRendersWithoutPeers(t *testing.T) {
	out, err := render(t, defaults("--set", "images.web.tag=dev")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	if strings.Contains(out, "kind: NetworkPolicy") {
		t.Errorf("a default render carries a NetworkPolicy")
	}

	if out, err := render(t, defaults("--set", "images.web.tag=dev", "--set", "networkPolicy.web.enabled=true")...); err == nil {
		t.Errorf("an enabled web policy with no peers rendered:\n%s", out)
	}
}

// LimitsService is narrower than the listener. With the transport on, `urls`
// is told that ONLY this release's web may call it: not stat, not the prober,
// and not an account an operator added to `tls.peers.urls`, which widens the
// listener and nothing else. With the transport off there is no identity to
// name, and the key is absent.
func TestLimitsAreGrantedToTheWebAloneAndOnlyWithTheTransportOn(t *testing.T) {
	var cfg struct {
		Limits *struct {
			Peers []struct {
				Namespace      string
				ServiceAccount string `yaml:"serviceAccount"`
			}
		}
		TLS struct {
			Peers []struct {
				Namespace      string
				ServiceAccount string `yaml:"serviceAccount"`
			}
		} `yaml:"tls"`
	}

	out, err := render(t, defaults("--set", "images.web.tag=dev")...)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}
	unmarshalYAML(t, conformance.ConfigMapData(t, []byte(out), "urls.yaml"), &cfg)
	if cfg.Limits != nil {
		t.Errorf("urls.yaml with the transport off carries limits = %+v", *cfg.Limits)
	}

	out, err = render(t, defaults("--namespace", "shop", "--set", "images.web.tag=dev",
		"--set", "tls.mode=permissive", "--set", "tls.components.urls.mode=strict",
		"--set", "tls.trustDomain=example.internal", "--set", "prober.enabled=true",
		"--set", "tls.peers.urls[0].namespace=other",
		"--set", "tls.peers.urls[0].serviceAccount=reader")...)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}
	cfg.Limits = nil
	unmarshalYAML(t, conformance.ConfigMapData(t, []byte(out), "urls.yaml"), &cfg)
	conformance.ValidDocument(t, conformance.ConfigMapData(t, []byte(out), "urls.yaml"), config.Read("urls.json"))
	if cfg.Limits == nil || len(cfg.Limits.Peers) != 1 ||
		cfg.Limits.Peers[0].Namespace != "shop" || cfg.Limits.Peers[0].ServiceAccount != "example-web" {
		t.Errorf("urls.yaml limits = %+v, want exactly shop/example-web", cfg.Limits)
	}
	// The listener itself still admits the others: the grant is narrower, not
	// the listener's list shortened.
	if len(cfg.TLS.Peers) < 3 {
		t.Errorf("urls.yaml tls.peers = %+v, want web, stat and the added account at least", cfg.TLS.Peers)
	}
}

// The grant to LimitsService is an ACCOUNT, so the web's account must be the
// web's alone once the transport is on: a name shared with another component,
// the prober (switched on or not), the migration, or `default` would let every
// pod running as it set and delete a customer's limit, and nothing else says so.
func TestTheWebAccountMustBeTheWebsAloneWhenLimitsAreGranted(t *testing.T) {
	transport := []string{"--set", "images.web.tag=dev",
		"--set", "tls.mode=permissive", "--set", "tls.components.urls.mode=strict",
		"--set", "tls.trustDomain=example.internal"}
	with := func(name string, extra ...string) (string, error) {
		return render(t, defaults(append(append(append([]string{}, transport...),
			"--set", "serviceAccount.components.web.name="+name), extra...)...)...)
	}

	for _, tc := range []struct {
		name, account string
		extra         []string
	}{
		{"the stat account", "example-stat", nil},
		{"the urls account", "example-urls", nil},
		{"the redirect account", "example-redirect", nil},
		{"the prober account, prober off", "example-prober", nil},
		{"the prober account, prober on", "example-prober", []string{"--set", "prober.enabled=true"}},
		{"the migration account", "example-migrate", nil},
		{"the default account", "default", nil},
	} {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			out, err := with(tc.account, tc.extra...)
			if err == nil {
				t.Fatalf("a web account of %q was accepted:\n%s", tc.account, out)
			}
			if !strings.Contains(out, "serviceAccount") {
				t.Errorf("the refusal does not name what is wrong: %s", out)
			}
		})
	}

	// The refusals this chart's own, not only the older check's: with the
	// prober off the older check does not look at its account.
	if out, _ := with("example-prober"); !strings.Contains(out, "the prober could change a customer's limit") {
		t.Errorf("a web account shared with a prober that is off is not refused by name: %s", out)
	}
	// `default` is refused by the account rules before this check runs; this
	// one says the same, so the grant does not rest on their order.
	if out, _ := with("default"); !strings.Contains(out, `"default"`) {
		t.Errorf("the default account is not refused by name: %s", out)
	}

	out, err := with("shop-frontend")
	if err != nil {
		t.Fatalf("a web account of its own was refused: %v\n%s", err, out)
	}
	if !strings.Contains(out, "serviceAccount: shop-frontend") {
		t.Errorf("urls.yaml does not grant limits to the web's own account:\n%s", out)
	}

	// With the transport off nothing is granted, so nothing is checked: the
	// release renders as it did.
	if out, err := render(t, defaults("--set", "images.web.tag=dev",
		"--set", "serviceAccount.components.web.name=example-prober")...); err != nil {
		t.Errorf("the transport off refused a web account that grants nothing: %v\n%s", err, out)
	}
}

func TestBrowserTelemetryDefaultsToTheSameOriginPathAndRefusesPlainHTTP(t *testing.T) {
	out, err := render(t, defaults("--set", "images.web.tag=dev", "--set", "web.faro.enabled=true")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	var web struct {
		Faro struct {
			CollectorURL string `yaml:"collectorUrl"`
		}
	}
	unmarshalYAML(t, conformance.ConfigMapData(t, []byte(out), "web.yaml"), &web)
	if web.Faro.CollectorURL != "/faro/collect" {
		t.Errorf("the collector is %q, not the same-origin default", web.Faro.CollectorURL)
	}
	if out, err := render(t, defaults("--set", "images.web.tag=dev", "--set", "web.faro.enabled=true",
		"--set", "web.faro.collectorUrl=http://plain.example")...); err == nil {
		t.Fatalf("a plain-HTTP collector was accepted:\n%s", out)
	}
}

// The telemetry rule is optional and PUBLIC: its own rule, exact path, POST
// only, so the site's sign-in policy (which attaches to a rule by name) never
// covers it and nothing else of the collector is exposed through it.
func TestTheTelemetryRouteRuleIsOptionalAndNarrow(t *testing.T) {
	routed := []string{"--set", "images.web.tag=dev", "--set", "route.enabled=true", "--set", "route.parentRef.name=gw"}
	out, err := render(t, defaults(routed...)...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	if strings.Contains(out, "/faro/collect") {
		t.Errorf("a default route carries the telemetry rule")
	}

	out, err = render(t, defaults(append(routed,
		"--set", "route.faro.enabled=true",
		"--set", "route.faro.backend.name=collector",
		"--set", "route.faro.backend.port=12347",
		"--set", "route.faro.rewritePath=/collect")...)...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	for _, want := range []string{"name: faro", "type: Exact", "value: /faro/collect", "method: POST",
		"replaceFullPath: /collect", "name: collector"} {
		if !strings.Contains(out, want) {
			t.Errorf("the render lacks %q", want)
		}
	}

	if out, err := render(t, defaults(append(routed, "--set", "route.faro.enabled=true")...)...); err == nil {
		t.Fatalf("a telemetry rule with no backend rendered:\n%s", out)
	}
}

// The body limit in front of the telemetry rule is the chart's, not the
// platform's: a gateway policy that targets the rule BY NAME and nothing else
// (buffering is incompatible with streaming, which the site and the resolver
// keep), named after the route so a platform that rendered it first sees the
// same object. Off unless a limit is given, and never without the rule.
func TestTheTelemetryRuleCarriesItsOwnBodyLimit(t *testing.T) {
	faro := []string{"--set", "images.web.tag=dev", "--set", "route.enabled=true", "--set", "route.parentRef.name=gw",
		"--set", "route.faro.enabled=true", "--set", "route.faro.backend.name=collector",
		"--set", "route.faro.backend.port=12347"}

	out, err := render(t, defaults(faro...)...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	if strings.Contains(out, "BackendTrafficPolicy") {
		t.Errorf("a telemetry rule with no limit renders a policy")
	}

	// The empty string is the old spelling of "none", and still is one: a
	// platform that passes it keeps rendering, with no policy.
	out, err = render(t, defaults(append(faro[:len(faro):len(faro)], "--set-string", "route.faro.requestBufferLimit=")...)...)
	if err != nil {
		t.Fatalf("an empty limit does not render: %v\n%s", err, out)
	}
	if strings.Contains(out, "BackendTrafficPolicy") {
		t.Errorf("an empty limit renders a policy")
	}

	out, err = render(t, defaults(append(faro, "--set", "route.faro.requestBufferLimit=256Ki")...)...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	for _, want := range []string{"kind: BackendTrafficPolicy", "name: example-faro", "sectionName: faro",
		"kind: HTTPRoute", "limit: 256Ki", "requestBuffer:"} {
		if !strings.Contains(out, want) {
			t.Errorf("the render lacks %q", want)
		}
	}
	if strings.Count(out, "kind: BackendTrafficPolicy") != 1 {
		t.Errorf("want exactly one policy:\n%s", out)
	}

	// The name is the interface: a platform that renders the policy itself
	// today names it `<release>-faro` and targets the route of the release's
	// own name, so the release a platform names `url-shortener` must give
	// exactly those.
	named := exec.Command("helm", append([]string{"template", "url-shortener", chartDir(t, "url-shortener")},
		defaults(append(faro[:len(faro):len(faro)], "--set", "route.faro.requestBufferLimit=256Ki")...)...)...)
	raw, err := named.CombinedOutput()
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, raw)
	}
	for _, want := range []string{"name: url-shortener-faro", "name: url-shortener\n      sectionName: faro"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("a release named url-shortener lacks %q", want)
		}
	}

	// A limit with no rule to bound is not a policy: it would report
	// TargetNotFound and bound nothing.
	out, err = render(t, defaults("--set", "images.web.tag=dev", "--set", "route.enabled=true",
		"--set", "route.parentRef.name=gw", "--set", "route.faro.requestBufferLimit=256Ki")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	if strings.Contains(out, "BackendTrafficPolicy") {
		t.Errorf("a limit without the telemetry rule renders a policy")
	}

	if out, err := render(t, defaults(append(faro, "--set", "route.faro.requestBufferLimit=big")...)...); err == nil {
		t.Fatalf("a limit that is not a quantity rendered:\n%s", out)
	}
}

// Four alert values are absent by default (they shipped as the empty string):
// the interval, the prober's namespace and the remote install's cluster and
// namespace. Absent and the empty string both mean none, and nothing that
// rendered with the empty string stops rendering: a platform that still passes
// it gets the render it got when the default was "", byte for byte.
func TestAnAlertValueLeftOutAndTheEmptyStringRenderTheSame(t *testing.T) {
	for _, tc := range []struct {
		key  string
		base []string
	}{
		{"alerts.interval", []string{"--set", "alerts.enabled=true"}},
		{"alerts.prober.namespace", []string{"--set", "alerts.enabled=true"}},
		{"alerts.remote.namespace", []string{"--set", "alerts.enabled=true"}},
		{"alerts.remote.clusterName", []string{"--set", "alerts.enabled=true"}},
	} {
		t.Run(tc.key, func(t *testing.T) {
			absent, err := render(t, defaults(tc.base...)...)
			if err != nil {
				t.Fatalf("with %s left out the chart does not render: %v\n%s", tc.key, err, absent)
			}
			empty, err := render(t, defaults(append(tc.base[:len(tc.base):len(tc.base)], "--set-string", tc.key+"=")...)...)
			if err != nil {
				t.Fatalf("with %s empty the chart does not render: %v\n%s", tc.key, err, empty)
			}
			if absent != empty {
				t.Errorf("%s left out and empty render differently:\n%s", tc.key, firstDifference(absent, empty))
			}
		})
	}

	// The remote install needs its cluster and namespace, absent or empty.
	remote := []string{"--set", "alerts.remote.enabled=true"}
	for _, missing := range [][]string{
		nil,
		{"--set-string", "alerts.remote.clusterName=", "--set-string", "alerts.remote.namespace="},
		{"--set", "alerts.remote.clusterName=stage"},
		{"--set", "alerts.remote.namespace=url-shortener"},
		{"--set", "alerts.remote.clusterName=stage", "--set-string", "alerts.remote.namespace="},
	} {
		if out, err := render(t, append(remote[:len(remote):len(remote)], missing...)...); err == nil {
			t.Errorf("a remote install without both its cluster and namespace (%v) rendered:\n%s", missing, out)
		}
	}
}

// alertRules renders the chart with the given values and returns the rules of
// its VMRule by alert name, each as {expr, labels}.
func alertRules(t *testing.T, args ...string) (map[string]struct {
	Expr   string            `yaml:"expr"`
	For    string            `yaml:"for"`
	Labels map[string]string `yaml:"labels"`
}, string) {
	t.Helper()

	out, err := render(t, args...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}

	rules := map[string]struct {
		Expr   string            `yaml:"expr"`
		For    string            `yaml:"for"`
		Labels map[string]string `yaml:"labels"`
	}{}
	name := ""
	for _, doc := range strings.Split(out, "\n---\n") {
		var rule struct {
			Kind     string `yaml:"kind"`
			Metadata struct {
				Name string `yaml:"name"`
			} `yaml:"metadata"`
			Spec struct {
				Groups []struct {
					Rules []struct {
						Alert  string            `yaml:"alert"`
						Expr   string            `yaml:"expr"`
						For    string            `yaml:"for"`
						Labels map[string]string `yaml:"labels"`
					} `yaml:"rules"`
				} `yaml:"groups"`
			} `yaml:"spec"`
		}
		if err := yaml.Unmarshal([]byte(doc), &rule); err != nil || rule.Kind != "VMRule" {
			continue
		}
		name = rule.Metadata.Name
		for _, group := range rule.Spec.Groups {
			for _, r := range group.Rules {
				rules[r.Alert] = struct {
					Expr   string            `yaml:"expr"`
					For    string            `yaml:"for"`
					Labels map[string]string `yaml:"labels"`
				}{r.Expr, r.For, r.Labels}
			}
		}
	}

	return rules, name
}

// The product's alerts are the chart's own, off by default, and every one
// reads the series the product pushes under the names a Prometheus-compatible
// store gives them. A rule that selected a metric the services do not export
// would never fire and look healthy, so the names are asserted here against
// what the services' instruments are called (see internal/api/metrics.go, the
// urls service's otelconnect interceptor and the prober's counter).
func TestTheChartRendersItsAlertsOnlyWhenAsked(t *testing.T) {
	out, err := render(t, defaults("--set", "images.web.tag=dev")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	if strings.Contains(out, "VMRule") {
		t.Errorf("a chart with alerts off renders a rule")
	}

	rules, name := alertRules(t, defaults("--set", "images.web.tag=dev", "--set", "alerts.enabled=true",
		"--set", "alerts.prober.namespace=")...)
	if name != "example-alerts" {
		t.Errorf("the rule object is named %q, want example-alerts", name)
	}

	want := map[string]struct {
		severity string
		metrics  []string
	}{
		"UrlShortenerJourneyFailing": {"critical", []string{"probe_journey_total{", `result!="success"`}},
		"UrlShortenerProberAbsent":   {"warning", []string{"absent(probe_journey_total{"}},
		"UrlsRpcLatencyHigh":         {"warning", []string{"rpc_server_call_duration_seconds_bucket", "histogram_quantile(0.99"}},
		"UrlsRpcErrorRatio":          {"warning", []string{"rpc_server_call_duration_seconds_count", "rpc_response_status_code=~"}},
		"RedirectHttp5xxRatio":       {"warning", []string{"http_server_request_duration_seconds_count", `url_shortener_component="redirect"`, `http_response_status_code=~"5.."`}},
		"RedirectHttpLatencyHigh":    {"warning", []string{"http_server_request_duration_seconds_bucket", `url_shortener_component="redirect"`}},
		"WebHttp5xxRatio":            {"warning", []string{"http_server_request_duration_seconds_count", `url_shortener_component="web"`, `http_response_status_code=~"5.."`}},
		"WebHttpLatencyHigh":         {"warning", []string{"http_server_request_duration_seconds_bucket", `url_shortener_component="web"`}},
	}
	if len(rules) != len(want) {
		t.Errorf("the chart renders %d alerts, want %d: %v", len(rules), len(want), rules)
	}
	for alert, w := range want {
		rule, ok := rules[alert]
		if !ok {
			t.Errorf("no alert %s", alert)

			continue
		}
		if rule.Labels["severity"] != w.severity {
			t.Errorf("%s: severity %q, want %q", alert, rule.Labels["severity"], w.severity)
		}
		for _, m := range w.metrics {
			if !strings.Contains(rule.Expr, m) {
				t.Errorf("%s: the expression lacks %q:\n%s", alert, m, rule.Expr)
			}
		}
		// The namespace of the release, and the cluster never mixed: every
		// aggregation keeps k8s_cluster_name (absent() has no aggregation).
		if !strings.Contains(rule.Expr, `k8s_namespace_name="`+"default"+`"`) {
			t.Errorf("%s: the expression does not select the release namespace:\n%s", alert, rule.Expr)
		}
		if strings.Contains(rule.Expr, "sum by (") != strings.Contains(rule.Expr, "sum by (k8s_cluster_name") ||
			strings.Contains(rule.Expr, "by (le") {
			t.Errorf("%s: an aggregation drops k8s_cluster_name:\n%s", alert, rule.Expr)
		}
		if _, ok := rule.Labels["k8s_cluster_name"]; ok {
			t.Errorf("%s: a local rule claims a cluster", alert)
		}
	}
}

// With alerts.remote the chart renders the rules ALONE for an install that is
// evaluated on another cluster: nothing else, none of the values the
// workloads need, the cluster in every selector and on every alert, and a
// name that tells two clusters' rules apart. A render that left a Deployment
// in would create the product a second time on the evaluator's cluster.
func TestTheRemoteAlertsRenderTheRulesAlone(t *testing.T) {
	remote := []string{"--set", "alerts.remote.enabled=true", "--set", "alerts.remote.clusterName=stage",
		"--set", "alerts.remote.namespace=url-shortener", "--set", "alerts.alertLabels.team=example-team"}

	out, err := render(t, remote...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	if got := strings.Count(out, "\nkind: "); got != 1 {
		t.Errorf("a remote render has %d objects, want only the rule:\n%s", got, out)
	}

	rules, name := alertRules(t, remote...)
	if name != "example-alerts-stage" {
		t.Errorf("the remote rule object is named %q, want example-alerts-stage", name)
	}
	if len(rules) == 0 {
		t.Fatalf("no rules")
	}
	for alert, rule := range rules {
		for _, want := range []string{`k8s_cluster_name="stage"`, `k8s_namespace_name="url-shortener"`} {
			if !strings.Contains(rule.Expr, want) {
				t.Errorf("%s: the expression lacks %s:\n%s", alert, want, rule.Expr)
			}
		}
		if rule.Labels["k8s_cluster_name"] != "stage" || rule.Labels["team"] != "example-team" {
			t.Errorf("%s: labels %v", alert, rule.Labels)
		}
	}

	// A remote render needs to know where it is.
	for _, missing := range [][]string{
		{"--set", "alerts.remote.enabled=true", "--set", "alerts.remote.namespace=url-shortener"},
		{"--set", "alerts.remote.enabled=true", "--set", "alerts.remote.clusterName=stage"},
	} {
		if out, err := render(t, missing...); err == nil {
			t.Errorf("a remote render without its cluster or namespace rendered:\n%s", out)
		}
	}

	// Without remote the workloads' own values are still required.
	if out, err := render(t, "--set", "alerts.enabled=true"); err == nil {
		t.Errorf("a local render without a database rendered:\n%s", out)
	}
}

// The product's dashboards are grafana-operator objects, off by default: a
// cluster without the operator has no such kinds, and an object of an unknown
// kind fails the sync. Enabled, they sit under the cluster's folder, select the
// shared Grafana, and the dashboard is safe for someone who sees one namespace:
// valid JSON, no traces panel, every query filtered by the namespace variable.
func TestTheChartRendersItsDashboardsOnlyWhenAsked(t *testing.T) {
	out, err := render(t, defaults("--set", "images.web.tag=dev")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	if strings.Contains(out, "grafana.integreatly.org") {
		t.Errorf("a chart with dashboards off renders a Grafana object")
	}

	on := []string{
		"--set", "observability.dashboards.enabled=true",
		"--set", "observability.dashboards.clusterFolderUID=cl1",
		"--set", "observability.dashboards.datasources.metrics=cl1-metrics",
		"--set", "observability.dashboards.datasources.logs=cl1-logs",
	}
	out, err = render(t, defaults(append([]string{"--set", "images.web.tag=dev"}, on...)...)...)
	if err != nil {
		t.Fatalf("the chart does not render with dashboards on: %v\n%s", err, out)
	}
	if n := strings.Count(out, "\nkind: GrafanaFolder"); n != 1 {
		t.Errorf("%d GrafanaFolder objects, want 1", n)
	}
	// The folder needs the flag as much as the dashboard: the Grafana lives in
	// another namespace, and without it the operator skips the folder.
	if n := strings.Count(out, "allowCrossNamespaceImport: true"); n != 2 {
		t.Errorf("%d objects with allowCrossNamespaceImport: true, want 2 (folder and dashboard)", n)
	}
	_, afterFolder, _ := strings.Cut(out, "\nkind: GrafanaFolder")
	folder, _, _ := strings.Cut(afterFolder, "\n---")
	if !strings.Contains(folder, "allowCrossNamespaceImport: true") {
		t.Errorf("the GrafanaFolder lacks allowCrossNamespaceImport: true:\n%s", folder)
	}
	for _, want := range []string{
		"\nkind: GrafanaDashboard",
		`parentFolderUID: "cl1"`,
		`uid: "cl1-url-shortener"`,
		`folderUID: "cl1-url-shortener"`,
		`"uid": "cl1-url-shortener-overview"`,
		"allowCrossNamespaceImport: true",
		"observability.truvity.io/grafana: shared",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the render lacks %q", want)
		}
	}
	if strings.Contains(out, "product-url-shortener") || strings.Contains(out, "__DASHBOARD_UID__") {
		t.Errorf("the fixed dashboard uid survived, or its placeholder did")
	}
	// The folder is applied (wave 0) before the dashboard (wave 1).
	_, afterDash, _ := strings.Cut(out, "\nkind: GrafanaDashboard")
	dashDoc, _, _ := strings.Cut(afterDash, "\n---")
	if !strings.Contains(folder, `argocd.argoproj.io/sync-wave: "0"`) {
		t.Errorf("the GrafanaFolder is not sync wave 0:\n%s", folder)
	}
	if !strings.Contains(dashDoc, `argocd.argoproj.io/sync-wave: "1"`) {
		t.Errorf("the GrafanaDashboard is not sync wave 1:\n%s", dashDoc)
	}
	if strings.Contains(out, "__DATASOURCE_UID__") || strings.Contains(out, "__LOGS_DATASOURCE_UID__") || strings.Contains(out, "__NAMESPACE__") {
		t.Errorf("a placeholder survived the render")
	}

	var dash map[string]any
	for _, doc := range strings.Split(out, "\n---\n") {
		var obj struct {
			Kind string `yaml:"kind"`
			Spec struct {
				JSON string `yaml:"json"`
			} `yaml:"spec"`
		}
		if err := yaml.Unmarshal([]byte(doc), &obj); err != nil || obj.Kind != "GrafanaDashboard" {
			continue
		}
		if err := json.Unmarshal([]byte(obj.Spec.JSON), &dash); err != nil {
			t.Fatalf("the dashboard is not valid JSON: %v", err)
		}
	}
	if dash == nil {
		t.Fatalf("no GrafanaDashboard in the render")
	}
	if title, _ := dash["title"].(string); !strings.Contains(title, "$cluster") {
		t.Errorf("the title %q does not say the cluster", title)
	}
	for _, v := range dash["templating"].(map[string]any)["list"].([]any) {
		m := v.(map[string]any)
		switch m["name"] {
		case "datasource":
			if cur := m["current"].(map[string]any)["value"]; cur != "cl1-metrics" {
				t.Errorf("the metrics datasource defaults to %v, want cl1-metrics", cur)
			}
		case "logsds":
			if cur := m["current"].(map[string]any)["value"]; cur != "cl1-logs" {
				t.Errorf("the logs datasource defaults to %v, want cl1-logs", cur)
			}
		case "namespace":
			if cur := m["current"].(map[string]any)["value"]; cur != "default" {
				t.Errorf("the namespace defaults to %v, want the release namespace", cur)
			}
		}
	}
	var walk func(panels []any)
	walk = func(panels []any) {
		for _, p := range panels {
			panel := p.(map[string]any)
			if typ, _ := panel["type"].(string); typ == "traces" || strings.Contains(strings.ToLower(panel["title"].(string)), "trace") {
				t.Errorf("panel %q reads traces, which a namespace-only viewer may not", panel["title"])
			}
			if sub, ok := panel["panels"].([]any); ok {
				walk(sub)
			}
			targets, _ := panel["targets"].([]any)
			for _, tg := range targets {
				expr, _ := tg.(map[string]any)["expr"].(string)
				if expr == "" {
					continue
				}
				if !strings.Contains(expr, "$namespace") {
					t.Errorf("panel %q: a query that is not filtered by the namespace variable: %s", panel["title"], expr)
				}
				if strings.Contains(expr, "k8s_namespace_name=~") {
					t.Errorf("panel %q: a regular-expression namespace can sum across namespaces: %s", panel["title"], expr)
				}
			}
		}
	}
	walk(dash["panels"].([]any))

	// What it reads is what the product pushes (see the alerts' list).
	for _, metric := range []string{"http_server_request_duration_seconds_count", "rpc_server_call_duration_seconds_bucket", "kube_deployment_status_replicas_ready", "container_memory_working_set_bytes"} {
		if !strings.Contains(out, metric) {
			t.Errorf("the dashboard does not read %s", metric)
		}
	}

	// Required values, named in the refusal.
	for _, tc := range []struct {
		missing string
		set     []string
	}{
		{"clusterFolderUID", []string{"datasources.metrics=m", "datasources.logs=l"}},
		{"datasources.metrics", []string{"clusterFolderUID=cl1", "datasources.logs=l"}},
		{"datasources.logs", []string{"clusterFolderUID=cl1", "datasources.metrics=m"}},
	} {
		args := []string{"--set", "images.web.tag=dev", "--set", "observability.dashboards.enabled=true"}
		for _, s := range tc.set {
			args = append(args, "--set", "observability.dashboards."+s)
		}
		out, err := render(t, defaults(args...)...)
		if err == nil || !strings.Contains(out, tc.missing+" is required") {
			t.Errorf("enabled without %s: err=%v\n%s", tc.missing, err, out)
		}
	}
	// A folder uid that overflows once the product and -overview are appended is refused by the schema.
	long := append([]string{"--set", "images.web.tag=dev"}, on...)
	long = append(long, "--set", "observability.dashboards.clusterFolderUID=012345678901234568")
	if out, err := render(t, defaults(long...)...); err == nil {
		t.Errorf("a folder uid of 18 characters rendered:\n%s", out)
	}
	fit := append([]string{"--set", "images.web.tag=dev"}, on...)
	fit = append(fit, "--set", "observability.dashboards.clusterFolderUID=01234567890123456")
	if out, err := render(t, defaults(fit...)...); err != nil {
		t.Errorf("a folder uid of 17 characters (a 40-character dashboard uid) is refused: %v\n%s", err, out)
	}

	// The selector can be replaced; the default is gone then.
	sel := append([]string{"--set", "images.web.tag=dev"}, on...)
	sel = append(sel, "--set", "observability.dashboards.instanceSelector.matchLabels.team=blue")
	out, err = render(t, defaults(sel...)...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	if !strings.Contains(out, "team: blue") || strings.Contains(out, "observability.truvity.io/grafana") {
		t.Errorf("the instanceSelector override did not replace the default")
	}

	// A remote alerts render is the rule alone, dashboards on or not.
	remote := append([]string{"--set", "alerts.remote.enabled=true", "--set", "alerts.remote.clusterName=stage", "--set", "alerts.remote.namespace=url-shortener"}, on...)
	out, err = render(t, remote...)
	if err != nil {
		t.Fatalf("the remote render fails: %v\n%s", err, out)
	}
	if strings.Contains(out, "grafana.integreatly.org") {
		t.Errorf("a remote alerts render includes dashboards")
	}
}

// A threshold is a value, a rule can be switched off, and a code list that is
// not a status refuses to render (it would sit inside a regular expression).
func TestTheAlertThresholdsAreValues(t *testing.T) {
	rules, _ := alertRules(t, defaults("--set", "images.web.tag=dev", "--set", "alerts.enabled=true",
		"--set", "alerts.urlsRpcLatency.seconds=7", "--set", "alerts.urlsRpcLatency.for=3m",
		"--set", "alerts.webHttp5xx.enabled=false", "--set", "alerts.urlsRpcErrors.codes=INTERNAL|UNAVAILABLE")...)

	if r := rules["UrlsRpcLatencyHigh"]; !strings.Contains(r.Expr, "> 7") || r.For != "3m" {
		t.Errorf("the latency threshold did not move: %+v", r)
	}
	if _, ok := rules["WebHttp5xxRatio"]; ok {
		t.Errorf("a switched-off alert still renders")
	}
	if r := rules["UrlsRpcErrorRatio"]; !strings.Contains(r.Expr, `=~"INTERNAL|UNAVAILABLE"`) {
		t.Errorf("the error codes did not move: %+v", r)
	}

	if out, err := render(t, defaults("--set", "images.web.tag=dev", "--set", `alerts.urlsRpcErrors.codes=a"b`)...); err == nil {
		t.Errorf("a code list that is not statuses rendered:\n%s", out)
	}
}

// A component that CALLS the URL service over the authenticated transport
// holds everything it needs to trust the answer: the identity volume is
// mounted, and the trust bundle (`caFile`) it verifies the answer against, its
// own certificate and its key are all named UNDER that mount. The front end is
// a Node process that verifies the answer against exactly this bundle and
// nothing else (its built-in roots never include the platform's), so a release
// where this drifts — the file moved, the mount gone — answers 502 on every
// listing while every probe stays green. This holds the wiring release 1.36.0
// rendered: a regression here is a front end that cannot verify its backend.
func TestTheCallersOfTheURLServiceTrustItsAnswers(t *testing.T) {
	out, err := render(t, componentArgs()...)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}

	const mount = "/var/run/identity"
	workloads := workloadsOf(t, out)

	for _, c := range []string{"web", "stat"} {
		block := tlsOf(t, out, c+".yaml")
		if block == nil {
			t.Fatalf("%s has no tls block while the URL service is strict", c)
		}
		if block["mode"] != "strict" {
			t.Errorf("%s tls.mode = %v, want strict", c, block["mode"])
		}
		for key, file := range map[string]string{"caFile": "ca.crt", "certFile": "tls.crt", "keyFile": "tls.key"} {
			if got, want := block[key], mount+"/"+file; got != want {
				t.Errorf("%s tls.%s = %v, want %s", c, key, got, want)
			}
		}

		deploy := workloads["example-"+c]
		if deploy == nil {
			t.Fatalf("no workload example-%s in %v", c, workloads)
		}
		if volumeNamed(podOf(deploy), "identity") == nil {
			t.Errorf("%s does not carry the identity volume, so tls.caFile names a file nothing mounts", c)
		}
		if !slices.Contains(mountPathsOf(deploy), mount) {
			t.Errorf("%s does not mount the identity at %s: %v", c, mount, mountPathsOf(deploy))
		}
	}
}

// Delivery interface step 13: the identity account (the one `serviceAccount.app.name`
// names, `log`'s) is rendered by url-shortener-infra on a primary install, after
// the Pod Identity association, and not by this chart. The platform hands this
// chart the same `tier` it hands the infra chart.
func TestTheIdentityAccountIsLeftToTheInfraChartOnAPrimaryInstall(t *testing.T) {
	accounts := func(out string) map[string]bool {
		got := map[string]bool{}
		for _, m := range documents(t, out) {
			if m["kind"] == "ServiceAccount" {
				got[m["metadata"].(map[string]any)["name"].(string)] = true
			}
		}
		return got
	}
	base := []string{"--set", "images.web.tag=dev", "--set", "serviceAccount.app.name=identity"}

	primary, err := render(t, defaults(append(base, "--set", "tier=primary")...)...)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, primary)
	}
	if got := accounts(primary); got["identity"] || len(got) != 5 {
		t.Errorf("a primary install should render the four other components' accounts and the migration's, not the identity account: %v", got)
	}
	// The Deployment still names it: it must exist before the pods are admitted.
	if !strings.Contains(primary, "serviceAccountName: identity") {
		t.Error("log's workload no longer names its account")
	}

	// The test tier, and the default, render every account as they always did.
	for _, extra := range [][]string{{"--set", "tier=test"}, nil} {
		out, err := render(t, defaults(append(append([]string{}, base...), extra...)...)...)
		if err != nil {
			t.Fatalf("render: %v\n%s", err, out)
		}
		if got := accounts(out); !got["identity"] || len(got) != 6 {
			t.Errorf("%v: a test install should render all five accounts and the migration's: %v", extra, got)
		}
	}

	if out, err := render(t, defaults("--set", "tier=staging")...); err == nil {
		t.Errorf("an unknown tier is accepted:\n%s", out)
	}
	if out, err := render(t, defaults("--set", "serviceAccount.components.log.create=false")...); err == nil {
		t.Errorf("serviceAccount.components.log.create is accepted; the convention has no switch:\n%s", out)
	}
}

// replicasByDeployment lists the replica count of every Deployment of a render.
func replicasByDeployment(t *testing.T, out string) map[string]int {
	t.Helper()
	got := map[string]int{}
	for _, m := range documents(t, out) {
		if m["kind"] != "Deployment" {
			continue
		}
		spec, _ := m["spec"].(map[string]any)
		n, _ := spec["replicas"].(float64)
		if i, ok := spec["replicas"].(int); ok {
			n = float64(i)
		}
		got[docNameOf(m)] = int(n)
	}
	return got
}

func budgetsOf(t *testing.T, out string) []string {
	t.Helper()
	var names []string
	for _, m := range documents(t, out) {
		if m["kind"] == "PodDisruptionBudget" {
			names = append(names, docNameOf(m))
		}
	}
	return names
}

// Delivery interface step 14: `availability` sizes the replicas and the
// PodDisruptionBudget, and absent means `single`.
func TestAvailabilitySizesReplicasAndBudget(t *testing.T) {
	components := []string{"example-redirect", "example-urls", "example-web", "example-stat", "example-log"}

	for name, tc := range map[string]struct {
		set     []string
		replica int
		budgets int
	}{
		"absent is single": {nil, 1, 0},
		"single":           {[]string{"--set", "availability=single"}, 1, 0},
		"high":             {[]string{"--set", "availability=high"}, 2, 5},
		// A budget on one replica can only wedge the drain: none is rendered.
		"explicit disruption": {[]string{"--set", "disruption.enabled=true"}, 1, 0},
		"explicit off":        {[]string{"--set", "availability=high", "--set", "disruption.enabled=false"}, 2, 0},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := render(t, defaults(tc.set...)...)
			if err != nil {
				t.Fatalf("the chart does not render: %v\n%s", err, out)
			}
			got := replicasByDeployment(t, out)
			for _, c := range components {
				if got[c] != tc.replica {
					t.Errorf("%s runs %d replicas, want %d (all: %v)", c, got[c], tc.replica, got)
				}
			}
			if b := budgetsOf(t, out); len(b) != tc.budgets {
				t.Errorf("rendered budgets %v, want %d", b, tc.budgets)
			}
		})
	}
}

// An explicit replica count still wins over what `availability` gives.
func TestAnExplicitReplicaCountWinsOverAvailability(t *testing.T) {
	out, err := render(t, defaults("--set", "availability=high", "--set", "replicas.urls=3", "--set", "replicas.web=0")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	got := replicasByDeployment(t, out)
	if got["example-urls"] != 3 || got["example-web"] != 0 || got["example-redirect"] != 2 {
		t.Errorf("replicas %v: urls must be 3, web 0 and redirect 2 from availability", got)
	}
}

func TestAnUnknownAvailabilityIsRefused(t *testing.T) {
	out, err := render(t, defaults("--set", "availability=extreme")...)
	if err == nil {
		t.Fatalf("availability=extreme was accepted:\n%s", out)
	}
}

// Delivery interface step 15: the owner's credential is
// `database.migration.passwordSecret`, and only the migration Job mounts it.
func TestOnlyTheMigrationJobMountsTheMigrationSecret(t *testing.T) {
	const sentinel = "owner-sentinel"
	out, err := render(t, proberOn("--set", "database.migration.passwordSecret="+sentinel, "--set", "availability=high")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	var seen []string
	for _, m := range documents(t, out) {
		if strings.Contains(fmt.Sprint(m), sentinel) {
			seen = append(seen, fmt.Sprintf("%v %s", m["kind"], docNameOf(m)))
		}
	}
	if len(seen) != 1 || seen[0] != "Job example-migrate" {
		t.Errorf("the migration secret is named by %v, want the migration Job alone", seen)
	}
	conformance.MigrationSecretOnlyInJobs(t, []byte(out), sentinel)
}

// `database.owner` is the deprecated spelling of `database.migration`: read
// when `migration` leaves a key unset, and overridden by it otherwise.
func TestTheDeprecatedOwnerKeysStillReachTheMigration(t *testing.T) {
	base := []string{
		"--set", "database.host=example-pg-rw",
		"--set", "database.tls.rootCA.configMapName=example-root-ca",
		"--set", "database.app.passwordSecret=example-pg-runtime",
		"--set", "events.url=nats://nats.nats.svc:4222",
		"--set", "archive.bucket.name=url-shortener-archive",
	}
	out, err := render(t, append(base, "--set", "database.owner.passwordSecret=old-secret", "--set", "database.owner.role=old_role")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	if !strings.Contains(out, "secretName: old-secret") || !strings.Contains(out, "value: \"old_role\"") {
		t.Errorf("the deprecated owner keys did not reach the migration Job:\n%s", out)
	}

	out, err = render(t, append(base, "--set", "database.owner.passwordSecret=old-secret", "--set", "database.migration.passwordSecret=new-secret")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	if strings.Contains(out, "old-secret") || !strings.Contains(out, "secretName: new-secret") {
		t.Errorf("database.migration must win over database.owner:\n%s", out)
	}

	out, err = render(t, base...)
	if err == nil || !strings.Contains(out, "database.migration.passwordSecret is required") {
		t.Errorf("a render with neither key was not refused with the reason: %v\n%s", err, out)
	}
}

// Admission of link creation is OFF in a release that does not say otherwise:
// the `urls` configuration has no `quota` key at all, so the binary opens
// nothing and asks nothing, and the chart's own default render (the minimal
// golden) is unchanged by the feature. Saying `off` is the same as saying
// nothing.
func TestAdmissionIsOffByDefaultInTheUrlsConfiguration(t *testing.T) {
	out, err := render(t, defaults("--set", "images.web.tag=dev")...)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "quota:") {
		t.Error("a release that never set quota.* renders a quota block")
	}
	out, err = render(t, defaults("--set", "images.web.tag=dev", "--set", "quota.mode=off")...)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "quota:") {
		t.Error("quota.mode=off renders a quota block")
	}
}

// `admin` and `on` reach the `urls` configuration with nothing else named (the
// counters are in the service's own database), and what is rendered is what
// the binary's schema accepts. The refusal fixtures (quota-mode-unknown,
// quota-enabled-key) are the minimal install plus exactly one quota key, so
// this is also what proves they refuse for that key and no other reason.
func TestAdmissionModesAreRenderedIntoTheUrlsConfiguration(t *testing.T) {
	for _, mode := range []string{"admin", "on"} {
		t.Run(mode, func(t *testing.T) {
			testAdmissionMode(t, mode)
		})
	}
}

func testAdmissionMode(t *testing.T, mode string) {
	t.Helper()
	// admin and on need the counters' database, which the platform hands under
	// postgres.extraDatabases.atoom (the render is refused without it).
	out, err := render(t, "-f", filepath.Join("testdata", "minimal.yaml"), "--set", "quota.mode="+mode,
		"--set", "postgres.extraDatabases.atoom.host=pg-atoom-rw",
		"--set", "postgres.extraDatabases.atoom.database=atoom_primary",
		"--set", "postgres.extraDatabases.atoom.ownerSecret=atoom-owner-cert",
		"--set", "postgres.extraDatabases.atoom.appSecret=atoom-app-cert",
		"--set", "postgres.extraDatabases.atoom.serverCASecret=atoom-server-ca")
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	doc := conformance.ConfigMapData(t, []byte(out), "urls.yaml")
	conformance.ValidDocument(t, doc, config.Read("urls.json"))
	if want := "mode: " + mode; !strings.Contains(string(doc), want) && !strings.Contains(string(doc), `mode: "`+mode+`"`) {
		t.Errorf("the urls configuration lacks %q:\n%s", want, doc)
	}
	// Only `urls` asks for admission.
	for _, other := range []string{"redirect.yaml", "web.yaml", "stat.yaml"} {
		if strings.Contains(string(conformance.ConfigMapData(t, []byte(out), other)), "quota:") {
			t.Errorf("%s carries a quota block", other)
		}
	}
}

// renderFixture renders the chart with one of the fixtures of testdata.
func renderFixture(t *testing.T, name string) string {
	t.Helper()
	out, err := render(t, "-f", filepath.Join("testdata", name+".yaml"))
	if err != nil {
		t.Fatalf("the chart does not render %s: %v\n%s", name, err, out)
	}
	return out
}

// workloadsWithAtoom lists the workloads (by name, with the facts that make it
// so) that carry anything of the additional database: a variable with its
// prefix, a volume or a mount named for it, or a Secret of the platform's
// naming for it.
func workloadsWithAtoom(t *testing.T, out string) map[string]bool {
	t.Helper()
	got := map[string]bool{}
	for name, doc := range workloadsOf(t, out) {
		for env := range telemetryEnvOf(t, doc) {
			if strings.HasPrefix(env, "ATOOM_") {
				got[name] = true
			}
		}
		for _, secret := range secretNamesOf(doc) {
			if strings.Contains(secret, "atoom") {
				got[name] = true
			}
		}
		for _, path := range mountPathsOf(doc) {
			if strings.Contains(path, "atoom") {
				got[name] = true
			}
		}
	}
	return got
}

// THE devel shape: quota mode off and no additional database. Nothing of the
// second database may be in the render, beyond what the golden says: a Secret
// that does not exist yet would block a pod, and a connection block would have
// a pod dialling a database that is not there.
func TestModeOffWithoutTheAdditionalDatabaseRendersNothingOfIt(t *testing.T) {
	out := renderFixture(t, "quota-off-no-atoom")

	for _, unwanted := range []string{"atoom", "ATOOM", "extraDatabases", "counters", "customer_limits"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("%q is in a render with quota off and no postgres.extraDatabases.atoom", unwanted)
		}
	}
	if got := workloadsWithAtoom(t, out); len(got) != 0 {
		t.Errorf("workloads carry the second database: %v", got)
	}
	// The main database is untouched: the services and the migration still sign in
	// with their own roles' certificates.
	workloads := workloadsOf(t, out)
	for name, secret := range map[string]string{
		"example-urls":    "primary-pg-role-url-shortener-primary-app",
		"example-migrate": "primary-pg-role-url-shortener-primary-owner",
	} {
		if !slices.Contains(secretNamesOf(workloads[name]), secret) {
			t.Errorf("%s no longer mounts %s", name, secret)
		}
	}
	for _, other := range rendered() {
		if strings.Contains(string(conformance.ConfigMapData(t, []byte(out), other.file)), "counters") {
			t.Errorf("%s names the counters' database", other.file)
		}
	}
}

// With the additional database present and the mode off the migration Job makes
// the schema in it, as its owner; the service still opens nothing.
func TestTheMigrationNeedsTheKeyAndTheServiceNeedsTheMode(t *testing.T) {
	for _, tc := range []struct {
		fixture string
		// migrate and urls say whether each carries the second database.
		migrate, urls bool
	}{
		{"quota-off-no-atoom", false, false},
		{"quota-off-with-atom", true, false},
		{"quota-admin-with-atom", true, true},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			out := renderFixture(t, tc.fixture)
			got := workloadsWithAtoom(t, out)
			if got["example-migrate"] != tc.migrate || got["example-urls"] != tc.urls {
				t.Errorf("the second database is in migrate=%v, urls=%v; want %v and %v", got["example-migrate"], got["example-urls"], tc.migrate, tc.urls)
			}
			// Nothing else ever carries it.
			for name := range got {
				if name != "example-migrate" && name != "example-urls" {
					t.Errorf("%s carries the second database", name)
				}
			}
			cfg := string(conformance.ConfigMapData(t, []byte(out), "migrate.yaml"))
			conformance.ValidDocument(t, []byte(cfg), config.Read("migrate.json"))
			if has := strings.Contains(cfg, "counters:"); has != tc.migrate {
				t.Errorf("the migration configuration names the counters' database: %v, want %v", has, tc.migrate)
			}
		})
	}
}

// What each workload gets of the additional database: the migration Job as the
// database's owner, with the owner's certificate; `urls` as the app role, with
// the app's certificate and not the owner's; both through the same names, as
// parts, verify-full, no password.
func TestTheAdditionalDatabaseIsReachedAsTheRightRole(t *testing.T) {
	out := renderFixture(t, "quota-admin-with-atom")
	workloads := workloadsOf(t, out)
	for _, tc := range []struct {
		workload, user, secret, other string
	}{
		{"example-migrate", "atoom_primary_owner", "primary-pg-role-atoom-primary-owner", "primary-pg-role-atoom-primary-app"},
		{"example-urls", "atoom_primary_app", "primary-pg-role-atoom-primary-app", "primary-pg-role-atoom-primary-owner"},
	} {
		doc := workloads[tc.workload]
		env := telemetryEnvOf(t, doc)
		for key, want := range map[string]string{
			"ATOOM_PGHOST":        "primary-pg-rw.example",
			"ATOOM_PGDATABASE":    "atoom_primary",
			"ATOOM_PGUSER":        tc.user,
			"ATOOM_PGSSLMODE":     "verify-full",
			"ATOOM_PGSSLROOTCERT": "/etc/url-shortener-atoom-pg-ca/ca.crt",
			"ATOOM_PGSSLCERT":     "/etc/url-shortener-atoom-pg-client/tls.crt",
			"ATOOM_PGSSLKEY":      "/etc/url-shortener-atoom-pg-client/tls.key",
		} {
			if env[key] != want {
				t.Errorf("%s: %s is %q, want %q", tc.workload, key, env[key], want)
			}
		}
		if _, ok := env["ATOOM_CNPG_CLIENT_PASSWORD_FILE"]; ok {
			t.Errorf("%s: the additional database has a password", tc.workload)
		}
		secrets := secretNamesOf(doc)
		if !slices.Contains(secrets, tc.secret) {
			t.Errorf("%s does not mount %s: %v", tc.workload, tc.secret, secrets)
		}
		if slices.Contains(secrets, tc.other) {
			t.Errorf("%s mounts %s: each role's certificate goes to its own workload", tc.workload, tc.other)
		}
		// The second connection is beside the first and never over it.
		paths := mountPathsOf(doc)
		if !slices.Contains(paths, "/etc/url-shortener-atoom-pg-client") || !slices.Contains(paths, "/etc/url-shortener-pg-client") {
			t.Errorf("%s: both databases' certificates are mounted at their own paths, got %v", tc.workload, paths)
		}
	}
	// The migration's configuration names the owner and the runtime role.
	cfg := string(conformance.ConfigMapData(t, []byte(out), "migrate.yaml"))
	for _, want := range []string{"ownerRole: atoom_primary_owner", "appRole: atoom_primary_app"} {
		if !strings.Contains(cfg, want) {
			t.Errorf("the migration configuration lacks %q:\n%s", want, cfg)
		}
	}
}

// Further host names serve the short links and nothing else: the site's
// sign-in policy targets the release's own route by name, so any other rule on
// this one would be the site without a sign-in.
func TestLinkHostsServeTheShortLinksAlone(t *testing.T) {
	on := []string{
		"--set", "images.web.tag=dev", "--set", "route.enabled=true", "--set", "route.hostname=example.test",
		"--set", "route.parentRef.name=business",
	}
	parent := []string{
		"--set", "route.linkHosts.parentRef.name=installs", "--set", "route.linkHosts.parentRef.kind=ListenerSet",
		"--set", "route.linkHosts.parentRef.namespace=gateways",
	}
	hosts := []string{
		"--set", "route.linkHosts.hostnames[0]=go.example.test", "--set", "route.linkHosts.hostnames[1]=l.example.test",
	}
	join := func(parts ...[]string) []string {
		var all []string
		for _, p := range parts {
			all = append(all, p...)
		}
		return defaults(all...)
	}

	plain, err := render(t, join(on)...)
	if err != nil {
		t.Fatalf("%v\n%s", err, plain)
	}

	// The platform's half alone changes nothing.
	half, err := render(t, join(on, parent)...)
	if err != nil {
		t.Fatalf("%v\n%s", err, half)
	}
	if half != plain {
		t.Error("a parent with no host name changed the render")
	}

	out, err := render(t, join(on, parent, hosts)...)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}

	type route struct {
		Kind     string                `yaml:"kind"`
		Metadata struct{ Name string } `yaml:"metadata"`
		Spec     struct {
			ParentRefs []map[string]string `yaml:"parentRefs"`
			Hostnames  []string            `yaml:"hostnames"`
			Rules      []routeRule         `yaml:"rules"`
		} `yaml:"spec"`
	}
	var links []route
	for _, doc := range strings.Split(out, "\n---\n") {
		if !strings.Contains(doc, "kind: HTTPRoute") {
			continue
		}
		var r route
		unmarshalYAML(t, []byte(doc), &r)
		if strings.HasSuffix(r.Metadata.Name, "-links") {
			links = append(links, r)
		}
	}
	if len(links) != 1 {
		t.Fatalf("want one links route, got %d:\n%s", len(links), out)
	}

	spec := links[0].Spec
	if got := strings.Join(spec.Hostnames, " "); got != "go.example.test l.example.test" {
		t.Errorf("hostnames = %q", got)
	}
	if len(spec.ParentRefs) != 1 || spec.ParentRefs[0]["name"] != "installs" || spec.ParentRefs[0]["kind"] != "ListenerSet" ||
		spec.ParentRefs[0]["group"] != "gateway.networking.k8s.io" || spec.ParentRefs[0]["namespace"] != "gateways" {
		t.Errorf("parentRefs = %v", spec.ParentRefs)
	}
	if len(spec.Rules) != 1 || len(spec.Rules[0].Matches) != 1 || spec.Rules[0].Matches[0].Path.Value != "/r/" ||
		len(spec.Rules[0].BackendRefs) != 1 || !strings.HasSuffix(spec.Rules[0].BackendRefs[0].Name, "-redirect") {
		t.Errorf("the links route serves more than the short links: %+v", spec.Rules)
	}
	if len(spec.Rules) == 1 && (len(spec.Rules[0].Filters) != 1 ||
		strings.Join(spec.Rules[0].Filters[0].RequestHeaderModifier.Remove, "") != "x-urlshortener-route") {
		t.Errorf("the admin marker is not removed: %+v", spec.Rules[0].Filters)
	}

	if out, err := render(t, join(on, hosts)...); err == nil {
		t.Errorf("host names with no parent were accepted:\n%s", out)
	}
	for _, bad := range []string{"*.example.test", "Go.example.test", "example"} {
		if out, err := render(t, join(on, parent, []string{"--set", "route.linkHosts.hostnames[0]=" + bad})...); err == nil {
			t.Errorf("host name %q was accepted:\n%s", bad, out)
		}
	}
}
