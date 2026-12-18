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
