// Package workloadtokentest is the STAND-IN verifier and a token issuer, for
// tests of the code that uses workload tokens.
//
// It is not what a release runs: nothing outside tests imports it, and
// workloadtoken.NewVerifier does not return it. It checks a token the way the
// production verifier is specified to (algorithm, signature against a static
// key set, one audience, time bounds, lifetime cap) with the standard
// library alone, for ES256, ES384 and RS256.
//
// TODO(atoom v0.18.0): delete the verifier half when atoom's socket/jwks is
// wired in; keep the issuer half (Issuer.Token) to mint tokens for its tests.
package workloadtokentest

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/truvity/url-shortener/internal/config"
	"github.com/truvity/url-shortener/internal/workloadtoken"
)

// Skew is the clock skew the stand-in tolerates: jwks.DefaultSkew.
const Skew = 60 * time.Second

// Issuer is a token issuer with a key of its own.
type Issuer struct {
	// URL is its `iss`.
	URL string
	// Alg is the algorithm it signs with: ES256, ES384 or RS256.
	Alg string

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
	return &Issuer{URL: url, Alg: alg, priv: key}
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
	return other.Token(t, c)
}

// SignedAs signs with this issuer's key but declares another algorithm in the
// header, for the refusal of an algorithm the issuer is not configured for.
func (i *Issuer) SignedAs(t testing.TB, alg string, c Claims) string {
	t.Helper()
	other := &Issuer{URL: i.URL, Alg: alg, priv: i.priv}
	return other.Token(t, c)
}

func (i *Issuer) sign(t testing.TB, alg, typ string, body map[string]any) string {
	t.Helper()
	head := map[string]string{"alg": alg, "kid": "k1"}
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

// Verifier is the stand-in. It trusts the issuers it was built with, by their
// public keys, and checks what the production verifier is specified to.
type Verifier struct {
	issuers map[string]trusted
	aud     string
	now     func() time.Time
	// Unavailable, when set, makes every Verify (and Prefetch) fail as an
	// unreachable issuer would.
	Unavailable atomic.Bool
	// Prefetched counts the calls of Prefetch.
	Prefetched atomic.Int32
}

type trusted struct {
	cfg config.WorkloadTokenIssuer
	pub crypto.PublicKey
}

// NewVerifier trusts the configured issuers, whose keys are given by their
// *Issuer. now may be nil.
func NewVerifier(cfg config.WorkloadToken, keys []*Issuer, now func() time.Time) *Verifier {
	if now == nil {
		now = time.Now
	}
	v := &Verifier{issuers: map[string]trusted{}, aud: cfg.Audience, now: now}
	for _, ic := range cfg.Issuers {
		for _, k := range keys {
			if k.URL == ic.Issuer {
				v.issuers[ic.Issuer] = trusted{cfg: ic, pub: k.priv.Public()}
			}
		}
	}
	return v
}

// Prefetch implements workloadtoken.Prefetcher.
func (v *Verifier) Prefetch(context.Context) error {
	v.Prefetched.Add(1)
	if v.Unavailable.Load() {
		return workloadtoken.ErrKeys
	}
	return nil
}

type rawClaims struct {
	Iss string          `json:"iss"`
	Sub string          `json:"sub"`
	Aud json.RawMessage `json:"aud"`
	Iat *json.Number    `json:"iat"`
	Exp *json.Number    `json:"exp"`
	Nbf *json.Number    `json:"nbf"`
	Jti string          `json:"jti"`
}

// VerifyRequest implements workloadtoken.Verifier: the token is the bare value
// of the header, or "Bearer <token>".
func (v *Verifier) VerifyRequest(r *http.Request, header string) (workloadtoken.Result, error) {
	raw := strings.TrimSpace(r.Header.Get(header))
	if rest, ok := strings.CutPrefix(raw, "Bearer "); ok {
		raw = strings.TrimSpace(rest)
	}
	if raw == "" {
		return workloadtoken.Result{}, workloadtoken.ErrNoToken
	}
	return v.verify(raw)
}

func (v *Verifier) verify(raw string) (workloadtoken.Result, error) {
	none := workloadtoken.Result{}
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return none, workloadtoken.ErrMalformed
	}
	var header struct {
		Alg string  `json:"alg"`
		Kid string  `json:"kid"`
		Typ *string `json:"typ"`
	}
	var c rawClaims
	if err := decode(parts[0], &header); err != nil || decode(parts[1], &c) != nil || header.Kid == "" {
		return none, workloadtoken.ErrMalformed
	}
	iss, ok := v.issuers[c.Iss]
	if !ok {
		return none, workloadtoken.ErrIssuer
	}
	typ := config.TypeAbsent
	if header.Typ != nil {
		typ = *header.Typ
	}
	if !slices.Contains(iss.cfg.TypeList(), typ) {
		return none, workloadtoken.ErrType
	}
	if v.Unavailable.Load() {
		return none, workloadtoken.ErrKeys
	}
	allowed := false
	for _, a := range iss.cfg.AlgorithmList() {
		allowed = allowed || a == header.Alg
	}
	if !allowed {
		return none, workloadtoken.ErrAlgorithm
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || !verifySig(iss.pub, header.Alg, parts[0]+"."+parts[1], sig) {
		return none, workloadtoken.ErrSignature
	}
	aud, ok := single(c.Aud)
	if !ok || aud != v.aud {
		return none, workloadtoken.ErrAudience
	}
	if c.Sub == "" || c.Exp == nil || c.Iat == nil {
		return none, workloadtoken.ErrClaims
	}
	iat, errI := unix(c.Iat)
	exp, errE := unix(c.Exp)
	if errI != nil || errE != nil {
		return none, workloadtoken.ErrClaims
	}
	now := v.now()
	if !now.Before(exp.Add(Skew)) {
		return none, workloadtoken.ErrExpired
	}
	if c.Nbf != nil {
		if nbf, err := unix(c.Nbf); err != nil || now.Add(Skew).Before(nbf) {
			return none, workloadtoken.ErrNotYetValid
		}
	}
	if now.Add(Skew).Before(iat) {
		return none, workloadtoken.ErrNotYetValid
	}
	if exp.Sub(iat) > time.Duration(iss.cfg.Lifetime())*time.Second {
		return none, workloadtoken.ErrLifetime
	}
	return workloadtoken.Result{Issuer: c.Iss, Claims: workloadtoken.Claims{
		Issuer: c.Iss, Subject: c.Sub, Audience: []string{aud}, ID: c.Jti, IssuedAt: iat, ExpiresAt: exp}}, nil
}

func decode(s string, into any) error {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, into)
}

// single is the audience when the claim names exactly one.
func single(raw json.RawMessage) (string, bool) {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return one, one != ""
	}
	var many []string
	if json.Unmarshal(raw, &many) == nil && len(many) == 1 {
		return many[0], many[0] != ""
	}
	return "", false
}

func unix(n *json.Number) (time.Time, error) {
	i, err := n.Int64()
	if err != nil {
		return time.Time{}, errors.New("not an integer")
	}
	return time.Unix(i, 0), nil
}

func verifySig(pub crypto.PublicKey, alg, signing string, sig []byte) bool {
	h, hash := digest(alg, signing)
	switch k := pub.(type) {
	case *ecdsa.PublicKey:
		if (alg == "ES256" && k.Curve != elliptic.P256()) || (alg == "ES384" && k.Curve != elliptic.P384()) {
			return false
		}
		size := (k.Curve.Params().BitSize + 7) / 8
		if len(sig) != 2*size {
			return false
		}
		return ecdsa.Verify(k, h, new(big.Int).SetBytes(sig[:size]), new(big.Int).SetBytes(sig[size:]))
	case *rsa.PublicKey:
		return alg == "RS256" && rsa.VerifyPKCS1v15(k, hash, h, sig) == nil
	}
	return false
}
