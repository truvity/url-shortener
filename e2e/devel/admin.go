package devel

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// The admin endpoints of the front end (`web.admin.enabled`) are reachable
// only through the gateway's admin rule, and they are trustworthy only because
// the gateway is the one thing that can reach the web pods. A lane that
// installs them therefore needs three things from the platform, none of which
// this repository may name (it is public): the trust domain of the transport
// identity (LimitsService is web-only by the verified peer, and refuses a
// cleartext call), and the labels of the gateway's proxy namespace and pods,
// for the web ingress policy. They arrive through the environment.
const (
	// EnvAdmin switches the lane's admin endpoints on (E2E_ADMIN=on).
	EnvAdmin = "E2E_ADMIN"
	// EnvTLSTrustDomain is the root of the identities the lane's services
	// present and admit (tls.trustDomain).
	EnvTLSTrustDomain = "E2E_TLS_TRUST_DOMAIN"
	// EnvGatewayNamespaceLabels and EnvGatewayPodLabels are the labels, as
	// k=v,k=v, of the namespace the gateway's proxy pods run in and of the
	// pods themselves.
	EnvGatewayNamespaceLabels = "E2E_GATEWAY_NAMESPACE_LABELS"
	EnvGatewayPodLabels       = "E2E_GATEWAY_POD_LABELS"
)

// Label is one Kubernetes label.
type Label struct{ Key, Value string }

var (
	// A label key is an optional DNS-subdomain prefix and a name (apimachinery
	// validation), a value a name or nothing; the stricter reading here
	// (a value is never empty) is deliberate: a selector with an empty value
	// is a typo far more often than a choice.
	labelName   = `[A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?`
	labelKeyRE  = regexp.MustCompile(`^([a-z0-9]([-a-z0-9.]*[a-z0-9])?/)?` + labelName + `$`)
	labelValRE  = regexp.MustCompile(`^` + labelName + `$`)
	trustDomain = regexp.MustCompile(`^[a-z0-9._-]+$`)
)

// ParseLabels reads "k=v,k=v" into labels sorted by key. It refuses what
// Kubernetes would refuse as a label, an empty list, an empty value and a key
// named twice, naming the variable in every message.
func ParseLabels(name, value string) ([]Label, error) {
	if strings.TrimSpace(value) == "" {
		return nil, fmt.Errorf("%s is empty: it names labels as k=v,k=v", name)
	}

	seen := map[string]bool{}

	var out []Label

	for _, pair := range strings.Split(value, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(pair), "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)

		switch {
		case !ok:
			return nil, fmt.Errorf("%s: %q is not k=v", name, pair)
		case !labelKey(k):
			return nil, fmt.Errorf("%s: %q is not a label key", name, k)
		case len(v) > 63 || !labelValRE.MatchString(v):
			return nil, fmt.Errorf("%s: %q is not a label value (non-empty here)", name, v)
		case seen[k]:
			return nil, fmt.Errorf("%s: the key %q is named twice", name, k)
		}

		seen[k] = true

		out = append(out, Label{Key: k, Value: v})
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })

	return out, nil
}

// labelKey reports whether k is a label key: a DNS-subdomain prefix of at most
// 253 characters before a '/', and a name of at most 63 after it.
func labelKey(k string) bool {
	prefix, name, hasPrefix := strings.Cut(k, "/")
	if !hasPrefix {
		prefix, name = "", k
	}

	return len(prefix) <= 253 && len(name) <= 63 && labelKeyRE.MatchString(k)
}

// adminFromEnv reads the admin switch and, when it is on and strict (an
// install or a test, not a read-only verb), insists on everything it needs,
// naming what is missing at once.
func adminFromEnv(env func(string) string, c *Config, strict bool) error {
	switch v := strings.TrimSpace(env(EnvAdmin)); v {
	case "", "off":
		return nil
	case "on":
		c.Admin = true
	default:
		return fmt.Errorf("%s %q is not one of off, on", EnvAdmin, v)
	}

	var missing []string

	for _, name := range []string{EnvTLSTrustDomain, EnvGatewayNamespaceLabels, EnvGatewayPodLabels} {
		if strings.TrimSpace(env(name)) == "" {
			missing = append(missing, name)
		}
	}

	if len(missing) > 0 {
		if !strict {
			return nil
		}

		return fmt.Errorf("%s=on needs %s (repository variables in the workflow; the trust domain of the transport identity, and the labels of the gateway's proxy namespace and pods as k=v,k=v: this repository is public and names neither)", EnvAdmin, strings.Join(missing, ", "))
	}

	c.TLSTrustDomain = strings.TrimSpace(env(EnvTLSTrustDomain))
	if !trustDomain.MatchString(c.TLSTrustDomain) {
		return fmt.Errorf("%s %q is not a trust domain (lower-case letters, digits, '.', '-' and '_')", EnvTLSTrustDomain, c.TLSTrustDomain)
	}

	var err error

	if c.GatewayNamespaceLabels, err = ParseLabels(EnvGatewayNamespaceLabels, env(EnvGatewayNamespaceLabels)); err != nil {
		return err
	}

	c.GatewayPodLabels, err = ParseLabels(EnvGatewayPodLabels, env(EnvGatewayPodLabels))

	return err
}

// adminSet is the application values of a lane with the admin endpoints:
//
//   - the URL service's transport on and strict, which is what LimitsService
//     needs (it knows the caller only by the verified certificate of its peer
//     and answers nothing over cleartext). Only `urls` is made strict: the
//     redirect is fronted by a gateway that forwards cleartext, and the chart
//     refuses a strict redirect;
//   - `web.admin.enabled`. The route is on in every lane (see AppSet), which
//     the chart requires, and renders the admin rule that marks admin requests;
//   - the web ingress policy, admitting only the gateway's proxy pods: ONE
//     peer with both a namespace selector and a pod selector, as the chart
//     requires, built from the labels the environment named.
func (c Config) adminSet() []string {
	if !c.Admin {
		return nil
	}

	set := []string{
		"tls.components.urls.mode=strict",
		"tls.trustDomain=" + c.TLSTrustDomain,
		"web.admin.enabled=true",
		"networkPolicy.web.enabled=true",
	}

	for _, l := range c.GatewayNamespaceLabels {
		set = append(set, "networkPolicy.web.from[0].namespaceSelector.matchLabels."+setKey(l.Key)+"="+l.Value)
	}

	for _, l := range c.GatewayPodLabels {
		set = append(set, "networkPolicy.web.from[0].podSelector.matchLabels."+setKey(l.Key)+"="+l.Value)
	}

	return set
}

// setKey escapes a label key for helm's --set path syntax, where '.' is a
// level.
func setKey(k string) string { return strings.ReplaceAll(k, ".", `\.`) }

// stringSets are the values helm must read as strings: a label value of
// `true` or `1` would otherwise become a boolean or a number, which a
// selector refuses.
var stringSets = []string{"networkPolicy.web.from[", "tls.trustDomain="}

// setFlag is the helm flag that carries one value of a set.
func setFlag(s string) string {
	for _, p := range stringSets {
		if strings.HasPrefix(s, p) {
			return "--set-string"
		}
	}

	return "--set"
}
