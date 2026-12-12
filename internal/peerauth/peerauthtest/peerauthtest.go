// Package peerauthtest is a small public-key infrastructure for tests that need
// a server which verifies client certificates, and clients that present a
// SPIFFE identity: the shape `tls.mode: strict` has in a cluster.
package peerauthtest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

// TrustDomain is the trust domain every identity here is issued in.
const TrustDomain = "example.test"

// Authority issues workload certificates.
type Authority struct {
	t    *testing.T
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pool *x509.CertPool
}

// New returns an authority with a fresh self-signed root.
func New(t *testing.T) *Authority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test root"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &Authority{t: t, cert: cert, key: key, pool: pool}
}

// Issue returns a leaf certificate carrying the given URI names (exactly one is
// a workload identity; none or two are for a test of the refusal).
func (a *Authority) Issue(uris ...string) tls.Certificate {
	a.t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		a.t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "workload"},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
	}
	for _, s := range uris {
		u, err := url.Parse(s)
		if err != nil {
			a.t.Fatal(err)
		}
		tmpl.URIs = append(tmpl.URIs, u)
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, a.cert, &key.PublicKey, a.key)
	if err != nil {
		a.t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// Identity is the certificate of account `serviceAccount` of `namespace`, in
// the authority's trust domain.
func (a *Authority) Identity(namespace, serviceAccount string) tls.Certificate {
	return a.Issue("spiffe://" + TrustDomain + "/ns/" + namespace + "/sa/" + serviceAccount)
}

// Server starts a TLS server for handler that REQUIRES a client certificate
// chaining to this authority, as the service's listener does. It is closed when
// the test ends.
func (a *Authority) Server(handler http.Handler) *httptest.Server {
	a.t.Helper()
	srv := httptest.NewUnstartedServer(handler)
	srv.EnableHTTP2 = true
	srv.TLS = &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{a.Identity("ns", "server")},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    a.pool,
	}
	srv.StartTLS()
	a.t.Cleanup(srv.Close)
	return srv
}

// Client returns an HTTP client that presents cert and trusts this authority.
func (a *Authority) Client(cert tls.Certificate) *http.Client {
	tr := &http.Transport{
		ForceAttemptHTTP2: true,
		TLSClientConfig: &tls.Config{
			MinVersion:   tls.VersionTLS13,
			Certificates: []tls.Certificate{cert},
			RootCAs:      a.pool,
			ServerName:   "localhost",
		},
	}
	a.t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr}
}
