package workloadtoken

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// Transport sends the workload token in tokenFile as the Workload-Token header
// of every request to an https URL.
//
// The file is read afresh for every request, because a projected
// ServiceAccount token rotates well inside its lifetime and a process that
// read it once would send an expired one. A request to anything but https goes
// without: a bearer credential does not travel in cleartext. An unreadable or
// empty file fails the request, loudly, rather than sending it without a token
// to a listener that will refuse it for the wrong stated reason.
//
// base may be nil, meaning http.DefaultTransport. The request given is never
// modified; a clone carries the header.
func Transport(base http.RoundTripper, tokenFile string) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return tokenTransport{base: base, file: tokenFile}
}

// PlainTransport is Transport for a release without certificates: the token
// also goes to the ONE http origin (scheme, host and port) of address, the peer
// listener that admits by it. A request to any other http origin, one a
// redirect named included, still goes without.
//
// base may be nil, and then it is a transport of its own that reads no proxy
// from the environment: http.DefaultTransport would hand a cleartext request,
// token and all, to whatever HTTP_PROXY names.
func PlainTransport(base http.RoundTripper, tokenFile, address string) (http.RoundTripper, error) {
	u, err := url.Parse(address)
	if err != nil {
		return nil, fmt.Errorf("the address a workload token goes to: %w", err)
	}
	if u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("the address a workload token goes to is not an http or https URL")
	}
	if base == nil {
		base = &http.Transport{}
	}
	return tokenTransport{base: base, file: tokenFile, plain: originOf(u)}, nil
}

type tokenTransport struct {
	base http.RoundTripper
	file string
	// plain is the origin a token may go to over http; the zero value is none.
	plain origin
}

type origin struct{ scheme, host, port string }

func originOf(u *url.URL) origin {
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	return origin{scheme: u.Scheme, host: strings.ToLower(u.Hostname()), port: port}
}

func (t tokenTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" && (t.plain == origin{} || originOf(r.URL) != t.plain) {
		return t.base.RoundTrip(r)
	}
	b, err := os.ReadFile(t.file)
	if err != nil {
		return nil, fmt.Errorf("read the workload token: %w", err)
	}
	token := strings.TrimSpace(string(b))
	if token == "" {
		return nil, fmt.Errorf("the workload token file %s is empty", t.file)
	}
	r = r.Clone(r.Context())
	r.Header.Set(Header, token)
	return t.base.RoundTrip(r)
}
