package charts_test

import (
	"reflect"
	"sort"
	"testing"
)

// Under `availability: high` every component that runs two replicas has a
// PodDisruptionBudget of its own. Without one a node consolidation can evict
// both replicas of a component at once while its Deployment sits healthy.

var replicatedComponents = []string{"redirect", "urls", "web", "stat", "log"}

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

// (a) high: a budget for each of the five, each selecting its own pods.
func TestHighGivesEveryReplicatedComponentABudget(t *testing.T) {
	out, err := render(t, defaults("--set", "availability=high", "--set", "prober.enabled=true")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}

	budgets := budgetSelectors(t, out)
	replicas := replicasByDeployment(t, out)

	for _, c := range replicatedComponents {
		name := "example-" + c
		if replicas[name] != 2 {
			t.Errorf("%s runs %d replicas, want 2", name, replicas[name])
		}
		if budgets[name] != c {
			t.Errorf("%s: budget selects component %q, want exactly %q (all: %v)", name, budgets[name], c, budgets)
		}
	}
	if len(budgets) != len(replicatedComponents) {
		t.Errorf("budgets %v: want one for each of %v and nothing else", budgets, replicatedComponents)
	}

	// The prober is one replica whatever availability says: no budget.
	if _, ok := budgets["example-prober"]; ok {
		t.Error("a budget for the prober, which runs one replica")
	}
	if replicas["example-prober"] != 1 {
		t.Errorf("the prober runs %d replicas, want 1", replicas["example-prober"])
	}
}

// (b) single: no budget, even when one is asked for, because every component
// is one replica.
func TestSingleRendersNoBudget(t *testing.T) {
	for name, extra := range map[string][]string{
		"absent":                    nil,
		"single":                    {"--set", "availability=single"},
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
		})
	}
}

// (c) An explicit replica count drops the budget of that component with its
// second replica, and gives one to a component that has gained a second.
func TestAnExplicitReplicaCountDecidesWhichComponentsAreBudgeted(t *testing.T) {
	out, err := render(t, defaults("--set", "availability=high",
		"--set", "replicas.urls=1", "--set", "replicas.web=0", "--set", "replicas.log=3")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	var got []string
	for n := range budgetSelectors(t, out) {
		got = append(got, n)
	}
	sort.Strings(got)
	if want := []string{"example-log", "example-redirect", "example-stat"}; !reflect.DeepEqual(got, want) {
		t.Errorf("budgets %v, want %v", got, want)
	}

	// And the other way round: a single install that asks for a budget and
	// two replicas of one component gets that component's budget alone.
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
