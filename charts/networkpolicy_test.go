package charts_test

import (
	"fmt"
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
