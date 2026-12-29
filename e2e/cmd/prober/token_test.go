package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/truvity/url-shortener/internal/config"
	"github.com/truvity/url-shortener/internal/workloadtoken"
)

// Over http the token goes only where `plainHTTP` says it may, and only to the
// address the client is for.
func TestTheTokenGoesOverHTTPOnlyWhenTold(t *testing.T) {
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	var seen string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { seen = r.Header.Get(workloadtoken.Header) }))
	t.Cleanup(srv.Close)

	for name, tc := range map[string]struct {
		cfg     config.ProberWorkloadToken
		address string
		want    string
	}{
		"no token":              {config.ProberWorkloadToken{}, srv.URL, ""},
		"a token, not told":     {config.ProberWorkloadToken{TokenFile: file}, srv.URL, ""},
		"told":                  {config.ProberWorkloadToken{TokenFile: file, PlainHTTP: true}, srv.URL, "tok"},
		"told, another address": {config.ProberWorkloadToken{TokenFile: file, PlainHTTP: true}, "http://urls.example.com:8444", ""},
	} {
		t.Run(name, func(t *testing.T) {
			client := &http.Client{}
			if err := sendToken(client, tc.cfg, tc.address); err != nil {
				t.Fatal(err)
			}
			seen = "unset"
			resp, err := client.Get(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if seen != tc.want {
				t.Errorf("the listener saw %q, want %q", seen, tc.want)
			}
		})
	}

	if err := sendToken(&http.Client{}, config.ProberWorkloadToken{TokenFile: file, PlainHTTP: true}, "urls:8444"); err == nil {
		t.Error("an address that is not a URL was accepted")
	}
}
