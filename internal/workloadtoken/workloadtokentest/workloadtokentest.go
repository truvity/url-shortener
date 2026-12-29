// Package workloadtokentest is a token issuer and its key endpoint, for tests
// of the code that uses workload tokens.
//
// An [Issuer] has a key of its own and mints tokens; [Keys] serves its public
// key as a JSON Web Key Set over TLS on the loopback, which is what the real
// verifier (atoom's socket/jwks, built by workloadtoken.NewVerifierWith) fetches.
// There is no verifier here: a test builds the production one.
package workloadtokentest

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"atoom.id/socket/jwks"
)

// DefaultKid is the `kid` an issuer's keys and tokens carry.
const DefaultKid = "k1"

// Issuer is a token issuer with a key of its own.
type Issuer struct {
	// URL is its `iss`.
	URL string
	// Alg is the algorithm it signs with: ES256, ES384 or RS256.
	Alg string
	// Kid is the key id of its key, in its tokens' headers and in its key set.
	Kid string

	priv crypto.Signer
}

// NewIssuer makes an issuer for url, signing with alg.
func NewIssuer(t testing.TB, url, alg string) *Issuer {
	t.Helper()
	var (
		key crypto.Signer
		err error
	)
	switch alg {
	case "ES256":
		key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case "ES384":
		key, err = ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	case "RS256":
		key, err = rsa.GenerateKey(rand.Reader, 2048)
	default:
		t.Fatalf("workloadtokentest: algorithm %q", alg)
	}
	if err != nil {
		t.Fatal(err)
	}
	return &Issuer{URL: url, Alg: alg, Kid: DefaultKid, priv: key}
}

// WithKid is the same issuer, with the same key, under another `kid`: the
// tokens it mints name a key the issuer's key set does not hold, as a token
// does after a key rotation the verifier has not seen.
func (i *Issuer) WithKid(kid string) *Issuer {
	c := *i
	c.Kid = kid
	return &c
}

// Claims are the claims of a token to mint. A zero field is left out of the
// token, so a test can build a token that lacks one.
type Claims struct {
	Issuer    string
	Subject   string
	Audience  []string
	IssuedAt  time.Time
	Expiry    time.Time
	NotBefore time.Time
	ID        string
	// Type is the `typ` header; empty leaves it out, as a ServiceAccount
	// token does.
	Type string
}

// Token signs claims. The caller sets every claim a test cares about; Token
// only encodes and signs.
func (i *Issuer) Token(t testing.TB, c Claims) string {
	t.Helper()
	body := map[string]any{}
	if c.Issuer != "" {
		body["iss"] = c.Issuer
	}
	if c.Subject != "" {
		body["sub"] = c.Subject
	}
	switch len(c.Audience) {
	case 0:
	case 1:
		body["aud"] = c.Audience[0]
	default:
		body["aud"] = c.Audience
	}
	if !c.IssuedAt.IsZero() {
		body["iat"] = c.IssuedAt.Unix()
	}
	if !c.Expiry.IsZero() {
		body["exp"] = c.Expiry.Unix()
	}
	if !c.NotBefore.IsZero() {
		body["nbf"] = c.NotBefore.Unix()
	}
	if c.ID != "" {
		body["jti"] = c.ID
	}
	return i.sign(t, i.Alg, c.Type, body)
}

// Forged signs claims with a key the verifier does not have.
func (i *Issuer) Forged(t testing.TB, c Claims) string {
	t.Helper()
	other := NewIssuer(t, i.URL, i.Alg)
	other.Kid = i.Kid
	return other.Token(t, c)
}

// SignedAs signs with this issuer's key but declares another algorithm in the
// header, for the refusal of an algorithm the issuer is not configured for.
func (i *Issuer) SignedAs(t testing.TB, alg string, c Claims) string {
	t.Helper()
	other := *i
	other.Alg = alg
	return other.Token(t, c)
}

func (i *Issuer) sign(t testing.TB, alg, typ string, body map[string]any) string {
	t.Helper()
	head := map[string]string{"alg": alg, "kid": i.Kid}
	if typ != "" {
		head["typ"] = typ
	}
	hb, _ := json.Marshal(head)
	pb, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	signing := b64(hb) + "." + b64(pb)
	var sig []byte
	switch k := i.priv.(type) {
	case *ecdsa.PrivateKey:
		h, _ := digest(alg, signing)
		r, s, err := ecdsa.Sign(rand.Reader, k, h)
		if err != nil {
			t.Fatal(err)
		}
		size := (k.Curve.Params().BitSize + 7) / 8
		sig = make([]byte, 2*size)
		r.FillBytes(sig[:size])
		s.FillBytes(sig[size:])
	case *rsa.PrivateKey:
		h, hash := digest(alg, signing)
		sig, err = rsa.SignPKCS1v15(rand.Reader, k, hash, h)
		if err != nil {
			t.Fatal(err)
		}
	}
	return signing + "." + b64(sig)
}

func digest(alg, signing string) ([]byte, crypto.Hash) {
	switch alg {
	case "ES384":
		d := sha512.Sum384([]byte(signing))
		return d[:], crypto.SHA384
	default:
		d := sha256.Sum256([]byte(signing))
		return d[:], crypto.SHA256
	}
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// KeySet is the issuer's public key as a JSON Web Key Set document.
func (i *Issuer) KeySet() []byte {
	var jwk map[string]string
	switch pub := i.priv.Public().(type) {
	case *rsa.PublicKey:
		jwk = map[string]string{"kty": "RSA", "n": b64(pub.N.Bytes()), "e": b64(big.NewInt(int64(pub.E)).Bytes())}
	case *ecdsa.PublicKey:
		raw, _ := pub.Bytes()
		n := (len(raw) - 1) / 2
		crv := "P-256"
		if pub.Curve == elliptic.P384() {
			crv = "P-384"
		}
		jwk = map[string]string{"kty": "EC", "crv": crv, "x": b64(raw[1 : 1+n]), "y": b64(raw[1+n:])}
	}
	jwk["kid"], jwk["use"], jwk["alg"] = i.Kid, "sig", i.Alg
	out, _ := json.Marshal(map[string]any{"keys": []map[string]string{jwk}})
	return out
}

// Keys is an issuer's key endpoint: a TLS server on the loopback that serves
// its key set at URL, with a certificate of its own.
type Keys struct {
	// URL is where the key set is: what an issuer's `jwksURL` names.
	URL string
	// CAFile is the PEM file of the certificate the server presents.
	CAFile string

	failing atomic.Bool
	hang    atomic.Pointer[chan struct{}]
	fetches atomic.Int32
}

// NewKeys serves the key set of issuer until the test ends.
func NewKeys(t testing.TB, issuer *Issuer) *Keys {
	t.Helper()
	k := &Keys{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/keys" {
			http.NotFound(w, r)
			return
		}
		k.fetches.Add(1)
		if release := k.hang.Load(); release != nil {
			select {
			case <-*release:
			case <-r.Context().Done():
			}
		}
		if k.failing.Load() {
			http.Error(w, "away", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(issuer.KeySet())
	}))
	t.Cleanup(srv.Close)
	k.URL = srv.URL + "/keys"
	k.CAFile = filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(k.CAFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return k
}

// Fail makes the endpoint answer 503, as an issuer that is away does, or serve
// again.
func (k *Keys) Fail(away bool) { k.failing.Store(away) }

// Hang makes the endpoint answer nothing until the test ends, as an issuer
// behind a dropping network does.
func (k *Keys) Hang(t testing.TB) {
	release := make(chan struct{})
	k.hang.Store(&release)
	// Cleanups run last first: the handlers are let go before the server
	// waits for them.
	t.Cleanup(func() { close(release) })
}

// Fetches counts the requests the endpoint has had, answered or not.
func (k *Keys) Fetches() int { return int(k.fetches.Load()) }

// Trust is the hook of workloadtoken.NewVerifierWith that lets the verifier
// reach this endpoint: it trusts the server's certificate and allows its
// loopback address, for every issuer, and nothing else about the options.
func (k *Keys) Trust(o *jwks.Options) {
	for n := range o.Issuers {
		o.Issuers[n].CAFile = k.CAFile
		o.Issuers[n].AllowPrivate = true
	}
}
