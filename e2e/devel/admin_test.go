package devel_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/truvity/url-shortener/e2e/devel"
)

func adminEnv() map[string]string {
	return map[string]string{
		"E2E_INSTALLS_DOMAIN": "installs.example.test", "SLUIS_ISSUER": "https://issuer.example.test",
		"E2E_ARCHIVE_BUCKET": "b", "E2E_ARCHIVE_REGION": "r", "GITHUB_RUN_ID": "7",
		"E2E_ADMIN":                    "on",
		"E2E_TLS_TRUST_DOMAIN":         "example.test",
		"E2E_GATEWAY_NAMESPACE_LABELS": "team=edge,app.kubernetes.io/part-of=gw",
		"E2E_GATEWAY_POD_LABELS":       "app.kubernetes.io/name=proxy, tier=true",
	}
}

func TestParseLabels(t *testing.T) {
	got, err := devel.ParseLabels("V", "b=2, a.example/k=1 ,c=x-y_z.0")
	want := []devel.Label{{Key: "a.example/k", Value: "1"}, {Key: "b", Value: "2"}, {Key: "c", Value: "x-y_z.0"}}

	if err != nil || !slices.Equal(got, want) {
		t.Errorf("got %v, %v; want %v sorted by key", got, err, want)
	}

	for name, in := range map[string]string{
		"empty":           "",
		"blank":           "  ",
		"no equals":       "a",
		"empty key":       "=v",
		"empty value":     "a=",
		"duplicate key":   "a=1,a=2",
		"trailing comma":  "a=1,",
		"key with space":  "a b=1",
		"key with bang":   "a!=1",
		"value with dot-": "a=-x",
		"value too long":  "a=" + strings.Repeat("x", 64),
		"prefix not dns":  "Bad_Prefix/k=1",
		"name too long":   strings.Repeat("k", 64) + "=1",
		"two prefixes":    "a/b/c=1",
	} {
		if _, err := devel.ParseLabels("V", in); err == nil {
			t.Errorf("%s: %q was accepted", name, in)
		} else if !strings.Contains(err.Error(), "V") {
			t.Errorf("%s: the error does not name the variable: %v", name, err)
		}
	}
}

func TestAdminIsOffUnlessAsked(t *testing.T) {
	env := adminEnv()
	delete(env, "E2E_ADMIN")

	for _, v := range []string{"", "off"} {
		env["E2E_ADMIN"] = v

		c, err := devel.FromEnvIn(t.Context(), envOf(env), noCluster, true)
		if err != nil || c.Admin {
			t.Fatalf("E2E_ADMIN=%q: %+v %v", v, c.Admin, err)
		}

		if got := strings.Join(c.AppSet(), "\n"); strings.Contains(got, "web.admin") || strings.Contains(got, "networkPolicy") || strings.Contains(got, "tls.") {
			t.Errorf("a lane that did not ask for admin is handed its values: %s", got)
		}
	}

	env["E2E_ADMIN"] = "yes"
	if _, err := devel.FromEnvIn(t.Context(), envOf(env), noCluster, true); err == nil || !strings.Contains(err.Error(), "E2E_ADMIN") {
		t.Errorf("E2E_ADMIN=yes: %v", err)
	}
}

// Unset selectors with the admin switch on is a failed install, named, and
// not an empty selector, which the platform would read as every pod.
func TestAdminWithoutTheGatewayLabelsFailsFast(t *testing.T) {
	for _, drop := range [][]string{
		{"E2E_GATEWAY_NAMESPACE_LABELS"},
		{"E2E_GATEWAY_POD_LABELS"},
		{"E2E_TLS_TRUST_DOMAIN"},
		{"E2E_GATEWAY_NAMESPACE_LABELS", "E2E_GATEWAY_POD_LABELS", "E2E_TLS_TRUST_DOMAIN"},
	} {
		env := adminEnv()
		for _, name := range drop {
			delete(env, name)
		}

		_, err := devel.FromEnvIn(t.Context(), envOf(env), noCluster, true)
		if err == nil {
			t.Errorf("without %v the install was accepted", drop)
			continue
		}

		for _, name := range drop {
			if !strings.Contains(err.Error(), name) {
				t.Errorf("without %v the error does not name %s: %v", drop, name, err)
			}
		}
	}

	// A selector that is set but is not labels fails too, for the same reason.
	env := adminEnv()
	env["E2E_GATEWAY_POD_LABELS"] = "proxy"
	if _, err := devel.FromEnvIn(t.Context(), envOf(env), noCluster, true); err == nil {
		t.Error("labels without a value were accepted")
	}

	env = adminEnv()
	env["E2E_TLS_TRUST_DOMAIN"] = "Not A Domain"
	if _, err := devel.FromEnvIn(t.Context(), envOf(env), noCluster, true); err == nil {
		t.Error("a trust domain with spaces was accepted")
	}

	// The read-only and removal verbs need none of it: a lane installed with
	// admin can still be uninstalled from a shell that does not have the labels.
	env = adminEnv()
	delete(env, "E2E_GATEWAY_POD_LABELS")

	if _, err := devel.FromEnvIn(t.Context(), envOf(env), noCluster, false); err != nil {
		t.Errorf("a lane verb needs the gateway labels: %v", err)
	}
}

func TestAdminLaneValues(t *testing.T) {
	c, err := devel.FromEnvIn(t.Context(), envOf(adminEnv()), noCluster, true)
	if err != nil || !c.Admin {
		t.Fatalf("%+v %v", c, err)
	}

	set := c.AppSet()

	for _, want := range []string{
		// The transport: the URL service strict, and only it.
		"tls.components.urls.mode=strict",
		"tls.trustDomain=example.test",
		"web.admin.enabled=true",
		"networkPolicy.web.enabled=true",
		// One peer, a namespace selector AND a pod selector, from the
		// environment, a key's dots escaped for helm's path syntax.
		`networkPolicy.web.from[0].namespaceSelector.matchLabels.app\.kubernetes\.io/part-of=gw`,
		`networkPolicy.web.from[0].namespaceSelector.matchLabels.team=edge`,
		`networkPolicy.web.from[0].podSelector.matchLabels.app\.kubernetes\.io/name=proxy`,
		`networkPolicy.web.from[0].podSelector.matchLabels.tier=true`,
		// The route the admin rule needs is on in every lane.
		"route.enabled=true",
	} {
		if !slices.Contains(set, want) {
			t.Errorf("the application values lack %q:\n%s", want, strings.Join(set, "\n"))
		}
	}

	for _, s := range set {
		if strings.Contains(s, "from[1]") || strings.HasPrefix(s, "tls.mode=") {
			t.Errorf("unexpected value %q: one peer, and the release-wide mode untouched", s)
		}
	}

	// Admin does not turn quota on: that is E2E_QUOTA_MODE's.
	if got := strings.Join(set, "\n"); strings.Contains(got, "quota.") {
		t.Errorf("admin handed quota values: %s", got)
	}

	// Nothing of the platform is in the code: the values carry what the
	// environment said, and what the env did not say is not there.
	c.GatewayPodLabels = nil
	if got := strings.Join(c.AppSet(), "\n"); strings.Contains(got, "podSelector") {
		t.Errorf("a selector appeared from nowhere: %s", got)
	}
}

// A label value helm would read as a boolean or a number must still reach the
// chart as a string.
func TestLabelValuesAreHandedToHelmAsStrings(t *testing.T) {
	c, err := devel.FromEnvIn(t.Context(), envOf(adminEnv()), noCluster, true)
	if err != nil {
		t.Fatal(err)
	}

	args := devel.HelmArgs(c, c.Release, "app.tgz", "", c.AppSet())

	for i, a := range args {
		if !strings.HasPrefix(a, "networkPolicy.web.from[") && !strings.HasPrefix(a, "tls.trustDomain=") {
			continue
		}

		if args[i-1] != "--set-string" {
			t.Errorf("%q is passed with %s, not --set-string", a, args[i-1])
		}
	}

	if !slices.Contains(args, `networkPolicy.web.from[0].podSelector.matchLabels.tier=true`) {
		t.Errorf("the boolean-looking label is not in the arguments: %v", args)
	}

	// The rest keep --set: replicas and booleans elsewhere are typed values.
	for i, a := range args {
		if a == "route.enabled=true" && args[i-1] != "--set" {
			t.Errorf("route.enabled is passed with %s", args[i-1])
		}
	}
}
