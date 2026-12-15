package workloadtoken

import (
	"fmt"
	"net/http"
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

type tokenTransport struct {
	base http.RoundTripper
	file string
}

func (t tokenTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" {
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
