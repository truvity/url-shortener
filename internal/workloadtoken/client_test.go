package workloadtoken_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/truvity/url-shortener/internal/workloadtoken"
)

func echoHeader(seen *string) http.Handler {
	return http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { *seen = r.Header.Get(workloadtoken.Header) })
}

// The prober's transport reads the file for EVERY request, so a rotated
// projected token is the one that is sent.
func TestTheTokenIsReadFreshPerRequest(t *testing.T) {
	var seen string
	srv := httptest.NewTLSServer(echoHeader(&seen))
	t.Cleanup(srv.Close)
	file := filepath.Join(t.TempDir(), "token")
	client := &http.Client{Transport: workloadtoken.Transport(srv.Client().Transport, file)}

	for _, tok := range []string{"first", "second"} {
		if err := os.WriteFile(file, []byte(tok+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		resp, err := client.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if seen != tok {
			t.Errorf("the listener saw %q, want %q", seen, tok)
		}
	}
}

// A bearer credential does not travel in cleartext.
func TestNoTokenGoesOverCleartext(t *testing.T) {
	var seen string
	srv := httptest.NewServer(echoHeader(&seen))
	t.Cleanup(srv.Close)
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Transport: workloadtoken.Transport(nil, file)}).Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if seen != "" {
		t.Errorf("a token was sent over http: %q", seen)
	}
}

// A missing or empty file fails the request instead of sending none.
func TestAnUnreadableTokenFailsTheRequest(t *testing.T) {
	srv := httptest.NewTLSServer(echoHeader(new(string)))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	client := &http.Client{Transport: workloadtoken.Transport(srv.Client().Transport, filepath.Join(dir, "missing"))}
	if resp, err := client.Get(srv.URL); err == nil {
		_ = resp.Body.Close()
		t.Error("a request went out with no token file")
	}
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	client = &http.Client{Transport: workloadtoken.Transport(srv.Client().Transport, empty)}
	if resp, err := client.Get(srv.URL); err == nil {
		_ = resp.Body.Close()
		t.Error("a request went out with an empty token file")
	}
}
