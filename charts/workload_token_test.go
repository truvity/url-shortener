package charts_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/truvity/policy/conformance"

	"github.com/truvity/url-shortener/internal/config"
)

// The base of these tests: the peer listeners accept a workload token in
// `dual`, and the prober sends one (testdata/workload-token-dual.yaml).
func dualValues(extra ...string) []string {
	return append([]string{"-f", filepath.Join("testdata", "workload-token-dual.yaml")}, extra...)
}

// With the mode off (the default, and said out loud) the release is byte for
// byte what it was: no key, no volume, nothing about tokens.
func TestWorkloadTokenOffRendersExactlyAsBefore(t *testing.T) {
	base, err := render(t, defaults()...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, base)
	}
	for name, extra := range map[string][]string{
		"said out loud": {"--set", "workloadToken.mode=off"},
		"lists set, mode off": {"--set", "workloadToken.mode=off", "--set", "workloadToken.audience=x",
			"--set", "workloadToken.issuers[0].issuer=https://oidc.example.com", "--set", "tls.mode=permissive", "--set", "tls.trustDomain=example.invalid"},
	} {
		t.Run(name, func(t *testing.T) {
			off, err := render(t, defaults(extra...)...)
			if err != nil {
				t.Fatalf("the chart does not render: %v\n%s", err, off)
			}
			if strings.Contains(strings.ToLower(withoutComments(off)), "workload") {
				t.Error("a workload-token trace is rendered with the mode off")
			}
			if name == "said out loud" && off != base {
				t.Errorf("mode off is not the default render:\n%s", firstDifference(base, off))
			}
		})
	}
	if strings.Contains(withoutComments(base), "workload") {
		t.Error("the default render mentions workload tokens")
	}
}

// What the dual render hands the binaries is what they accept, and carries what
// the values said, derived: the audience, the callers as pairs, the component's
// own account.
func TestWorkloadTokenConfigurationIsWhatTheBinariesAccept(t *testing.T) {
	out, err := render(t, dualValues()...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	for file, schema := range map[string]string{"urls.yaml": "urls.json", "redirect.yaml": "redirect.json", "prober.yaml": "prober.json"} {
		doc := conformance.ConfigMapData(t, []byte(out), file)
		conformance.ValidDocument(t, doc, config.Read(schema))
		if !strings.Contains(string(doc), "workload") {
			t.Errorf("%s carries nothing about workload tokens", file)
		}
		if file == "prober.yaml" {
			continue
		}
		for _, want := range []string{"mode: dual", "audience: url-shortener-peer", "https://oidc.example.com/id/EXAMPLE",
			"system:serviceaccount:shop:shop-web", "system:serviceaccount:jobs:nightly-report", "maxLifetimeSeconds: 600"} {
			if !strings.Contains(string(doc), want) {
				t.Errorf("%s lacks %q:\n%s", file, want, doc)
			}
		}
		own := "ownSubject: system:serviceaccount:default:example-" + strings.TrimSuffix(file, ".yaml")
		if !strings.Contains(string(doc), own) {
			t.Errorf("%s lacks %q:\n%s", file, own, doc)
		}
	}
}

// A component whose own transport is off has no peer listener, so it gets no
// block, while the other one still does.
func TestWorkloadTokenOnlyWhereThereIsAPeerListener(t *testing.T) {
	out, err := render(t, dualValues("--set", "tls.mode=off", "--set", "prober.enabled=false")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	if strings.Contains(string(conformance.ConfigMapData(t, []byte(out), "redirect.yaml")), "workloadToken") {
		t.Error("redirect has the transport off and was given a workloadToken block")
	}
	if !strings.Contains(string(conformance.ConfigMapData(t, []byte(out), "urls.yaml")), "workloadToken") {
		t.Error("urls is strict and has no workloadToken block")
	}
}

// Each refusal names what is wrong, at render time, not as a crash loop.
func TestWorkloadTokenRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		set  []string
		want string
	}{
		"no audience":            {[]string{"--set", "workloadToken.audience="}, "audience"},
		"no issuers":             {[]string{"--set", "workloadToken.issuers=null"}, "issuer"},
		"no callers":             {[]string{"--set", "workloadToken.callers=null"}, "caller"},
		"the transport off":      {[]string{"--set", "tls.mode=off", "--set", "tls.components.urls.mode=off", "--set", "prober.enabled=false"}, "peer listener"},
		"an unknown mode":        {[]string{"--set", "workloadToken.mode=sometimes"}, "workloadToken"},
		"an unlisted issuer":     {[]string{"--set", "workloadToken.callers[0].issuer=https://oidc.other.example.com"}, "not one of workloadToken.issuers"},
		"urls's own account":     {[]string{"--set", "workloadToken.callers[0].subject=system:serviceaccount:default:example-urls"}, "must not admit itself"},
		"redirect's own account": {[]string{"--set", "workloadToken.callers[0].subject=system:serviceaccount:default:example-redirect"}, "must not admit itself"},
		"the default account":    {[]string{"--set", "workloadToken.callers[0].subject=system:serviceaccount:shop:default"}, "default ServiceAccount"},
		"a wildcard":             {[]string{"--set", "workloadToken.callers[0].subject=system:serviceaccount:shop:*"}, "subject"},
		"not a subject":          {[]string{"--set", "workloadToken.callers[0].subject=alice"}, "subject"},
		"an http issuer":         {[]string{"--set", "workloadToken.issuers[0].issuer=http://oidc.example.com"}, "issuer"},
		"an unknown algorithm":   {[]string{"--set", "workloadToken.issuers[0].algorithms[0]=HS256"}, "algorithms"},
		"a key nothing reads":    {[]string{"--set", "workloadToken.header=X-Token"}, "header"},
		"a prober audience with the transport off": {[]string{"--set", "tls.mode=off", "--set", "tls.components.urls.mode=off", "--set", "workloadToken.mode=off"}, "needs tls.mode"},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := render(t, dualValues(tc.set...)...)
			if err == nil {
				t.Fatalf("rendered, and should not have:\n%s", out)
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("the refusal does not mention %q:\n%s", tc.want, out)
			}
		})
	}
}

// The prober's token: a projected ServiceAccount token of 600 s for the
// audience named, mounted where the prober's configuration says, read by the
// prober's own account (not the namespace's default, which the receiver refuses).
func TestTheProberProjectsAWorkloadToken(t *testing.T) {
	out, err := render(t, dualValues()...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	var deploy map[string]any
	for _, m := range documents(t, out) {
		if m["kind"] == "Deployment" && docNameOf(m) == "example-prober" {
			deploy = m
		}
	}
	if deploy == nil {
		t.Fatalf("no prober Deployment:\n%s", out)
	}
	pod := deploy["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	if got, _ := pod["serviceAccountName"].(string); got != "example-prober" {
		t.Errorf("the prober runs as %q, want its own account", got)
	}
	if got := pod["automountServiceAccountToken"]; got != false {
		t.Errorf("automountServiceAccountToken = %v: the projected token must not turn on the API token", got)
	}
	var found bool
	for _, v := range pod["volumes"].([]any) {
		vol := v.(map[string]any)
		if vol["name"] != "workload-token" {
			continue
		}
		found = true
		src := vol["projected"].(map[string]any)["sources"].([]any)[0].(map[string]any)["serviceAccountToken"].(map[string]any)
		if src["audience"] != "url-shortener-peer" || fmt.Sprint(src["expirationSeconds"]) != "600" || src["path"] != "token" {
			t.Errorf("the projected token is %v", src)
		}
	}
	if !found {
		t.Error("no workload-token volume")
	}
	var mounted bool
	for _, c := range pod["containers"].([]any) {
		for _, m := range c.(map[string]any)["volumeMounts"].([]any) {
			mm := m.(map[string]any)
			if mm["name"] == "workload-token" {
				mounted = mm["mountPath"] == "/var/run/workload-token" && mm["readOnly"] == true
			}
		}
	}
	if !mounted {
		t.Error("the token is not mounted read-only at /var/run/workload-token")
	}
	doc := string(conformance.ConfigMapData(t, []byte(out), "prober.yaml"))
	if !strings.Contains(doc, "tokenFile: /var/run/workload-token/token") {
		t.Errorf("the prober's configuration does not name the token file:\n%s", doc)
	}
	if !strings.Contains(doc, "mode: strict") {
		t.Errorf("the prober dropped its certificate:\n%s", doc)
	}

	// Without an audience, the prober is as it was.
	plain, err := render(t, dualValues("--set", "prober.workloadToken.audience=")...)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plain, "workload-token") {
		t.Error("the prober projects a token with no audience named")
	}
}

// The base of the tests of `web` and `stat`: mode token, the callers of the
// release (the prober, the front end, the counter) and each sending its token
// (testdata/workload-token-callers.yaml).
func callersValues(extra ...string) []string {
	return append([]string{"-f", filepath.Join("testdata", "workload-token-callers.yaml")}, extra...)
}

// deploymentPod is the pod spec of the Deployment named name.
func deploymentPod(t *testing.T, out, name string) map[string]any {
	t.Helper()
	for _, m := range documents(t, out) {
		if m["kind"] == "Deployment" && docNameOf(m) == name {
			return m["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
		}
	}
	t.Fatalf("no Deployment %s:\n%s", name, out)
	return nil
}

// tokenVolumes counts the projected workload-token volumes of a pod and checks
// each is the 600 s token of the audience, and that the one container mounts
// it read-only where the configuration says.
func tokenVolumes(t *testing.T, pod map[string]any, audience string) (volumes, mounts int) {
	t.Helper()
	vols, _ := pod["volumes"].([]any)
	for _, v := range vols {
		vol := v.(map[string]any)
		if vol["name"] != "workload-token" {
			continue
		}
		volumes++
		src := vol["projected"].(map[string]any)["sources"].([]any)[0].(map[string]any)["serviceAccountToken"].(map[string]any)
		if src["audience"] != audience || fmt.Sprint(src["expirationSeconds"]) != "600" || src["path"] != "token" {
			t.Errorf("the projected token is %v", src)
		}
	}
	for _, c := range pod["containers"].([]any) {
		vms, _ := c.(map[string]any)["volumeMounts"].([]any)
		for _, m := range vms {
			if mm := m.(map[string]any); mm["name"] == "workload-token" {
				mounts++
				if mm["mountPath"] != "/var/run/workload-token" || mm["readOnly"] != true {
					t.Errorf("the token is mounted as %v, want read-only at /var/run/workload-token", mm)
				}
			}
		}
	}
	return volumes, mounts
}

// `web` and `stat` project the same token as the prober (600 s, the audience
// named), mount it read-only at the path their configuration names, and the
// configuration is what their binaries accept. The chart admits their accounts
// as callers of `urls`, and still refuses its own two components and the
// default account.
func TestWebAndStatProjectAWorkloadToken(t *testing.T) {
	out, err := render(t, callersValues()...)
	if err != nil {
		t.Fatalf("the chart does not render with web, stat and the prober as callers: %v\n%s", err, out)
	}
	for _, c := range []string{"web", "stat"} {
		t.Run(c, func(t *testing.T) {
			pod := deploymentPod(t, out, "example-"+c)
			if v, m := tokenVolumes(t, pod, "url-shortener-peer"); v != 1 || m != 1 {
				t.Errorf("%d token volumes and %d mounts, want one of each", v, m)
			}
			if got, _ := pod["serviceAccountName"].(string); got != "example-"+c {
				t.Errorf("%s runs as %q, want its own account", c, got)
			}
			doc := conformance.ConfigMapData(t, []byte(out), c+".yaml")
			conformance.ValidDocument(t, doc, config.Read(c+".json"))
			if !strings.Contains(string(doc), "tokenFile: /var/run/workload-token/token") {
				t.Errorf("the configuration of %s does not name the token file:\n%s", c, doc)
			}
			if !strings.Contains(string(doc), "mode: strict") {
				t.Errorf("%s dropped its certificate:\n%s", c, doc)
			}
		})
	}
	// The components that do not call `urls` are untouched.
	for _, c := range []string{"redirect", "urls", "log"} {
		if v, m := tokenVolumes(t, deploymentPod(t, out, "example-"+c), "-"); v != 0 || m != 0 {
			t.Errorf("%s has %d token volumes and %d mounts", c, v, m)
		}
	}
	urls := string(conformance.ConfigMapData(t, []byte(out), "urls.yaml"))
	for _, want := range []string{"mode: token", "system:serviceaccount:default:example-web",
		"system:serviceaccount:default:example-stat", "system:serviceaccount:default:example-prober"} {
		if !strings.Contains(urls, want) {
			t.Errorf("urls lacks %q:\n%s", want, urls)
		}
	}

	// One without an audience sends none, and the other is unaffected.
	for c, other := range map[string]string{"web": "stat", "stat": "web"} {
		plain, err := render(t, callersValues("--set", c+".workloadToken.audience=")...)
		if err != nil {
			t.Fatal(err)
		}
		if v, m := tokenVolumes(t, deploymentPod(t, plain, "example-"+c), "-"); v != 0 || m != 0 {
			t.Errorf("%s projects a token with no audience named", c)
		}
		if strings.Contains(string(conformance.ConfigMapData(t, []byte(plain), c+".yaml")), "workloadToken") {
			t.Errorf("%s names a token file with no audience named", c)
		}
		if v, m := tokenVolumes(t, deploymentPod(t, plain, "example-"+other), "url-shortener-peer"); v != 1 || m != 1 {
			t.Errorf("%s lost its token when %s turned its own off", other, c)
		}
	}
}

// The token of `web` and `stat` is sent over TLS only, so an audience with the
// transport of `urls` off is refused at render time; the callers' rule is the
// one the dual render holds, with the prober, web and stat accounts allowed.
func TestWebAndStatWorkloadTokenRefusalsAndCallers(t *testing.T) {
	for name, tc := range map[string]struct {
		set  []string
		want string
	}{
		"web with the transport off":  {[]string{"--set", "tls.mode=off", "--set", "tls.components.urls.mode=off", "--set", "workloadToken.mode=off", "--set", "prober.workloadToken.audience="}, "web.workloadToken.audience needs"},
		"stat with the transport off": {[]string{"--set", "tls.mode=off", "--set", "tls.components.urls.mode=off", "--set", "workloadToken.mode=off", "--set", "prober.workloadToken.audience=", "--set", "web.workloadToken.audience="}, "stat.workloadToken.audience needs"},
		"urls as a caller":            {[]string{"--set", "workloadToken.callers[0].subject=system:serviceaccount:default:example-urls"}, "must not admit itself"},
		"redirect as a caller":        {[]string{"--set", "workloadToken.callers[0].subject=system:serviceaccount:default:example-redirect"}, "must not admit itself"},
		"the default account":         {[]string{"--set", "workloadToken.callers[1].subject=system:serviceaccount:default:default"}, "default ServiceAccount"},
		"a key nothing reads":         {[]string{"--set", "web.workloadToken.header=X-Token"}, "header"},
		"a key nothing reads (stat)":  {[]string{"--set", "stat.workloadToken.tokenFile=/x"}, "tokenFile"},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := render(t, callersValues(tc.set...)...)
			if err == nil {
				t.Fatalf("rendered, and should not have:\n%s", out)
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("the refusal does not mention %q:\n%s", tc.want, out)
			}
		})
	}
}

// The network: a caller outside the release is let in by the operator's own
// rule, and the mode alone restricts no egress, so the issuer's hosts stay
// reachable. The egress rule for the issuers is a switch of its own
// (networkPolicy.workloadTokenEgress, networkpolicy_test.go), off here.
func TestWorkloadTokenAddsNoNetworkPolicy(t *testing.T) {
	base, err := render(t, dualValues("--set", "workloadToken.mode=off")...)
	if err != nil {
		t.Fatal(err)
	}
	out, err := render(t, dualValues()...)
	if err != nil {
		t.Fatal(err)
	}
	count := func(s string) int { return strings.Count(s, "kind: NetworkPolicy") }
	if count(out) != count(base) {
		t.Errorf("workload tokens changed the NetworkPolicies: %d against %d", count(out), count(base))
	}
	if strings.Contains(out, "Egress") {
		t.Error("the render restricts egress")
	}
}
