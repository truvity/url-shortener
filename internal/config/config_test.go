package config_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/truvity/policy/conformance"

	"github.com/truvity/url-shortener/internal/config"
)

// Each binary's type and its schema describe the same fields.
//
// This is the drift check the configuration contract asks for, and the
// failure it exists for is mundane: a field renamed on one side only. The
// deployment then sets a key nothing reads, or the binary reads a key nothing
// sets, and in both cases the service starts on a default nobody chose.
func TestEveryConfigurationTypeMatchesItsSchema(t *testing.T) {
	for name, tc := range map[string]struct {
		value  any
		schema string
	}{
		"migrate":  {config.Migrate{}, "migrate.json"},
		"redirect": {config.Redirect{}, "redirect.json"},
		"urls":     {config.Urls{}, "urls.json"},
		"prober":   {config.Prober{}, "prober.json"},
	} {
		t.Run(name, func(t *testing.T) {
			conformance.TypeMatchesSchema(t, tc.value, config.Read(tc.schema))
		})
	}
}

// The configuration each binary ships as an example actually loads.
//
// A documented configuration that would be refused at start-up is worse than
// none, because it is the one people copy.
func TestTheExampleConfigurationsLoad(t *testing.T) {
	t.Run("migrate", func(t *testing.T) {
		cfg, err := config.LoadMigrate("testdata/migrate.yaml")
		if err != nil {
			t.Fatal(err)
		}
		if cfg.OwnerRole == "" {
			t.Error("ownerRole did not decode")
		}
		if cfg.Counters != nil {
			t.Error("the example names a counters' database: absent must stay absent")
		}
	})

	t.Run("migrate with the counters' database", func(t *testing.T) {
		cfg, err := config.LoadMigrate("testdata/migrate-counters.yaml")
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Counters == nil || cfg.Counters.OwnerRole != "atoom_primary_owner" || cfg.Counters.AppRole != "atoom_primary_app" {
			t.Errorf("counters did not decode: %+v", cfg.Counters)
		}
	})

	t.Run("redirect", func(t *testing.T) {
		cfg, err := config.LoadRedirect("testdata/redirect.yaml")
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Events.RedirectSubject == "" || cfg.Events.RequestSubject == "" {
			t.Error("the subjects did not decode")
		}
		if cfg.Probes.Address == "" {
			t.Error("probes.address did not decode")
		}
	})

	t.Run("urls", func(t *testing.T) {
		cfg, err := config.LoadUrls("testdata/urls.yaml")
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Listen.Address == "" {
			t.Error("listen.address did not decode")
		}
	})

	t.Run("prober", func(t *testing.T) {
		cfg, err := config.LoadProber("testdata/prober.yaml")
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Interval == "" {
			t.Error("interval did not decode")
		}
		if cfg.Urls.Address == "" || cfg.Redirect.Address == "" {
			t.Error("urls.address or redirect.address did not decode")
		}
	})
}

// The counter carries no database credential at all, and that is asserted
// rather than left to a reading of the type.
//
// It is the ownership rule showing up as an absence, which is the shape it
// usually takes: the table belongs to the URL service, the counter asks it,
// and the credential this component would otherwise hold — with whatever
// rights that credential carried — simply does not exist here.
func TestTheCounterCannotReachTheDatabase(t *testing.T) {
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(config.Read("stat.json"), &schema); err != nil {
		t.Fatal(err)
	}
	if _, ok := schema.Properties["database"]; ok {
		t.Error("stat.json describes a database: the counter does not own the table")
	}
	// Structural rather than a search for the word, because every `$ref` in
	// this file is a URL and would match one.
	if bytes.Contains(config.Read("stat.json"), []byte("fragments/postgres.json")) {
		t.Error("stat.json references the postgres fragment: the counter asks the URL service instead")
	}
	// The Go type is gone with the Go component — the counter is Kotlin
	// now — but the SCHEMA is still this repository's, and the chart still
	// renders against it. The rule outlives the language.
}

// A null tls.peers is refused by the SCHEMA, not merely avoided by a
// chart's toYaml rendering trick.
//
// `peers:` followed by nothing is YAML null, not an empty array — the
// fragment (schemas/fragments/tls.json) types `peers` as an array, and a
// JSON Schema array property does not admit null. A chart that rendered it
// anyway (empty `{{- range }}` over an empty list, rather than `toYaml`)
// would crash-loop every prober against a fresh `tls.peers: []` install,
// silently: the Deployment reports Ready throughout. This is the schema's
// own half of that guarantee, proved directly against LoadProber rather
// than through a chart render — see the application chart's own
// prober tests (charts/prober_test.go) for the render side.
func TestTLSPeersNullIsRefused(t *testing.T) {
	const path = "testdata/prober-null-peers.yaml"
	writeFixture(t, path, `probes:
  address: ":7070"
log:
  level: info
drain:
  seconds: 5
interval: "10s"
keyPrefix: "probe-"
urls:
  address: https://urls:8080
redirect:
  address: https://redirect:8080
tls:
  mode: strict
  certFile: /var/run/identity/tls.crt
  keyFile: /var/run/identity/tls.key
  caFile: /var/run/identity/ca.crt
  trustDomain: example.invalid
  peers:
`)

	_, err := config.LoadProber(path)
	if err == nil {
		t.Fatal("a null tls.peers was accepted")
	}
	if !strings.Contains(err.Error(), "peers") {
		t.Errorf("the refusal does not name tls.peers: %v", err)
	}
}

// A password written into the file is refused, and the error does not repeat
// it. The schemas are strict everywhere, not only at the top level, which is
// what makes this true of a nested object.
func TestAPasswordInTheFileIsRefused(t *testing.T) {
	const withPassword = "testdata/redirect-with-password.yaml"
	writeFixture(t, withPassword, `listen:
  address: ":8080"
probes:
  address: ":7070"
events:
  nats:
    url: nats://nats:4222
    password: hunter2-never-in-a-file
  redirectSubject: a
  requestSubject: b
`)

	_, err := config.LoadRedirect(withPassword)
	if err == nil {
		t.Fatal("a password in the configuration file was accepted")
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("the error quoted the secret it refused:\n%v", err)
	}
	if !strings.Contains(err.Error(), "password") {
		t.Errorf("the error does not name the offending key:\n%v", err)
	}
}

// The connection is not in the file at all. It comes from the libpq
// environment the platform's client reads, so a file that still carries the
// old `database` block (a URL, a password variable) is refused by name rather
// than half-obeyed: nothing reads it any more, and a setting nothing reads
// is a setting a deployment believes it has.
func TestADatabaseBlockInTheFileIsRefused(t *testing.T) {
	const stale = "testdata/urls-with-database.yaml"
	writeFixture(t, stale, `listen:
  address: ":8080"
probes:
  address: ":7070"
database:
  url: postgres://urls@db:5432/url_shortener?sslmode=require
`)

	_, err := config.LoadUrls(stale)
	if err == nil {
		t.Fatal("a database block was accepted: the connection is read from the environment")
	}
	if !strings.Contains(err.Error(), "database") {
		t.Errorf("the refusal does not name the database block: %v", err)
	}
}

const urlsBase = `listen:
  address: ":8080"
probes:
  address: ":7070"
log:
  level: info
drain:
  seconds: 20
`

// Admission is off unless the file turns it on: no `quota` block, and a block
// with `mode: off`, are the same, and neither names anything else.
func TestAdmissionIsOffByDefault(t *testing.T) {
	const path = "testdata/urls-quota-off.yaml"
	for name, body := range map[string]string{
		"absent":   urlsBase,
		"mode off": urlsBase + "quota:\n  mode: \"off\"\n",
		"no mode":  urlsBase + "quota:\n  customer: internal\n",
	} {
		t.Run(name, func(t *testing.T) {
			writeFixture(t, path, body)
			cfg, err := config.LoadUrls(path)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Quota.Mode != "" && cfg.Quota.Mode != "off" {
				t.Errorf("admission is %q", cfg.Quota.Mode)
			}
		})
	}
}

// `admin` and `on` need nothing but the mode: the counters are in the
// service's own database. A mode that is not one of the three, and the keys
// that went with DynamoDB, are refused by name rather than ignored.
func TestAdmissionModes(t *testing.T) {
	const path = "testdata/urls-quota-on.yaml"

	for _, mode := range []string{"admin", "on"} {
		writeFixture(t, path, urlsBase+"quota:\n  mode: \""+mode+"\"\n  customer: internal\n")
		cfg, err := config.LoadUrls(path)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Quota.Mode != mode || cfg.Quota.Customer != "internal" {
			t.Errorf("the quota block did not decode: %+v", cfg.Quota)
		}
	}

	for name, body := range map[string]string{
		"an unknown mode":         "quota:\n  mode: sometimes\n",
		"the old switch":          "quota:\n  enabled: true\n",
		"a table nothing reads":   "quota:\n  mode: \"on\"\n  table: example-quota\n",
		"a region nothing reads":  "quota:\n  mode: \"on\"\n  region: eu-west-1\n",
		"a customer with a slash": "quota:\n  mode: \"on\"\n  customer: a/b\n",
	} {
		t.Run(name, func(t *testing.T) {
			writeFixture(t, path, urlsBase+body)
			if _, err := config.LoadUrls(path); err == nil {
				t.Fatal("the file was accepted")
			}
		})
	}
}

const workloadTokenBlock = `tls:
  mode: permissive
  address: ":8443"
  certFile: /var/run/identity/tls.crt
  keyFile: /var/run/identity/tls.key
  caFile: /var/run/identity/ca.crt
  trustDomain: example.invalid
  peers: []
workloadToken:
  mode: dual
  audience: url-shortener-peer
  ownSubject: system:serviceaccount:shop:shop-urls
  issuers:
    - issuer: https://issuer.example.com
      algorithms: [ES256]
      maxLifetimeSeconds: 600
  callers:
    - issuer: https://issuer.example.com
      subject: system:serviceaccount:shop:shop-web
`

// The workload token block decodes on both listeners' binaries, and what is
// absent is `off`.
func TestWorkloadTokenDecodes(t *testing.T) {
	const path = "testdata/urls-workload-token.yaml"
	writeFixture(t, path, urlsBase+workloadTokenBlock)
	cfg, err := config.LoadUrls(path)
	if err != nil {
		t.Fatal(err)
	}
	w := cfg.WorkloadToken
	if w.Mode != "dual" || w.Audience != "url-shortener-peer" || len(w.Issuers) != 1 || len(w.Callers) != 1 ||
		w.Issuers[0].Lifetime() != 600 || w.Callers[0].Subject != "system:serviceaccount:shop:shop-web" {
		t.Errorf("the block did not decode: %+v", w)
	}
	for _, tc := range []struct {
		name  string
		types []string
		want  string
	}{
		{"no list", nil, "absent JWT at+jwt"},
		{"an empty list", []string{}, "absent JWT at+jwt"},
		{"an explicit list is not widened", []string{config.TypeAbsent}, "absent"},
		{"an explicit list of two", []string{config.TypeJWT, config.TypeATJWT}, "JWT at+jwt"},
	} {
		is := config.WorkloadTokenIssuer{Types: tc.types}
		if got := strings.Join(is.TypeList(), " "); got != tc.want {
			t.Errorf("%s: TypeList = %q, want %q", tc.name, got, tc.want)
		}
	}
	if got := strings.Join(w.Issuers[0].TypeList(), " "); got != "absent JWT at+jwt" {
		t.Errorf("types of the decoded file default to %q", got)
	}

	writeFixture(t, "testdata/redirect-workload-token.yaml", `listen:
  address: ":8080"
probes:
  address: ":7070"
events:
  nats:
    url: nats://nats:4222
  redirectSubject: a
  requestSubject: b
`+workloadTokenBlock)
	if r, err := config.LoadRedirect("testdata/redirect-workload-token.yaml"); err != nil || !r.WorkloadToken.Enabled() {
		t.Errorf("redirect: %v, %+v", err, r.WorkloadToken)
	}

	writeFixture(t, path, urlsBase)
	cfg, err = config.LoadUrls(path)
	if err != nil || cfg.WorkloadToken.Enabled() {
		t.Errorf("an absent block: %v, enabled %v", err, cfg.WorkloadToken.Enabled())
	}
}

// What a configuration must not be, refused before anything listens.
func TestWorkloadTokenValidation(t *testing.T) {
	const path = "testdata/urls-workload-token-bad.yaml"
	replace := func(old, new string) string {
		if !strings.Contains(workloadTokenBlock, old) {
			t.Fatalf("the base block lacks %q", old)
		}
		return strings.Replace(workloadTokenBlock, old, new, 1)
	}
	for name, tc := range map[string]struct {
		block string
		want  string
	}{
		"no audience":                            {replace("  audience: url-shortener-peer\n", ""), "audience"},
		"no issuers":                             {replace("  issuers:\n    - issuer: https://issuer.example.com\n      algorithms: [ES256]\n      maxLifetimeSeconds: 600\n", "  issuers: []\n"), "issuers"},
		"no callers":                             {strings.Split(workloadTokenBlock, "  callers:")[0] + "  callers: []\n", "callers"},
		"no own subject":                         {replace("  ownSubject: system:serviceaccount:shop:shop-urls\n", ""), "ownSubject"},
		"the own account":                        {replace("subject: system:serviceaccount:shop:shop-web", "subject: system:serviceaccount:shop:shop-urls"), "own ServiceAccount"},
		"a default account":                      {replace("subject: system:serviceaccount:shop:shop-web", "subject: system:serviceaccount:shop:default"), "default ServiceAccount"},
		"a default account of another namespace": {replace("subject: system:serviceaccount:shop:shop-web", "subject: system:serviceaccount:elsewhere:default"), "default ServiceAccount"},
		"a wildcard":                             {replace("subject: system:serviceaccount:shop:shop-web", "subject: system:serviceaccount:shop:*"), "subject"},
		"not a ServiceAccount":                   {replace("subject: system:serviceaccount:shop:shop-web", "subject: alice"), "subject"},
		"a caller of an unknown issuer":          {replace("      subject: system:serviceaccount:shop:shop-web", "      subject: system:serviceaccount:shop:shop-web\n    - issuer: https://unlisted.example.com\n      subject: system:serviceaccount:shop:shop-stat"), "not one of workloadToken.issuers"},
		"a caller twice":                         {workloadTokenBlock + "    - issuer: https://issuer.example.com\n      subject: system:serviceaccount:shop:shop-web\n", "twice"},
		"an http issuer":                         {strings.ReplaceAll(workloadTokenBlock, "https://issuer.example.com", "http://issuer.example.com"), "issuer"},
		"an unknown algorithm":                   {replace("[ES256]", "[HS256]"), "algorithms"},
		"a lifetime over a day":                  {replace("600", "100000"), "maxLifetimeSeconds"},
		"an unknown type":                        {replace("      algorithms: [ES256]\n", "      algorithms: [ES256]\n      types: [other]\n"), "types"},
		"an unknown mode":                        {replace("mode: dual", "mode: sometimes"), "mode"},
		"a subject key nothing reads":            {replace("  audience:", "  header: X-Token\n  audience:"), "header"},
	} {
		t.Run(name, func(t *testing.T) {
			writeFixture(t, path, urlsBase+tc.block)
			_, err := config.LoadUrls(path)
			if err == nil {
				t.Fatal("the file was accepted")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("the refusal does not name %q: %v", tc.want, err)
			}
		})
	}

	t.Run("a mode with the transport off", func(t *testing.T) {
		body := strings.Replace(workloadTokenBlock, "mode: permissive", "mode: \"off\"", 1)
		writeFixture(t, path, urlsBase+body)
		if _, err := config.LoadUrls(path); err == nil || !strings.Contains(err.Error(), "tls.mode") {
			t.Errorf("transport off with workload tokens on: %v", err)
		}
	})

	t.Run("mode off keeps the lists unread", func(t *testing.T) {
		writeFixture(t, path, urlsBase+strings.Replace(workloadTokenBlock, "mode: dual", "mode: \"off\"", 1))
		if _, err := config.LoadUrls(path); err != nil {
			t.Errorf("off with lists: %v", err)
		}
	})
}

// The prober's token file decodes.
func TestTheProberReadsATokenFile(t *testing.T) {
	const path = "testdata/prober-workload-token.yaml"
	writeFixture(t, path, `probes:
  address: ":7070"
interval: 10s
urls:
  address: https://urls:8443
redirect:
  address: https://redirect:8443
workloadToken:
  tokenFile: /var/run/workload-token/token
`)
	cfg, err := config.LoadProber(path)
	if err != nil || cfg.WorkloadToken.TokenFile != "/var/run/workload-token/token" {
		t.Errorf("%v, %+v", err, cfg.WorkloadToken)
	}
}
