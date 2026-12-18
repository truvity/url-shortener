package charts_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// The release's own traffic (templates/networkpolicy-in-release.yaml) and its
// database side (url-shortener-infra templates/database-clients.yaml): both
// off by default, and when on they say exactly what the release and its
// database need from each other, and nothing more.

const inReleasePolicy = "example-in-release"

// labelsOf is a selector's matchLabels as sorted "k=v" strings.
func labelsOf(sel map[string]any) []string {
	ml, _ := sel["matchLabels"].(map[string]any)
	var kv []string
	for k, v := range ml {
		kv = append(kv, fmt.Sprintf("%s=%v", k, v))
	}
	slices.Sort(kv)
	return kv
}

// clusterValues is the values of a cnpg.io/cluster In expression, the one
// expression of the selector.
func clusterValues(t *testing.T, sel map[string]any) []string {
	t.Helper()
	exprs, _ := sel["matchExpressions"].([]any)
	if len(exprs) != 1 {
		t.Fatalf("matchExpressions = %v, want one", exprs)
	}
	e, _ := exprs[0].(map[string]any)
	if e["key"] != "cnpg.io/cluster" || e["operator"] != "In" {
		t.Fatalf("the expression is %v, want cnpg.io/cluster In", e)
	}
	var vs []string
	for _, v := range e["values"].([]any) {
		vs = append(vs, fmt.Sprint(v))
	}
	return vs
}

func TestTheInReleasePolicyIsOptIn(t *testing.T) {
	out, err := render(t, defaults("--set", "prober.enabled=true")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	if _, ok := policiesOf(t, out)[inReleasePolicy]; ok {
		t.Errorf("%s rendered with networkPolicy.inRelease left off", inReleasePolicy)
	}
}

// On: every pod of the release, ingress from and egress to the release on any
// port, and egress to the named clusters' instances on 5432.
func TestTheInReleasePolicyAdmitsTheReleaseAndItsDatabase(t *testing.T) {
	out, err := render(t, defaults("--set", "networkPolicy.inRelease.enabled=true",
		"--set", "networkPolicy.inRelease.postgresClusters={primary-pg}")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	p, ok := policiesOf(t, out)[inReleasePolicy]
	if !ok {
		t.Fatalf("no %s:\n%s", inReleasePolicy, out)
	}
	spec, _ := p["spec"].(map[string]any)
	release := []string{"app.kubernetes.io/instance=example"}
	if got := labelsOf(spec["podSelector"].(map[string]any)); !slices.Equal(got, release) {
		t.Errorf("podSelector = %v, want %v", got, release)
	}
	if got := fmt.Sprint(spec["policyTypes"]); got != "[Ingress Egress]" {
		t.Errorf("policyTypes = %s", got)
	}

	ingress, _ := spec["ingress"].([]any)
	if len(ingress) != 1 {
		t.Fatalf("%d ingress rules, want 1", len(ingress))
	}
	in := ingress[0].(map[string]any)
	if _, ok := in["ports"]; ok {
		t.Errorf("the release's ingress names ports: %v", in["ports"])
	}
	from := in["from"].([]any)
	if len(from) != 1 || !slices.Equal(labelsOf(from[0].(map[string]any)["podSelector"].(map[string]any)), release) {
		t.Errorf("ingress from = %v, want the release alone", from)
	}

	egress, _ := spec["egress"].([]any)
	if len(egress) != 2 {
		t.Fatalf("%d egress rules, want 2 (the release, the database)", len(egress))
	}
	own := egress[0].(map[string]any)
	if _, ok := own["ports"]; ok || !slices.Equal(labelsOf(own["to"].([]any)[0].(map[string]any)["podSelector"].(map[string]any)), release) {
		t.Errorf("the first egress rule is %v, want the release on any port", own)
	}
	db := egress[1].(map[string]any)
	to := db["to"].([]any)
	if len(to) != 1 {
		t.Fatalf("the database rule has %d peers", len(to))
	}
	peer := to[0].(map[string]any)
	if _, ok := peer["namespaceSelector"]; ok {
		t.Error("the database rule reaches outside the namespace")
	}
	if got := clusterValues(t, peer["podSelector"].(map[string]any)); !slices.Equal(got, []string{"primary-pg"}) {
		t.Errorf("clusters = %v", got)
	}
	if got := fmt.Sprint(db["ports"]); got != "[map[port:5432 protocol:TCP]]" {
		t.Errorf("the database ports are %s", got)
	}
}

// With no cluster named, only the release's own rules render.
func TestTheInReleasePolicyWithoutADatabase(t *testing.T) {
	out, err := render(t, defaults("--set", "networkPolicy.inRelease.enabled=true")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	spec, _ := policiesOf(t, out)[inReleasePolicy]["spec"].(map[string]any)
	if n := len(spec["egress"].([]any)); n != 1 {
		t.Errorf("%d egress rules, want the release's alone", n)
	}
	if out, err := render(t, defaults("--set", "networkPolicy.inRelease.enabled=true",
		"--set", "networkPolicy.inRelease.postgresClusters={Primary_PG}")...); err == nil {
		t.Errorf("a cluster name that is not a label value was accepted:\n%s", out)
	}
}

func TestTheRemoteAlertsRenderNoInReleasePolicy(t *testing.T) {
	out, err := render(t, "--set", "alerts.remote.enabled=true", "--set", "alerts.remote.clusterName=stage",
		"--set", "alerts.remote.namespace=url-shortener", "--set", "networkPolicy.inRelease.enabled=true")
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	if strings.Contains(out, "NetworkPolicy") {
		t.Errorf("a remote-alerts render holds a NetworkPolicy:\n%s", out)
	}
}

// The database side: off by default; on, ingress on 5432 into the named
// clusters' instances from the application release's pods, by instance.
func TestTheDatabaseClientsPolicy(t *testing.T) {
	base, err := renderInfra(t, infraDefaults()...)
	if err != nil {
		t.Fatalf("the infra chart does not render: %v\n%s", err, base)
	}
	if strings.Contains(base, "database-clients") {
		t.Error("the database-clients policy rendered by default")
	}

	for name, tc := range map[string]struct {
		set      []string
		instance string
	}{
		"the install's own name": {nil, "example"},
		"installName":            {[]string{"--set", "installName=shop"}, "shop"},
		"clientInstance":         {[]string{"--set", "installName=shop", "--set", "networkPolicy.databaseClients.clientInstance=shop-app"}, "shop-app"},
	} {
		t.Run(name, func(t *testing.T) {
			args := append([]string{"--set", "networkPolicy.databaseClients.enabled=true",
				"--set", "networkPolicy.databaseClients.clusters={primary-pg,url-shortener-infra-pg}"}, tc.set...)
			out, err := renderInfra(t, infraDefaults(args...)...)
			if err != nil {
				t.Fatalf("the infra chart does not render: %v\n%s", err, out)
			}
			var p map[string]any
			for k, v := range policiesOf(t, out) {
				if strings.HasSuffix(k, "-database-clients") {
					p = v
				}
			}
			if p == nil {
				t.Fatalf("no database-clients policy:\n%s", out)
			}
			spec := p["spec"].(map[string]any)
			if got := clusterValues(t, spec["podSelector"].(map[string]any)); !slices.Equal(got, []string{"primary-pg", "url-shortener-infra-pg"}) {
				t.Errorf("clusters = %v", got)
			}
			if got := fmt.Sprint(spec["policyTypes"]); got != "[Ingress]" {
				t.Errorf("policyTypes = %s, want Ingress alone", got)
			}
			rule := spec["ingress"].([]any)[0].(map[string]any)
			from := rule["from"].([]any)
			want := []string{"app.kubernetes.io/instance=" + tc.instance}
			if len(from) != 1 || !slices.Equal(labelsOf(from[0].(map[string]any)["podSelector"].(map[string]any)), want) {
				t.Errorf("from = %v, want %v", from, want)
			}
			if got := fmt.Sprint(rule["ports"]); got != "[map[port:5432 protocol:TCP]]" {
				t.Errorf("ports = %s", got)
			}
		})
	}

	if out, err := renderInfra(t, infraDefaults("--set", "networkPolicy.databaseClients.enabled=true")...); err == nil ||
		!strings.Contains(out, "non-empty networkPolicy.databaseClients.clusters") {
		t.Errorf("an empty cluster list was not refused (err %v):\n%s", err, out)
	}
}
