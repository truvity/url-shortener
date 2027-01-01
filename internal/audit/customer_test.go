package audit_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/truvity/url-shortener/internal/audit"
	"github.com/truvity/url-shortener/internal/audit/audittest"
	"github.com/truvity/url-shortener/internal/config"
)

func newWithCustomer(customer string) error {
	_, err := audit.New(audit.Options{Transport: &audittest.Transport{}, Release: "1.0.0", Scope: "s", Component: "urls",
		Customer: customer})
	return err
}

// Every accepted and refused customer_id of truvity/audit's vectors.
func TestTheFormOfTheCustomer(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "customer-id.json"))
	require.NoError(t, err)
	var vectors struct {
		CustomerID struct {
			Accept []string `json:"accept"`
			Refuse []string `json:"refuse"`
		} `json:"customer_id"`
	}
	require.NoError(t, json.Unmarshal(raw, &vectors))
	require.NotEmpty(t, vectors.CustomerID.Accept)
	require.NotEmpty(t, vectors.CustomerID.Refuse)
	for _, v := range vectors.CustomerID.Accept {
		assert.NoError(t, newWithCustomer(v), "%q", v)
	}
	for _, v := range vectors.CustomerID.Refuse {
		assert.Error(t, newWithCustomer(v), "%q", v)
	}
}

// A refused customer may be somebody's address: neither New nor Open repeats it.
func TestARefusedCustomerIsNotInTheError(t *testing.T) {
	const address = "somebody@example.com"
	err := newWithCustomer(address)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "somebody")

	_, _, err = audit.Open(config.Audit{Enabled: true, NATS: config.NATS{URL: "nats://127.0.0.1:1"}, Stream: "s",
		Subject: "a.b", Customer: address, Scope: "devel"}, "urls", "v1.0.0", nil, nil)
	require.ErrorContains(t, err, "audit.customer")
	assert.NotContains(t, err.Error(), "somebody")
}
