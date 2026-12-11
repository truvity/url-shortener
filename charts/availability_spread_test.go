package charts_test

import (
	"reflect"
	"sort"
	"strings"
	"testing"
)

// Under `availability: high` every component that runs two replicas has a
// PodDisruptionBudget of its own and a spread over zones and nodes. Without
// them a node consolidation can evict both replicas of one component at once
// while the Deployment sits idle and healthy.

var replicatedComponents = []string{"redirect", "urls", "web", "stat", "log"}

const (
	zoneKey = "topology.kubernetes.io/zone"
	hostKey = "kubernetes.io/hostname"
)

// budgetSelectors maps the name of each PodDisruptionBudget of a render to
// the component label its selector matches, and refuses a selector that
// matches anything but exactly one component of this release.
func budgetSelectors(t *testing.T, out string) map[string]string {
	t.Helper()
	got := map[string]string{}
	for _, m := range documents(t, out) {
		if m["kind"] != "PodDisruptionBudget" {
			continue
		}
		sel, _ := at(t, m, "spec", "selector", "matchLabels").(map[string]any)
		if len(sel) != 3 || sel["app.kubernetes.io/name"] != "url-shortener" || sel["app.kubernetes.io/instance"] != "example" {
			t.Errorf("%s: selector %v is not name, instance and component of this release", docNameOf(m), sel)
		}
		c, _ := sel["app.kubernetes.io/component"].(string)
		got[docNameOf(m)] = c
	}
	return got
}

// spreadOf returns the topology spread constraints of every Deployment of a
// render, by Deployment name, with the pod labels the constraints must match.
func spreadOf(t *testing.T, out string) (spread map[string][]map[string]any, podLabels map[string]map[string]any) {
	t.Helper()
	spread = map[string][]map[string]any{}
	podLabels = map[string]map[string]any{}
	for _, m := range documents(t, out) {
		if m["kind"] != "Deployment" {
			continue
		}
		name := docNameOf(m)
		list, _ := at(t, m, "spec", "template", "spec", "topologySpreadConstraints").([]any)
		for _, c := range list {
			cm, _ := c.(map[string]any)
			spread[name] = append(spread[name], cm)
		}
		podLabels[name], _ = at(t, m, "spec", "template", "metadata", "labels").(map[string]any)
	}
	return spread, podLabels
}

func keysOf(cs []map[string]any) []string {
	var keys []string
	for _, c := range cs {
		k, _ := c["topologyKey"].(string)
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// (a) high: a budget and a zone-and-node spread for each of the five.
func TestHighGivesEveryReplicatedComponentABudgetAndASpread(t *testing.T) {
	out, err := render(t, defaults("--set", "availability=high", "--set", "prober.enabled=true")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}

	budgets := budgetSelectors(t, out)
	spread, podLabels := spreadOf(t, out)
	replicas := replicasByDeployment(t, out)

	for _, c := range replicatedComponents {
		name := "example-" + c
		if replicas[name] != 2 {
			t.Errorf("%s runs %d replicas, want 2", name, replicas[name])
		}
		if budgets[name] != c {
			t.Errorf("%s: budget selects component %q, want exactly %q (all: %v)", name, budgets[name], c, budgets)
		}

		want := []string{hostKey, zoneKey}
		if got := keysOf(spread[name]); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: spread over %v, want %v", name, got, want)
		}
		for _, con := range spread[name] {
			if con["maxSkew"] != 1 {
				t.Errorf("%s: maxSkew %v, want 1", name, con["maxSkew"])
			}
			// DoNotSchedule can leave a pod Pending forever on a small cluster.
			if con["whenUnsatisfiable"] != "ScheduleAnyway" {
				t.Errorf("%s: whenUnsatisfiable %v, want ScheduleAnyway", name, con["whenUnsatisfiable"])
			}
			sel, _ := at(t, con, "labelSelector", "matchLabels").(map[string]any)
			if sel["app.kubernetes.io/component"] != c {
				t.Errorf("%s: constraint selects %v, want this component alone", name, sel)
			}
			for k, v := range sel {
				if podLabels[name][k] != v {
					t.Errorf("%s: the constraint selects %s=%v, which the pods do not carry", name, k, v)
				}
			}
		}
	}

	if len(budgets) != len(replicatedComponents) {
		t.Errorf("budgets %v: want one for each of %v and nothing else", budgets, replicatedComponents)
	}

	// The prober is one replica whatever availability says: no budget, and
	// no zone constraint.
	if _, ok := budgets["example-prober"]; ok {
		t.Error("a budget for the prober, which runs one replica")
	}
	if replicas["example-prober"] != 1 {
		t.Errorf("the prober runs %d replicas, want 1", replicas["example-prober"])
	}
	for _, k := range keysOf(spread["example-prober"]) {
		if k == zoneKey {
			t.Error("the prober got a zone spread")
		}
	}
}

// (b) single: neither a budget nor a zone spread. The library's own spread
// over nodes is what it always was.
func TestSingleRendersNoBudgetAndNoZoneSpread(t *testing.T) {
	for name, extra := range map[string][]string{
		"absent": nil,
		"single": {"--set", "availability=single"},
		// A budget is explicitly on, and every component is still one replica.
		"single with the budget on": {"--set", "availability=single", "--set", "disruption.enabled=true"},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := render(t, defaults(extra...)...)
			if err != nil {
				t.Fatalf("the chart does not render: %v\n%s", err, out)
			}
			if b := budgetsOf(t, out); len(b) != 0 {
				t.Errorf("budgets %v rendered for one replica each", b)
			}
			if strings.Contains(out, zoneKey) {
				t.Errorf("a zone spread rendered for one replica each")
			}
			spread, _ := spreadOf(t, out)
			for _, c := range replicatedComponents {
				if got := keysOf(spread["example-"+c]); !reflect.DeepEqual(got, []string{hostKey}) {
					t.Errorf("example-%s: spread over %v, want what service-lib always renders: %v", c, got, []string{hostKey})
				}
			}
		})
	}
}

// (c) An explicit replica count drops the budget and the zone spread of that
// component with its second replica, and gives them to one that has gained
// one.
func TestAnExplicitReplicaCountDecidesWhichComponentsAreBudgeted(t *testing.T) {
	out, err := render(t, defaults("--set", "availability=high",
		"--set", "replicas.urls=1", "--set", "replicas.web=0", "--set", "replicas.log=3")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	budgets := budgetSelectors(t, out)
	spread, _ := spreadOf(t, out)

	var got []string
	for n := range budgets {
		got = append(got, n)
	}
	sort.Strings(got)
	if want := []string{"example-log", "example-redirect", "example-stat"}; !reflect.DeepEqual(got, want) {
		t.Errorf("budgets %v, want %v", got, want)
	}
	for _, c := range []string{"urls", "web"} {
		if k := keysOf(spread["example-"+c]); !reflect.DeepEqual(k, []string{hostKey}) {
			t.Errorf("example-%s: spread over %v, want the node spread only", c, k)
		}
	}
	for _, c := range []string{"redirect", "stat", "log"} {
		if k := keysOf(spread["example-"+c]); !reflect.DeepEqual(k, []string{hostKey, zoneKey}) {
			t.Errorf("example-%s: spread over %v, want nodes and zones", c, k)
		}
	}

	// And the other way round: a single install that asks for two replicas
	// and a budget of one component gets that budget alone.
	out, err = render(t, defaults("--set", "disruption.enabled=true", "--set", "replicas.urls=2")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	if b := budgetSelectors(t, out); !reflect.DeepEqual(b, map[string]string{"example-urls": "urls"}) {
		t.Errorf("budgets %v, want example-urls alone", b)
	}
}

// maxUnavailable follows `disruption.maxUnavailable` on every budget.
func TestEveryBudgetTakesMaxUnavailableFromTheValue(t *testing.T) {
	for _, tc := range []struct {
		set  []string
		want int
	}{
		{nil, 1},
		{[]string{"--set", "disruption.maxUnavailable=2"}, 2},
	} {
		out, err := render(t, defaults(append([]string{"--set", "availability=high"}, tc.set...)...)...)
		if err != nil {
			t.Fatalf("the chart does not render: %v\n%s", err, out)
		}
		n := 0
		for _, m := range documents(t, out) {
			if m["kind"] != "PodDisruptionBudget" {
				continue
			}
			n++
			if got := at(t, m, "spec", "maxUnavailable"); got != tc.want {
				t.Errorf("%s: maxUnavailable %v, want %d", docNameOf(m), got, tc.want)
			}
		}
		if n != len(replicatedComponents) {
			t.Errorf("%d budgets, want %d", n, len(replicatedComponents))
		}
	}
}
