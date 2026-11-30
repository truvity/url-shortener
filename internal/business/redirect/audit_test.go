package redirect_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humafiber"
	"github.com/gofiber/fiber/v3"
	"github.com/neilotoole/slogt/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/truvity/url-shortener/internal/audit"
	"github.com/truvity/url-shortener/internal/audit/audittest"
	"github.com/truvity/url-shortener/internal/business/redirect"
)

const target = "https://example.com/target"

func audited(t *testing.T, tr *audittest.Transport) (*redirect.Manager, *capturingPublisher) {
	t.Helper()
	publisher := &capturingPublisher{}
	m := redirect.NewManager(slogt.New(t), stubResolver{urls: map[string]string{"abcd1234": target}}, publisher).
		WithAudit(audittest.New(t, tr, "redirect"))
	return m, publisher
}

// A 302 is recorded and metered before it is answered.
func TestARedirectIsRecordedAndMetered(t *testing.T) {
	tr := &audittest.Transport{}
	m, _ := audited(t, tr)
	got, err := m.RedirectWithInfo(context.Background(), "abcd1234", redirect.RequestInfo{})
	require.NoError(t, err)
	assert.Equal(t, target, got)
	ms := tr.Messages(t)
	require.Len(t, ms, 1)
	assert.Equal(t, audit.ActionLinkRedirect, ms[0].Action())
	require.Len(t, ms[0].Usage, 1)
	assert.Equal(t, audit.MeterRedirectsServed, ms[0].Usage[0]["type"])
}

// A 404 is a failure, and carries no usage.
func TestA404CarriesNoUsage(t *testing.T) {
	tr := &audittest.Transport{}
	m, _ := audited(t, tr)
	_, err := m.RedirectWithInfo(context.Background(), "zzzz9999", redirect.RequestInfo{})
	require.Error(t, err)
	ms := tr.Messages(t)
	require.Len(t, ms, 1)
	assert.Equal(t, 2, ms[0].Status())
	assert.Empty(t, ms[0].Usage)
}

// The prober's redirect is recorded with its caller, and not metered.
func TestTheProbersRedirectIsNotMetered(t *testing.T) {
	tr := &audittest.Transport{}
	m, _ := audited(t, tr)
	_, err := m.RedirectWithInfo(audit.WithCaller(context.Background(), audit.CallerProber), "abcd1234", redirect.RequestInfo{})
	require.NoError(t, err)
	ms := tr.Messages(t)
	require.Len(t, ms, 1)
	assert.Empty(t, ms[0].Usage)
}

// A redirect whose record is not made durable is not served: no event is published, and the route answers 503.
func TestAnEmitFailureIs503(t *testing.T) {
	tr := &audittest.Transport{Fail: audittest.ErrDown}
	m, publisher := audited(t, tr)
	_, err := m.RedirectWithInfo(context.Background(), "abcd1234", redirect.RequestInfo{})
	require.ErrorIs(t, err, audit.ErrUnavailable)
	assert.Empty(t, publisher.published, "a redirect that was not served is not counted as a click")

	app := fiber.New()
	api := humafiber.New(app, huma.DefaultConfig("test", "1.0.0"))
	redirect.RegisterRedirectRoute(context.Background(), slogt.New(t), api, m)
	res, err := app.Test(httptest.NewRequest(http.MethodGet, "/r/abcd1234", http.NoBody))
	require.NoError(t, err)
	assert.Equal(t, http.StatusServiceUnavailable, res.StatusCode)

	res, err = app.Test(httptest.NewRequest(http.MethodGet, "/r/zzzz9999", http.NoBody))
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, res.StatusCode, "a 404's record is best effort: the answer does not change")
}

// Audit off: the manager redirects as it always did.
func TestAuditOffChangesNothing(t *testing.T) {
	m := redirect.NewManager(slogt.New(t), stubResolver{urls: map[string]string{"abcd1234": target}}, &capturingPublisher{}).
		WithAudit(nil)
	got, err := m.RedirectWithInfo(context.Background(), "abcd1234", redirect.RequestInfo{})
	require.NoError(t, err)
	assert.Equal(t, target, got)
}
