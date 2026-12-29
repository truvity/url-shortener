package charts_test

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/truvity/policy/conformance"
	"github.com/truvity/policy/transport"

	"github.com/truvity/url-shortener/internal/config"

	yaml "go.yaml.in/yaml/v3"
)

// The peer listener that needs no certificate (`workloadToken.peerListener`,
// templates/peer-listener.yaml): what a release without certificates renders,
// what is refused, and that a running install can be moved to it, and back,
// one step at a time without a refused call.

const (
	peerIssuer = "https://oidc.example.com/id/EXAMPLE"
	peerPort   = 8444
)

// noCertificateValues is the end state (testdata/workload-token-no-certificate.yaml).
func noCertificateValues(extra ...string) []string {
	return append([]string{"-f", filepath.Join("testdata", "workload-token-no-certificate.yaml")}, extra...)
}

// withCertificates turns the transport of the end state back on, with the
// prober admitted by its certificate as an operator has it.
func withCertificates(urlsMode string, extra ...string) []string {
	return noCertificateValues(append([]string{
		"--set", "tls.mode=permissive", "--set", "tls.components.urls.mode=" + urlsMode, "--set", "tls.trustDomain=example.invalid",
		"--set", "tls.peers.urls[0].namespace=default", "--set", "tls.peers.urls[0].serviceAccount=example-prober",
		"--set", "tls.peers.redirect[0].namespace=default", "--set", "tls.peers.redirect[0].serviceAccount=example-prober",
	}, extra...)...)
}

func mustRender(t *testing.T, args []string) string {
	t.Helper()
	out, err := render(t, args...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}
	return out
}

// load reads one configuration file of a render with the loader its binary uses.
func load[T any](t *testing.T, out, file string, loader func(string) (T, error)) T {
	t.Helper()
	path := filepath.Join(t.TempDir(), file)
	if err := os.WriteFile(path, conformance.ConfigMapData(t, []byte(out), file), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loader(path)
	if err != nil {
		t.Fatalf("the binary refuses %s: %v", file, err)
	}
	return cfg
}

// Off, and said out loud with a port, nothing of it renders: neither beside
// tokens nor without them.
func TestThePeerListenerIsOptIn(t *testing.T) {
	for name, base := range map[string][]string{"defaults": defaults(), "tokens on": callersValues()} {
		t.Run(name, func(t *testing.T) {
			want := mustRender(t, base)
			got := mustRender(t, append(slices.Clone(base), "--set", "workloadToken.peerListener.mode=off", "--set", "workloadToken.peerListener.port=9444"))
			if want != got {
				t.Errorf("off is not the default render:\n%s", firstDifference(want, got))
			}
			for _, trace := range []string{"8444", "-peer", "peerAddress", "plainHTTP", "proberCaller"} {
				if strings.Contains(strings.ReplaceAll(withoutComments(want), "url-shortener-peer", ""), trace) {
					t.Errorf("the default render mentions %q", trace)
				}
			}
		})
	}
}

// THE point of it: with the transport off and tokens on, none of the release's
// workloads (its five components, the prober, the migration and the sample)
// mounts a certificate, and nothing of the transport is left to be granted,
// configured or dialled.
func TestAReleaseWithoutCertificatesMountsNone(t *testing.T) {
	out := mustRender(t, noCertificateValues())
	for _, trace := range []string{"csi:", "csi.", "spiffe", "certificaterequests", "/var/run/identity", "trustDomain", "https://example-", "certFile"} {
		if strings.Contains(strings.ToLower(withoutComments(out)), strings.ToLower(trace)) {
			t.Errorf("the render still mentions %q", trace)
		}
	}
	seen := map[string]bool{}
	for _, m := range documents(t, out) {
		if m["kind"] == "Deployment" {
			seen[strings.TrimPrefix(docNameOf(m), "example-")] = true
			for _, v := range deploymentPod(t, out, docNameOf(m))["volumes"].([]any) {
				if v := v.(map[string]any); v["csi"] != nil || v["name"] == "identity" {
					t.Errorf("%s mounts %v", docNameOf(m), v)
				}
			}
		}
	}
	for _, c := range []string{"log", "prober", "redirect", "stat", "urls", "web"} {
		if !seen[c] {
			t.Errorf("no Deployment of %s was looked at: %v", c, seen)
		}
	}

	// The three callers have a token to show instead, each as its own account.
	for _, c := range []string{"web", "stat", "prober"} {
		pod := deploymentPod(t, out, "example-"+c)
		if v, m := tokenVolumes(t, pod, "url-shortener-peer"); v != 1 || m != 1 {
			t.Errorf("%s has %d token volumes and %d mounts, want one of each", c, v, m)
		}
		if pod["serviceAccountName"] != "example-"+c {
			t.Errorf("%s runs as %v, want its own account", c, pod["serviceAccountName"])
		}
	}
	accounts := map[string]bool{}
	for _, m := range documents(t, out) {
		if m["kind"] == "ServiceAccount" {
			accounts[docNameOf(m)] = true
		}
	}
	if !accounts["example-prober"] {
		t.Errorf("the prober names an account nobody renders: %v", accounts)
	}
}

// What each component is told in that release is what its binary accepts, by
// its schema and by its loader's own rules.
func TestAReleaseWithoutCertificatesIsWhatTheBinariesAccept(t *testing.T) {
	out := mustRender(t, noCertificateValues())
	for _, tc := range rendered() {
		t.Run(tc.file, func(t *testing.T) {
			conformance.ValidDocument(t, conformance.ConfigMapData(t, []byte(out), tc.file), tc.schema())
		})
	}
	conformance.ValidDocument(t, conformance.ConfigMapData(t, []byte(out), "prober.yaml"), config.Read("prober.json"))

	web := config.WorkloadTokenCaller{Issuer: peerIssuer, Subject: "system:serviceaccount:default:example-web"}
	prober := config.WorkloadTokenCaller{Issuer: peerIssuer, Subject: "system:serviceaccount:default:example-prober"}

	urls := load(t, out, "urls.yaml", config.LoadUrls)
	if urls.WorkloadToken.PeerAddress != ":8444" || urls.WorkloadToken.Mode != config.WorkloadTokenToken || len(urls.Limits.Peers) != 0 {
		t.Errorf("urls is told %+v and limits %+v", urls.WorkloadToken, urls.Limits)
	}
	if !slices.Equal(urls.Limits.Callers, []config.WorkloadTokenCaller{web}) {
		t.Errorf("LimitsService admits %v, want the front end alone", urls.Limits.Callers)
	}
	redirect := load(t, out, "redirect.yaml", config.LoadRedirect)
	if redirect.WorkloadToken.PeerAddress != ":8444" {
		t.Errorf("redirect is told %+v", redirect.WorkloadToken)
	}
	for name, a := range map[string]config.Audit{"urls": urls.Audit, "redirect": redirect.Audit} {
		if a.Prober != nil || a.ProberCaller == nil || *a.ProberCaller != prober {
			t.Errorf("%s knows the prober as %v and %v, want its workload token's name alone", name, a.Prober, a.ProberCaller)
		}
	}
	p := load(t, out, "prober.yaml", config.LoadProber)
	if p.Urls.Address != "http://example-urls-peer:8444" || p.Redirect.Address != "http://example-redirect-peer:8444" || !p.WorkloadToken.PlainHTTP {
		t.Errorf("the prober dials %s and %s with %+v", p.Urls.Address, p.Redirect.Address, p.WorkloadToken)
	}
}

// Only a component that is reachable without a certificate BY DESIGN may be,
// so each thing that keeps a stranger out is required at render time.
func TestThePeerListenerIsRefusedWithoutWhatGuardsIt(t *testing.T) {
	on := noCertificateValues
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"tokens off":                {on("--set", "workloadToken.mode=off"), "needs workloadToken.mode dual or token"},
		"dual without certificates": {on("--set", "workloadToken.mode=dual"), "set workloadToken.mode to token first"},
		"serve without certificates": {on("--set", "workloadToken.peerListener.mode=serve"),
			"Set workloadToken.peerListener.mode to call first"},
		"dual, redirect without a certificate": {withCertificates("strict", "--set", "workloadToken.mode=dual", "--set", "tls.mode=off"),
			"set workloadToken.mode to token first"},
		"no policy of urls":             {on("--set", "networkPolicy.urls.enabled=false"), "needs networkPolicy.urls.enabled"},
		"no policy of redirect":         {on("--set", "networkPolicy.redirect.enabled=false"), "needs networkPolicy.redirect.enabled"},
		"no audience":                   {on("--set", "workloadToken.audience="), "audience"},
		"no callers":                    {on("--set", "workloadToken.callers=null"), "does not list"},
		"the web is not a caller":       {on("--set", "workloadToken.callers[1].subject=system:serviceaccount:default:other"), "refuse this release's web"},
		"the counter is not a caller":   {on("--set", "workloadToken.callers[2].subject=system:serviceaccount:default:other"), "refuse this release's stat"},
		"the prober is not a caller":    {on("--set", "workloadToken.callers[0].subject=system:serviceaccount:default:other"), "refuse this release's prober"},
		"the web sends no token":        {on("--set", "web.workloadToken.audience="), "needs web.workloadToken.audience"},
		"the counter sends another one": {on("--set", "stat.workloadToken.audience=other"), "needs stat.workloadToken.audience"},
		"the prober sends no token":     {on("--set", "prober.workloadToken.audience="), "needs prober.workloadToken.audience"},
		"two issuers, none its own": {on("--set", "workloadToken.issuers[1].issuer=https://oidc.other.example.com"),
			"workloadToken.ownIssuer is required"},
		"an own issuer nobody lists": {on("--set", "workloadToken.ownIssuer=https://oidc.other.example.com"), "is not one of workloadToken.issuers"},
		"a shared web account":       {on("--set", "serviceAccount.components.web.name=example-prober"), "web and the prober would both run"},
		"the ordinary port":          {on("--set", "workloadToken.peerListener.port=8080"), "is taken"},
		"no port":                    {on("--set", "workloadToken.peerListener.port=null"), "from 1024 to 65535"},
		"the authenticated port":     {on("--set", "workloadToken.peerListener.port=8443"), "is taken"},
		"an unknown mode":            {on("--set", "workloadToken.peerListener.mode=on"), "peerListener"},
		"a broker certificate": {on("--set", "events.tls.enabled=true", "--set", "events.tls.caConfigMap=ca"),
			"events.tls.enabled presents redirect's workload identity"},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := render(t, tc.args...)
			if err == nil {
				t.Fatal("rendered, and should not have")
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("the refusal does not mention %q:\n%s", tc.want, out)
			}
		})
	}

	// With two issuers and the release's own named, the web of the other cluster is another account.
	out := mustRender(t, on("--set", "workloadToken.issuers[1].issuer=https://oidc.other.example.com", "--set", "workloadToken.ownIssuer="+peerIssuer))
	if c := load(t, out, "urls.yaml", config.LoadUrls).Limits.Callers; len(c) != 1 || c[0].Issuer != peerIssuer {
		t.Errorf("LimitsService admits %v", c)
	}
}

// The network: the peer port of `urls` from its own callers, that of
// `redirect` from the prober alone, and the public port of `redirect` from the
// gateway. Nobody else is named, the gateway not on a peer port.
func TestThePeerPortsAreForTheReleasesCallersAlone(t *testing.T) {
	const gateway = "namespaceSelector[kubernetes.io/metadata.name=example-gateway-system] podSelector[app.kubernetes.io/name=example-gateway-proxy]"
	own := func(c string) string {
		return "podSelector[app.kubernetes.io/component=" + c + ",app.kubernetes.io/instance=example]"
	}
	out := mustRender(t, noCertificateValues())
	policies := policiesOf(t, out)
	peers, ports := peerSelectors(t, policies["example-urls"])
	if !slices.Equal(peers, []string{own("web"), own("stat"), own("prober")}) || !slices.Contains(ports, "TCP/8444") {
		t.Errorf("urls admits %v on %v", peers, ports)
	}

	rules := func(p map[string]any) map[string]string {
		got := map[string]string{}
		for _, r := range p["spec"].(map[string]any)["ingress"].([]any) {
			one := map[string]any{"spec": map[string]any{"ingress": []any{r}}}
			peers, ports := peerSelectors(t, one)
			if len(peers) == 0 {
				t.Errorf("a rule without peers admits every source: %v", r)
			}
			got[strings.Join(peers, ";")] = strings.Join(ports, " ")
		}
		return got
	}
	want := map[string]string{gateway: "TCP/8080", own("prober"): "TCP/8080 TCP/8443 TCP/8444"}
	if got := rules(policies["example-redirect"]); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("redirect admits %v, want %v", got, want)
	}

	// Without a prober nobody reaches the peer ports of redirect; a caller from outside does when it is named.
	off := []string{"--set", "prober.enabled=false"}
	if got := rules(policiesOf(t, mustRender(t, noCertificateValues(off...)))["example-redirect"]); len(got) != 1 || got[gateway] != "TCP/8080" {
		t.Errorf("with the prober off redirect admits %v", got)
	}
	named := append(slices.Clone(off), "--set", "networkPolicy.redirect.extraFrom[0].podSelector.matchLabels.app=other")
	if got := rules(policiesOf(t, mustRender(t, noCertificateValues(named...)))["example-redirect"]); got["podSelector[app=other]"] != want[own("prober")] {
		t.Errorf("a named caller is admitted as %v", got)
	}

	// Its own switch: on without the peer listener it leaves that port out, and it never renders without the gateway.
	plain := []string{
		"--set", "networkPolicy.redirect.enabled=true", "--set", "prober.enabled=true",
		"--set", "networkPolicy.redirect.from[0].podSelector.matchLabels.app=gateway",
	}
	if got := rules(policiesOf(t, mustRender(t, defaults(plain...)))["example-redirect"]); got[own("prober")] != "TCP/8080 TCP/8443" {
		t.Errorf("without the peer listener redirect admits %v", got)
	}
	if out, err := render(t, defaults(plain[:2]...)...); err == nil || !strings.Contains(out, "non-empty networkPolicy.redirect.from") {
		t.Errorf("a redirect policy without the gateway: %v\n%s", err, out)
	}

	// Both components verify tokens, so both reach the issuer, although neither has a certificate.
	if comps, _, _, _, _ := egressOf(t, policies[egressPolicy]); !slices.Equal(comps, []string{"urls", "redirect"}) {
		t.Errorf("the issuer is reached by %v", comps)
	}
}

// The remote alerts render nothing of it.
func TestTheRemoteAlertsRenderNoPeerListener(t *testing.T) {
	out := mustRender(t, noCertificateValues("--set", "alerts.remote.enabled=true", "--set", "alerts.remote.clusterName=other", "--set", "alerts.remote.namespace=shop"))
	if strings.Contains(out, "kind: Service") || strings.Contains(out, "NetworkPolicy") {
		t.Errorf("a remote-alerts render holds a listener's objects:\n%s", out)
	}
}

// release is one step of the move, as its pods see it.
type release struct {
	out      string
	urls     config.Urls
	redirect config.Redirect
	prober   config.Prober
	services map[string]int // "name:port" to the target port
	policies map[string]map[string]any
}

func releaseOf(t *testing.T, args []string) release {
	t.Helper()
	out := mustRender(t, args)
	r := release{
		out:      out,
		urls:     load(t, out, "urls.yaml", config.LoadUrls),
		redirect: load(t, out, "redirect.yaml", config.LoadRedirect),
		prober:   load(t, out, "prober.yaml", config.LoadProber),
		services: map[string]int{},
		policies: policiesOf(t, out),
	}
	for _, m := range documents(t, out) {
		if m["kind"] != "Service" {
			continue
		}
		for _, p := range m["spec"].(map[string]any)["ports"].([]any) {
			port := p.(map[string]any)
			target := port["port"]
			if n, ok := port["targetPort"].(int); ok {
				target = n
			}
			r.services[fmt.Sprintf("%s:%v", docNameOf(m), port["port"])] = target.(int)
		}
	}
	return r
}

// call is one call a pod of a release makes: where to, and what it shows.
type call struct {
	caller, component, address string
	certificate                bool
	// token says that the token is sent to this address.
	token bool
}

// calls are all the calls of the release's own callers.
func (r release) calls(t *testing.T) []call {
	t.Helper()
	sent := func(address, file string, plain bool) bool {
		return file != "" && (strings.HasPrefix(address, "https://") || plain)
	}
	p := r.prober
	got := []call{
		{"prober", "urls", p.Urls.Address, p.TLS.CertFile != "", sent(p.Urls.Address, p.WorkloadToken.TokenFile, p.WorkloadToken.PlainHTTP)},
		{"prober", "redirect", p.Redirect.Address, p.TLS.CertFile != "", sent(p.Redirect.Address, p.WorkloadToken.TokenFile, p.WorkloadToken.PlainHTTP)},
	}
	for _, c := range []string{"web", "stat"} {
		var cfg struct {
			Urls          struct{ Address string }
			TLS           struct{ CertFile string } `yaml:"tls"`
			WorkloadToken struct {
				TokenFile string `yaml:"tokenFile"`
				PlainHTTP bool   `yaml:"plainHTTP"`
			} `yaml:"workloadToken"`
		}
		doc := conformance.ConfigMapData(t, []byte(r.out), c+".yaml")
		if err := yaml.Unmarshal(doc, &cfg); err != nil {
			t.Fatal(err)
		}
		got = append(got, call{c, "urls", cfg.Urls.Address, strings.Contains(string(doc), "certFile"),
			sent(cfg.Urls.Address, cfg.WorkloadToken.TokenFile, cfg.WorkloadToken.PlainHTTP)})
	}
	return got
}

// refusal says why a pod of r would refuse c, or nothing: the rules of the
// binaries (cmd/urls, cmd/redirect, internal/workloadtoken), on what the chart
// told them. The web's call must also be let into LimitsService, and the
// prober's be known for the prober's.
func (r release) refusal(c call) string {
	tls, wt, audit := r.urls.TLS, r.urls.WorkloadToken, r.urls.Audit
	if c.component == "redirect" {
		tls, wt, audit = r.redirect.TLS, r.redirect.WorkloadToken, r.redirect.Audit
	}
	u, err := url.Parse(c.address)
	if err != nil {
		return err.Error()
	}
	target, ok := r.services[u.Host]
	if !ok {
		return "no Service at " + u.Host
	}
	account := transport.Peer{Namespace: "default", ServiceAccount: "example-" + c.caller}
	named := config.WorkloadTokenCaller{Issuer: peerIssuer, Subject: "system:serviceaccount:default:example-" + c.caller}
	admitted := c.token && slices.Contains(wt.Callers, named)
	at := fmt.Sprintf(":%d", target)

	switch {
	case wt.PeerAddress != "" && at == wt.PeerAddress:
		if u.Scheme != "http" {
			return "TLS to the plain listener"
		}
		if !admitted {
			return "no admitted token"
		}
		if c.caller == "web" && !slices.Contains(r.urls.Limits.Callers, named) {
			return "LimitsService refuses the web's token"
		}
		if c.caller == "prober" && (audit.ProberCaller == nil || *audit.ProberCaller != named) {
			return "the prober's calls would be metered"
		}
	case (tls.Mode == transport.Permissive && at == tls.Address) || (tls.Mode == transport.Strict && target == 8080):
		if u.Scheme != "https" || !c.certificate || !slices.Contains(tls.Peers, account) {
			return "refused at the handshake"
		}
		if wt.Mode == config.WorkloadTokenToken && !admitted {
			return "no admitted token"
		}
		if c.caller == "web" && !slices.Contains(r.urls.Limits.Peers, account) {
			return "LimitsService refuses the web's certificate"
		}
		if c.caller == "prober" && (audit.Prober == nil || *audit.Prober != account) {
			return "the prober's calls would be metered"
		}
	default:
		return "no authenticated listener at " + c.address
	}
	return ""
}

// Pods of two neighbouring steps run side by side during a rollout, in either
// direction, so every call of either must be admitted by the servers of both,
// and the network of either step must let it through. The steps are those
// values.yaml lists; what a skipped step would break is shown as well, so that
// this test is known to see it.
func TestEveryStepToAReleaseWithoutCertificatesKeepsEveryCall(t *testing.T) {
	for _, urlsMode := range []string{"permissive", "strict"} {
		t.Run(urlsMode, func(t *testing.T) {
			steps := []struct {
				name string
				release
			}{
				{"0 certificates and tokens", releaseOf(t, withCertificates(urlsMode, "--set", "workloadToken.peerListener.mode=off",
					"--set", "networkPolicy.urls.enabled=false", "--set", "networkPolicy.redirect.enabled=false"))},
				{"1 serve", releaseOf(t, withCertificates(urlsMode, "--set", "workloadToken.peerListener.mode=serve"))},
				{"2 call", releaseOf(t, withCertificates(urlsMode))},
				{"3 no certificates", releaseOf(t, noCertificateValues())},
			}
			for i, from := range steps {
				for j := max(0, i-1); j <= min(len(steps)-1, i+1); j++ {
					to := steps[j]
					for _, c := range from.calls(t) {
						if why := to.refusal(c); why != "" {
							t.Errorf("%s of step %q to %s of step %q: %s", c.caller, from.name, c.component, to.name, why)
						}
						if why := policyRefusal(t, to.policies, c); why != "" {
							t.Errorf("the network of step %q stops %s of step %q: %s", to.name, c.caller, from.name, why)
						}
					}
				}
			}
			for _, skip := range [][2]int{{2, 0}, {1, 3}} {
				from, to := steps[skip[0]], steps[skip[1]]
				for _, c := range from.calls(t) {
					if to.refusal(c) == "" {
						t.Errorf("%s of step %q reaches step %q: the order would not matter, or this test does not see it", c.caller, from.name, to.name)
					}
				}
			}
		})
	}
}

// policyRefusal says whether the NetworkPolicy of the component called, when there is one, leaves the call out.
func policyRefusal(t *testing.T, policies map[string]map[string]any, c call) string {
	t.Helper()
	policy, ok := policies["example-"+c.component]
	if !ok {
		return ""
	}
	port := c.address[strings.LastIndex(c.address, ":")+1:]
	for _, r := range policy["spec"].(map[string]any)["ingress"].([]any) {
		peers, ports := peerSelectors(t, map[string]any{"spec": map[string]any{"ingress": []any{r}}})
		if slices.Contains(ports, "TCP/"+port) && strings.Contains(strings.Join(peers, ";"), "component="+c.caller+",") {
			return ""
		}
	}
	return "no rule for " + c.address
}
