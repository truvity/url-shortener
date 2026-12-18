package charts_test

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The URL service's NetworkPolicy (templates/networkpolicy.yaml): off by
// default, and when on it admits this release's own callers and nothing
// else, on the two ports `urls` serves.

func networkPolicyOn(extra ...string) []string {
	return defaults(append([]string{"--set", "networkPolicy.urls.enabled=true"}, extra...)...)
}

// policiesOf lists the NetworkPolicy objects of a render, by name.
func policiesOf(t *testing.T, out string) map[string]map[string]any {
	t.Helper()
	got := map[string]map[string]any{}
	for _, m := range documents(t, out) {
		if m["kind"] == "NetworkPolicy" {
			got[docNameOf(m)] = m
		}
	}
	return got
}

// peerSelectors reads the `from` list of the policy's one ingress rule as
// "<key>=<value>,..." strings, one per peer, and the ports of the same rule.
func peerSelectors(t *testing.T, policy map[string]any) (peers []string, ports []string) {
	t.Helper()
	spec, _ := policy["spec"].(map[string]any)
	rules, _ := spec["ingress"].([]any)
	if len(rules) != 1 {
		t.Fatalf("the policy has %d ingress rules, want 1: %v", len(rules), rules)
	}
	rule, _ := rules[0].(map[string]any)
	from, _ := rule["from"].([]any)
	for _, f := range from {
		peer, _ := f.(map[string]any)
		var parts []string
		for _, sel := range []string{"namespaceSelector", "podSelector"} {
			s, _ := peer[sel].(map[string]any)
			labels, _ := s["matchLabels"].(map[string]any)
			var kv []string
			for k, v := range labels {
				kv = append(kv, fmt.Sprintf("%s=%v", k, v))
			}
			slices.Sort(kv)
			if s != nil {
				parts = append(parts, sel+"["+strings.Join(kv, ",")+"]")
			}
		}
		peers = append(peers, strings.Join(parts, " "))
	}
	ps, _ := rule["ports"].([]any)
	for _, p := range ps {
		port, _ := p.(map[string]any)
		ports = append(ports, fmt.Sprintf("%v/%v", port["protocol"], port["port"]))
	}
	return peers, ports
}

func TestNoNetworkPolicyIsRenderedByDefault(t *testing.T) {
	out, err := render(t, defaults("--set", "prober.enabled=true")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	if strings.Contains(out, "kind: NetworkPolicy") {
		t.Error("a NetworkPolicy rendered although networkPolicy.urls.enabled was left at its default")
	}
}

// The policy selects the urls pods by component and instance, admits ingress
// only, and names the release's own callers by the same two labels. The
// version label is in none of its selectors: it changes on every rollout.
func TestTheUrlsPolicyAdmitsTheReleasesOwnCallersOnItsTwoPorts(t *testing.T) {
	out, err := render(t, networkPolicyOn("--set", "prober.enabled=true")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	policies := policiesOf(t, out)
	if len(policies) != 1 {
		t.Fatalf("rendered %d NetworkPolicy objects, want 1: %v", len(policies), policies)
	}
	policy := policies["example-urls"]
	if policy == nil {
		t.Fatalf("no NetworkPolicy named example-urls: %v", policies)
	}

	spec, _ := policy["spec"].(map[string]any)
	sel, _ := spec["podSelector"].(map[string]any)
	labels, _ := sel["matchLabels"].(map[string]any)
	if len(labels) != 2 || labels["app.kubernetes.io/component"] != "urls" || labels["app.kubernetes.io/instance"] != "example" {
		t.Errorf("the policy selects %v, want exactly component=urls and instance=example", labels)
	}
	if types, _ := spec["policyTypes"].([]any); len(types) != 1 || types[0] != "Ingress" {
		t.Errorf("policyTypes is %v, want [Ingress] alone: egress is left as it is", types)
	}
	if _, ok := spec["egress"]; ok {
		t.Error("the policy has an egress section")
	}

	peers, ports := peerSelectors(t, policy)
	wantPeers := []string{
		"podSelector[app.kubernetes.io/component=web,app.kubernetes.io/instance=example]",
		"podSelector[app.kubernetes.io/component=stat,app.kubernetes.io/instance=example]",
		"podSelector[app.kubernetes.io/component=prober,app.kubernetes.io/instance=example]",
	}
	if !slices.Equal(peers, wantPeers) {
		t.Errorf("peers %v, want %v", peers, wantPeers)
	}
	if want := []string{"TCP/8080", "TCP/8443"}; !slices.Equal(ports, want) {
		t.Errorf("ports %v, want %v: the probes port is the kubelet's, and nothing is scraped", ports, want)
	}

	if strings.Contains(fmt.Sprint(spec), "version") {
		t.Errorf("a selector of the policy names the version label, which changes on every rollout: %v", spec)
	}
}

func TestTheUrlsPolicyFollowsTheProberAndThePort(t *testing.T) {
	out, err := render(t, networkPolicyOn("--set", "tls.port=9443")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	peers, ports := peerSelectors(t, policiesOf(t, out)["example-urls"])
	if len(peers) != 2 || strings.Contains(strings.Join(peers, " "), "prober") {
		t.Errorf("peers %v: with prober.enabled left off the policy names web and stat alone", peers)
	}
	if want := []string{"TCP/8080", "TCP/9443"}; !slices.Equal(ports, want) {
		t.Errorf("ports %v, want %v: the authenticated port is tls.port", ports, want)
	}
}

func TestACallerFromOutsideTheReleaseIsAdmittedOnlyWhenNamed(t *testing.T) {
	out, err := render(t, networkPolicyOn(
		"--set", "networkPolicy.urls.extraFrom[0].namespaceSelector.matchLabels.kubernetes\\.io/metadata\\.name=other-ns",
		"--set", "networkPolicy.urls.extraFrom[0].podSelector.matchLabels.app\\.kubernetes\\.io/name=other",
	)...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	peers, _ := peerSelectors(t, policiesOf(t, out)["example-urls"])
	want := "namespaceSelector[kubernetes.io/metadata.name=other-ns] podSelector[app.kubernetes.io/name=other]"
	if len(peers) != 3 || peers[2] != want {
		t.Errorf("peers %v, want web, stat and then %q", peers, want)
	}
}

// An address range is not a peer this value takes: the schema is closed.
func TestAnAddressRangeIsNotAPeerOfTheUrlsPolicy(t *testing.T) {
	out, err := render(t, networkPolicyOn("--set", "networkPolicy.urls.extraFrom[0].ipBlock.cidr=10.0.0.0/8")...)
	if err == nil {
		t.Fatalf("an ipBlock peer was accepted:\n%s", out)
	}
}

// Only the alert rules render for an install evaluated elsewhere.
func TestTheRemoteAlertsRenderNoNetworkPolicy(t *testing.T) {
	out, err := render(t, "--set", "alerts.remote.enabled=true", "--set", "alerts.remote.clusterName=stage",
		"--set", "alerts.remote.namespace=url-shortener", "--set", "networkPolicy.urls.enabled=true")
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	if strings.Contains(out, "NetworkPolicy") {
		t.Errorf("a remote-alerts render holds a NetworkPolicy:\n%s", out)
	}
}

// The workload-token egress (templates/networkpolicy-egress.yaml): its own
// switch, and only while the mode is not off.

const egressPolicy = "example-workload-token-egress"

// dualWith renders the dual-mode example with more arguments.
func dualWith(extra ...string) []string {
	return append([]string{"-f", filepath.Join("testdata", "workload-token-dual.yaml")}, extra...)
}

// egressOf reads the one egress rule of the policy: its selected components,
// its policy types, the cidr, the except list and the ports.
func egressOf(t *testing.T, policy map[string]any) (components, types []string, cidr string, except, ports []string) {
	t.Helper()
	spec, _ := policy["spec"].(map[string]any)
	sel, _ := spec["podSelector"].(map[string]any)
	if ml, _ := sel["matchLabels"].(map[string]any); ml["app.kubernetes.io/instance"] != "example" || len(ml) != 1 {
		t.Errorf("matchLabels = %v, want the instance alone", ml)
	}
	exprs, _ := sel["matchExpressions"].([]any)
	if len(exprs) != 1 {
		t.Fatalf("matchExpressions = %v, want one", exprs)
	}
	e, _ := exprs[0].(map[string]any)
	if e["key"] != "app.kubernetes.io/component" || e["operator"] != "In" {
		t.Errorf("the expression is %v, want app.kubernetes.io/component In", e)
	}
	for _, v := range e["values"].([]any) {
		components = append(components, fmt.Sprint(v))
	}
	for _, v := range spec["policyTypes"].([]any) {
		types = append(types, fmt.Sprint(v))
	}
	rules, _ := spec["egress"].([]any)
	if len(rules) != 1 {
		t.Fatalf("the policy has %d egress rules, want 1", len(rules))
	}
	rule, _ := rules[0].(map[string]any)
	to, _ := rule["to"].([]any)
	if len(to) != 1 {
		t.Fatalf("the rule has %d peers, want 1", len(to))
	}
	block, _ := to[0].(map[string]any)["ipBlock"].(map[string]any)
	cidr, _ = block["cidr"].(string)
	for _, x := range block["except"].([]any) {
		except = append(except, fmt.Sprint(x))
	}
	for _, p := range rule["ports"].([]any) {
		port, _ := p.(map[string]any)
		ports = append(ports, fmt.Sprintf("%v/%v", port["protocol"], port["port"]))
	}
	return components, types, cidr, except, ports
}

// Off by default, even in dual mode; on but with the mode off, nothing either.
func TestTheWorkloadTokenEgressIsOptIn(t *testing.T) {
	for name, args := range map[string][]string{
		"dual, switch left off": dualWith(),
		"switch on, mode off":   dualWith("--set", "networkPolicy.workloadTokenEgress.enabled=true", "--set", "workloadToken.mode=off"),
	} {
		t.Run(name, func(t *testing.T) {
			out, err := render(t, args...)
			if err != nil {
				t.Fatalf("the chart does not render: %v\n%s", err, out)
			}
			if _, ok := policiesOf(t, out)[egressPolicy]; ok {
				t.Errorf("%s rendered", egressPolicy)
			}
		})
	}
}

// On, it selects the verifying components by instance and component, lists
// Egress alone, and allows TCP 443 to any address outside the default ranges.
func TestTheWorkloadTokenEgressAllows443ToPublicAddresses(t *testing.T) {
	out, err := render(t, dualWith("--set", "networkPolicy.workloadTokenEgress.enabled=true")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	p, ok := policiesOf(t, out)[egressPolicy]
	if !ok {
		t.Fatalf("no %s:\n%s", egressPolicy, out)
	}
	components, types, cidr, except, ports := egressOf(t, p)
	if !slices.Equal(components, []string{"urls", "redirect"}) {
		t.Errorf("components = %v, want [urls redirect]", components)
	}
	if !slices.Equal(types, []string{"Egress"}) {
		t.Errorf("policyTypes = %v, want [Egress]", types)
	}
	if cidr != "0.0.0.0/0" {
		t.Errorf("cidr = %q", cidr)
	}
	if want := []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16"}; !slices.Equal(except, want) {
		t.Errorf("except = %v, want %v", except, want)
	}
	if !slices.Equal(ports, []string{"TCP/443"}) {
		t.Errorf("ports = %v, want [TCP/443]", ports)
	}
}

// A component whose transport is off serves no peer listener and checks no
// token, so it is not selected; with neither on, the mode is refused anyway.
func TestTheWorkloadTokenEgressFollowsTheVerifyingComponents(t *testing.T) {
	out, err := render(t, dualWith("--set", "networkPolicy.workloadTokenEgress.enabled=true",
		"--set", "tls.components.redirect.mode=off")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	components, _, _, _, _ := egressOf(t, policiesOf(t, out)[egressPolicy])
	if !slices.Equal(components, []string{"urls"}) {
		t.Errorf("components = %v, want [urls]", components)
	}
}

// `except` is the operator's: it can be narrowed, and a value that is not an
// IPv4 range is refused.
func TestTheWorkloadTokenEgressExceptIsTheOperators(t *testing.T) {
	out, err := render(t, dualWith("--set", "networkPolicy.workloadTokenEgress.enabled=true",
		"--set", "networkPolicy.workloadTokenEgress.except={169.254.169.254/32}")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	_, _, _, except, _ := egressOf(t, policiesOf(t, out)[egressPolicy])
	if !slices.Equal(except, []string{"169.254.169.254/32"}) {
		t.Errorf("except = %v", except)
	}
	if out, err := render(t, dualWith("--set", "networkPolicy.workloadTokenEgress.enabled=true",
		"--set", "networkPolicy.workloadTokenEgress.except={oidc.example.com}")...); err == nil {
		t.Errorf("a host name was accepted as a range:\n%s", out)
	}
}

// Only the alert rules render for an install evaluated elsewhere.
func TestTheRemoteAlertsRenderNoWorkloadTokenEgress(t *testing.T) {
	out, err := render(t, dualWith("--set", "networkPolicy.workloadTokenEgress.enabled=true",
		"--set", "alerts.remote.enabled=true", "--set", "alerts.remote.clusterName=stage",
		"--set", "alerts.remote.namespace=url-shortener")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	if strings.Contains(out, "NetworkPolicy") {
		t.Errorf("a remote-alerts render holds a NetworkPolicy:\n%s", out)
	}
}
