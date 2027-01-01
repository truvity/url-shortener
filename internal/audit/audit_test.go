package audit_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/truvity/audit/emitter"
	"github.com/truvity/policy/transport"

	"github.com/truvity/url-shortener/internal/audit"
	"github.com/truvity/url-shortener/internal/audit/audittest"
	"github.com/truvity/url-shortener/internal/config"
	"github.com/truvity/url-shortener/internal/workloadtoken"
)

const key = "abcd1234"

func caller(c string) context.Context { return audit.WithCaller(context.Background(), c) }

// one is the only message the transport kept.
func one(t *testing.T, tr *audittest.Transport) audittest.Message {
	t.Helper()
	ms := tr.Messages(t)
	require.Len(t, ms, 1)
	return ms[0]
}

// The usage event of a meter: the meter, its amount, the customer and the product, and no organisation.
func requireUse(t *testing.T, m audittest.Message, meter string, amount float64) {
	t.Helper()
	require.Len(t, m.Usage, 1, "one usage event")
	ev := m.Usage[0]
	assert.Equal(t, meter, ev["type"])
	data, _ := ev["data"].(map[string]any)
	assert.EqualValues(t, amount, data["amount"])
	assert.Equal(t, audittest.Customer, data["customer_id"])
	assert.Equal(t, audit.Product, data["product_id"])
	assert.NotContains(t, data, "organization_id", "url-shortener knows no organisation")
}

func TestACreatedLinkIsMetered(t *testing.T) {
	tr := &audittest.Transport{}
	require.NoError(t, audittest.New(t, tr, "urls").LinkCreated(caller("web"), key))
	m := one(t, tr)
	assert.Equal(t, audit.ActionLinkCreate, m.Action())
	assert.Equal(t, 1, m.Status())
	assert.Equal(t, "web", m.Object()["caller"])
	requireUse(t, m, audit.MeterLinksCreated, 1)
}

func TestAReuseCarriesNoUsage(t *testing.T) {
	tr := &audittest.Transport{}
	require.NoError(t, audittest.New(t, tr, "urls").LinkReused(caller("web"), key))
	m := one(t, tr)
	assert.Equal(t, audit.ActionLinkCreate, m.Action())
	assert.Equal(t, 1, m.Status())
	assert.Equal(t, true, m.Object()["reused"])
	assert.Empty(t, m.Usage)
}

func TestARefusedCreateCarriesNoUsage(t *testing.T) {
	tr := &audittest.Transport{}
	audittest.New(t, tr, "urls").LinkCreateRefused(caller("web"), "", connect.NewError(connect.CodeInvalidArgument, errors.New("x")))
	m := one(t, tr)
	assert.Equal(t, 2, m.Status())
	assert.Equal(t, "invalid_argument", m.Record["status_code"])
	assert.Equal(t, "unknown", m.Record["entity"].(map[string]any)["uid"], "a key that is not one is never recorded")
	assert.Empty(t, m.Usage)
}

func TestTheProberIsRecordedAndNeverMetered(t *testing.T) {
	tr := &audittest.Transport{}
	urls := audittest.New(t, tr, "urls")
	redirect := audittest.New(t, tr, "redirect")
	require.NoError(t, urls.LinkCreated(caller(audit.CallerProber), key))
	require.NoError(t, redirect.Redirected(caller(audit.CallerProber), key))
	ms := tr.Messages(t)
	require.Len(t, ms, 2)
	assert.Equal(t, audit.CallerProber, ms[0].Object()["caller"])
	assert.Empty(t, ms[0].Usage)
	assert.Equal(t, audit.CallerProber, ms[1].Record["src_endpoint"].(map[string]any)["name"])
	assert.Empty(t, ms[1].Usage)
}

func TestARedirectIsMeteredAndA404IsNot(t *testing.T) {
	tr := &audittest.Transport{}
	a := audittest.New(t, tr, "redirect")
	require.NoError(t, a.Redirected(context.Background(), key))
	a.RedirectNotFound(context.Background(), key)
	ms := tr.Messages(t)
	require.Len(t, ms, 2)
	assert.Equal(t, audit.ActionLinkRedirect, ms[0].Action())
	assert.Equal(t, audit.CallerUnknown, ms[0].Record["src_endpoint"].(map[string]any)["name"])
	assert.Equal(t, key, ms[0].Object()["key"])
	requireUse(t, ms[0], audit.MeterRedirectsServed, 1)
	assert.Equal(t, 2, ms[1].Status())
	assert.Equal(t, "not_found", ms[1].Record["status_code"])
	assert.Empty(t, ms[1].Usage)
}

// A 404 for text that is not a key records no key: a record never carries what a request typed.
func TestA404OfTextThatIsNoKeyRecordsNoKey(t *testing.T) {
	tr := &audittest.Transport{}
	audittest.New(t, tr, "redirect").RedirectNotFound(context.Background(), "someone@example.com")
	m := one(t, tr)
	assert.NotContains(t, m.Record, "unmapped")
}

func TestAnEmitFailureFailsTheMeteredOperations(t *testing.T) {
	tr := &audittest.Transport{Fail: audittest.ErrDown}
	urls := audittest.New(t, tr, "urls")
	redirect := audittest.New(t, tr, "redirect")
	for name, err := range map[string]error{
		"create":   urls.LinkCreated(context.Background(), key),
		"reuse":    urls.LinkReused(context.Background(), key),
		"redirect": redirect.Redirected(context.Background(), key),
		"sample":   urls.Sampled(context.Background(), 3),
	} {
		assert.ErrorIs(t, err, audit.ErrUnavailable, name)
	}
	// Best effort: nothing to fail, and nothing returned.
	redirect.RedirectNotFound(context.Background(), key)
	urls.LinkEdited(context.Background(), audit.ActionLinkDelete, key, nil)
}

func TestTheSampleIsAGaugeOfTheLinksStored(t *testing.T) {
	tr := &audittest.Transport{}
	require.NoError(t, audittest.New(t, tr, "urls").Sampled(context.Background(), 42))
	m := one(t, tr)
	assert.Equal(t, audit.ActionUsageSample, m.Action())
	assert.EqualValues(t, 42, m.Object()["links"])
	requireUse(t, m, audit.MeterLinksStored, 42)
}

func TestEditsAreRecordedWithoutUsage(t *testing.T) {
	tr := &audittest.Transport{}
	a := audittest.New(t, tr, "urls")
	a.LinkEdited(caller("web"), audit.ActionLinkUpdate, key, nil)
	a.LinkEdited(caller("web"), audit.ActionLinkDelete, key, connect.NewError(connect.CodeNotFound, errors.New("x")))
	a.LinkEdited(caller("web"), audit.ActionLinkRestore, key, nil)
	ms := tr.Messages(t)
	require.Len(t, ms, 3)
	for i, want := range []string{audit.ActionLinkUpdate, audit.ActionLinkDelete, audit.ActionLinkRestore} {
		assert.Equal(t, want, ms[i].Action())
		assert.Empty(t, ms[i].Usage)
	}
	assert.Equal(t, 2, ms[1].Status())
	assert.Equal(t, "not_found", ms[1].Record["status_code"])
}

// Audit off is a nil Auditor: nothing is sent and nothing fails.
func TestANilAuditorDoesNothing(t *testing.T) {
	var a *audit.Auditor
	require.NoError(t, a.LinkCreated(context.Background(), key))
	require.NoError(t, a.LinkReused(context.Background(), key))
	require.NoError(t, a.Redirected(context.Background(), key))
	require.NoError(t, a.Sampled(context.Background(), 1))
	a.LinkCreateRefused(context.Background(), key, errors.New("x"))
	a.RedirectNotFound(context.Background(), key)
	a.LinkEdited(context.Background(), audit.ActionLinkUpdate, key, nil)
}

func TestAnAuditorNeedsItsCustomer(t *testing.T) {
	_, err := audit.New(audit.Options{Transport: &audittest.Transport{}, Release: "1.0.0", Scope: "s", Component: "urls"})
	require.Error(t, err)
}

func TestTheReleaseOfABinary(t *testing.T) {
	assert.Equal(t, "1.58.0", audit.Release("v1.58.0"))
	assert.Equal(t, "1.57.1-0.20261130143333-7e8dabf55691", audit.Release("v1.57.1-0.20261130143333-7e8dabf55691"))
	assert.Equal(t, "0.0.0-dev", audit.Release("dev"))
	assert.Equal(t, "0.0.0-dev", audit.Release(""))
}

func peer(uri string) *tls.ConnectionState {
	u, err := url.Parse(uri)
	if err != nil {
		panic(err)
	}
	return &tls.ConnectionState{PeerCertificates: []*x509.Certificate{{URIs: []*url.URL{u}}}}
}

func TestTheCallerIsWhatTheTransportNamed(t *testing.T) {
	prober := &transport.Peer{Namespace: "ns", ServiceAccount: "example-prober"}
	for name, tc := range map[string]struct {
		state  *tls.ConnectionState
		prober *transport.Peer
		want   string
	}{
		"cleartext":                      {nil, prober, audit.CallerUnknown},
		"the prober's account":           {peer("spiffe://example.internal/ns/ns/sa/example-prober"), prober, audit.CallerProber},
		"the prober's name elsewhere":    {peer("spiffe://example.internal/ns/other/sa/example-prober"), prober, "example-prober"},
		"another account":                {peer("spiffe://example.internal/ns/ns/sa/example-web"), prober, "example-web"},
		"no prober configured":           {peer("spiffe://example.internal/ns/ns/sa/example-prober"), nil, "example-prober"},
		"an account named prober":        {peer("spiffe://example.internal/ns/ns/sa/prober"), prober, audit.CallerUnknown},
		"not an identity":                {peer("https://example.com/x"), prober, audit.CallerUnknown},
		"a certificate with no identity": {&tls.ConnectionState{PeerCertificates: []*x509.Certificate{{}}}, prober, audit.CallerUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, audit.CallerOf(tc.state, tc.prober))
		})
	}
}

// Without TLS the caller is the one the workload token's guard verified, by the rules a certificate's name has. The prober is its
// issuer AND its subject: the same account name of another cluster is another caller, and is metered.
func TestWithoutTLSTheCallerIsWhatTheTokenNamed(t *testing.T) {
	const issuer = "https://issuer.example.com"
	prober := audit.Prober{
		Peer:   &transport.Peer{Namespace: "ns", ServiceAccount: "example-prober"},
		Caller: &config.WorkloadTokenCaller{Issuer: issuer, Subject: "system:serviceaccount:ns:example-prober"},
	}
	verified := func(iss, sub string) context.Context {
		return workloadtoken.WithCaller(context.Background(), workloadtoken.Caller{Issuer: iss, Subject: sub})
	}
	for name, tc := range map[string]struct {
		ctx    context.Context
		prober audit.Prober
		want   string
	}{
		"nobody verified":                 {context.Background(), prober, audit.CallerUnknown},
		"the prober's account":            {verified(issuer, "system:serviceaccount:ns:example-prober"), prober, audit.CallerProber},
		"the prober's name, other issuer": {verified("https://other.example.com", "system:serviceaccount:ns:example-prober"), prober, "example-prober"},
		"the prober's name elsewhere":     {verified(issuer, "system:serviceaccount:other:example-prober"), prober, "example-prober"},
		"another account":                 {verified(issuer, "system:serviceaccount:ns:example-web"), prober, "example-web"},
		"no prober configured":            {verified(issuer, "system:serviceaccount:ns:example-prober"), audit.Prober{}, "example-prober"},
		"only the certificate's name":     {verified(issuer, "system:serviceaccount:ns:example-prober"), audit.Prober{Peer: prober.Peer}, "example-prober"},
		"an account named prober":         {verified(issuer, "system:serviceaccount:ns:prober"), prober, audit.CallerUnknown},
		"not an account":                  {verified(issuer, "alice"), prober, audit.CallerUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, tc.prober.Of(tc.ctx, nil))
		})
	}

	// Over TLS nothing changed: the certificate names the caller, a token does not.
	state := peer("spiffe://example.internal/ns/ns/sa/example-web")
	assert.Equal(t, "example-web", prober.Of(verified(issuer, "system:serviceaccount:ns:example-prober"), state))
	assert.Equal(t, audit.CallerUnknown, prober.Of(verified(issuer, "system:serviceaccount:ns:example-prober"), &tls.ConnectionState{}))
}

// The committed documents are what the table makes: `just check-catalogue` holds the same rule in CI's drift job.
func TestTheCommittedDocumentsAreTheTables(t *testing.T) {
	for file, make := range map[string]func() ([]byte, error){
		audit.CatalogueFile: func() ([]byte, error) { return audit.Catalogue(audit.CatalogueRelease) },
		audit.MeterFile:     audit.Meters,
	} {
		want, err := make()
		require.NoError(t, err)
		got, err := os.ReadFile(filepath.Join("..", "..", file))
		require.NoError(t, err)
		assert.Equal(t, string(want), string(got), "%s is not what the table makes: run `just catalogue`", file)
	}
}

func TestACatalogueNeedsASemanticVersion(t *testing.T) {
	_, err := audit.Catalogue("v1.0.0")
	require.Error(t, err)
}

// The catalogue alone is enough for a writer: a table rebuilt from its schemas validates a record of every action, and every
// metered action names its meters, each declared by the Meter document.
func TestTheCatalogueAloneHoldsEveryRecord(t *testing.T) {
	b, err := audit.Catalogue("1.0.0")
	require.NoError(t, err)
	var doc map[string]struct {
		Release string   `json:"release"`
		Actions []string `json:"actions"`
		Schemas []struct {
			Name string `json:"name"`
			JSON string `json:"json"`
		} `json:"schemas"`
		Policy       int `json:"policy"`
		ActionMeters []struct {
			Action string   `json:"action"`
			Meters []string `json:"meters"`
		} `json:"action_meters"`
	}
	require.NoError(t, json.Unmarshal(b, &doc))
	c := doc[audit.CatalogueItem]
	files := map[string]string{}
	for _, s := range c.Schemas {
		files[s.Name] = s.JSON
	}
	require.NoError(t, emitter.CheckPolicy(files))
	assert.Len(t, files, len(c.Actions)+1, "one schema for each action, and the definitions")

	mb, err := audit.Meters()
	require.NoError(t, err)
	var meters map[string]map[string]any
	require.NoError(t, json.Unmarshal(mb, &meters))
	assert.Len(t, meters, 3)
	assert.Equal(t, "max", meters[audit.MeterLinksStored]["combine"])
	metered := map[string][]string{}
	for _, am := range c.ActionMeters {
		metered[am.Action] = am.Meters
		for _, m := range am.Meters {
			assert.Contains(t, meters, m)
		}
	}
	assert.Equal(t, map[string][]string{
		audit.ActionLinkCreate:   {audit.MeterLinksCreated},
		audit.ActionLinkRedirect: {audit.MeterRedirectsServed},
		audit.ActionUsageSample:  {audit.MeterLinksStored},
	}, metered)

	// Every action's record validates against the catalogue's own schemas.
	tr := &audittest.Transport{}
	urls := audittest.New(t, tr, "urls")
	redirect := audittest.New(t, tr, "redirect")
	require.NoError(t, urls.LinkCreated(caller("web"), key))
	require.NoError(t, redirect.Redirected(context.Background(), key))
	urls.LinkEdited(caller("web"), audit.ActionLinkUpdate, key, nil)
	urls.LinkEdited(caller("web"), audit.ActionLinkDelete, key, nil)
	urls.LinkEdited(caller("web"), audit.ActionLinkRestore, key, nil)
	require.NoError(t, urls.Sampled(context.Background(), 1))
	schemas, err := emitter.ParseSchemas(files)
	require.NoError(t, err)
	seen := map[string]bool{}
	for _, m := range tr.Messages(t) {
		require.NoError(t, schemas.Validate(m.Action()+".schema.json", m.Raw), m.Action())
		seen[m.Action()] = true
	}
	assert.Len(t, seen, len(c.Actions), "a record of every action")
}

// Audit off is always ready, and a disabled block opens no connection.
func TestAuditOffIsReadyAndOpensNothing(t *testing.T) {
	var off *audit.Auditor
	require.NoError(t, off.Ready())
	a, stop, err := audit.Open(config.Audit{}, "redirect", "v1.0.0", nil, nil)
	require.NoError(t, err)
	defer stop()
	assert.Nil(t, a)
	require.NoError(t, a.Ready())
}

// An enabled block without its customer or scope, or with a customer of the wrong form, is refused before anything is
// dialled.
func TestAnEnabledBlockNeedsItsParts(t *testing.T) {
	base := config.Audit{Enabled: true, NATS: config.NATS{URL: "nats://127.0.0.1:1"}, Stream: "s", Subject: "a.b",
		Customer: "internal", Scope: "devel"}
	for name, mutate := range map[string]func(*config.Audit){
		"no customer": func(c *config.Audit) { c.Customer = "" },
		"no scope":    func(c *config.Audit) { c.Scope = "" },
		"no stream":   func(c *config.Audit) { c.Stream = "" },
		"bad customer": func(c *config.Audit) {
			c.Customer = "a/b"
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := base
			mutate(&c)
			_, _, err := audit.Open(c, "urls", "v1.0.0", nil, nil)
			require.Error(t, err)
		})
	}
}
