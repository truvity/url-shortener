package runtime_test

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/truvity/cnpg/v2/clients/go/pgclient"

	"github.com/truvity/url-shortener/internal/runtime"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func verifyFull() map[string]string {
	return map[string]string{
		"PGHOST":                    "pg-rw.shop.svc.cluster.example",
		"PGDATABASE":                "url_shortener",
		"PGUSER":                    "url_shortener_app",
		"PGSSLROOTCERT":             "/etc/url-shortener-pg-ca/ca-certificates.crt",
		"CNPG_CLIENT_PASSWORD_FILE": "/etc/url-shortener-pg-password/password",
	}
}

// The environment the chart renders is enough, and carries the TLS
// settings through to the client as parts: the root file, the host the
// certificate must name, and the password FILE (re-read for every new
// connection, so a rotated Secret reaches a running pod).
func TestDatabaseConfigFromTheChartsEnvironment(t *testing.T) {
	cfg, err := runtime.DatabaseConfig(env(verifyFull()))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "pg-rw.shop.svc.cluster.example" || cfg.User != "url_shortener_app" || cfg.Database != "url_shortener" {
		t.Errorf("the connection parts did not arrive: %v", cfg)
	}
	if cfg.SSLRootCert != "/etc/url-shortener-pg-ca/ca-certificates.crt" {
		t.Errorf("the root file did not arrive: %q", cfg.SSLRootCert)
	}
	if cfg.PasswordFile != "/etc/url-shortener-pg-password/password" {
		t.Errorf("the password file did not arrive: %q", cfg.PasswordFile)
	}
}

// A deployment that lost its CA, or asks for anything weaker than
// verify-full, is refused before anything is dialled. The two mistakes that
// matter most are the ones that would otherwise connect.
func TestDatabaseConfigRefusesWhatIsNotVerifyFull(t *testing.T) {
	t.Run("no root file", func(t *testing.T) {
		e := verifyFull()
		delete(e, "PGSSLROOTCERT")
		if _, err := runtime.DatabaseConfig(env(e)); err == nil {
			t.Fatal("a connection with nothing to verify against was accepted")
		}
	})
	t.Run("sslmode require", func(t *testing.T) {
		e := verifyFull()
		e["PGSSLMODE"] = "require"
		_, err := runtime.DatabaseConfig(env(e))
		if err == nil {
			t.Fatal("sslmode=require was accepted")
		}
		if !strings.Contains(err.Error(), "verify-full") {
			t.Errorf("the refusal does not say what is accepted: %v", err)
		}
	})
	t.Run("no host", func(t *testing.T) {
		e := verifyFull()
		delete(e, "PGHOST")
		if _, err := runtime.DatabaseConfig(env(e)); err == nil {
			t.Fatal("a connection with no host was accepted")
		}
	})
}

// The password never reaches a log line through the configuration.
func TestDatabaseConfigDoesNotPrintThePassword(t *testing.T) {
	e := verifyFull()
	e["PGPASSWORD"] = "hunter2-never-printed"
	cfg, err := runtime.DatabaseConfig(env(e))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(cfg.String(), "hunter2") {
		t.Errorf("the configuration printed the password: %s", cfg)
	}
}

// Start-up keeps this service's old patience (a database that reloads for a
// minute must not become a restart loop), unless the environment tunes it.
func TestDatabaseConfigKeepsTheStartupPatience(t *testing.T) {
	cfg, err := runtime.DatabaseConfig(env(verifyFull()))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Retry.Budget != 3*time.Minute || cfg.Retry.MaxDelay != 10*time.Second {
		t.Errorf("the start-up retry is %+v, want 3m budget and 10s ceiling", cfg.Retry)
	}

	e := verifyFull()
	e["CNPG_CLIENT_RETRY_BUDGET"] = "45s"
	cfg, err = runtime.DatabaseConfig(env(e))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Retry.Budget != 45*time.Second {
		t.Errorf("the environment's retry budget was overridden: %+v", cfg.Retry)
	}
}

// Each failed attempt is reported at warn level with its number, the error
// and the delay, so a slow database start is visible in the log.
func TestLogRetryReportsEachAttempt(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	runtime.LogRetry(t.Context(), log)(3, errors.New("connection refused"), 2*time.Second)
	out := buf.String()
	for _, want := range []string{"level=WARN", "attempt=3", "connection refused", "delay=2s"} {
		if !strings.Contains(out, want) {
			t.Errorf("the retry log %q lacks %q", out, want)
		}
	}
}

// A call in flight does not get the start-up patience: three minutes of
// retry is longer than any caller waits. It gets the client's default unless
// the environment tuned it.
func TestRequestRetryIsNotTheStartupRetry(t *testing.T) {
	cfg, err := runtime.DatabaseConfig(env(verifyFull()))
	if err != nil {
		t.Fatal(err)
	}
	got := runtime.RequestRetry(t.Context(), cfg, slog.New(slog.DiscardHandler))
	want := pgclient.DefaultRetryPolicy()
	want.OnRetry = got.OnRetry
	if got.Attempts != want.Attempts || got.InitialDelay != want.InitialDelay ||
		got.MaxDelay != want.MaxDelay || got.Budget != want.Budget {
		t.Errorf("the request retry is %+v, want the client's default %+v", got, want)
	}
	if got.InitialDelay == 500*time.Millisecond {
		t.Errorf("the request retry is the start-up one: %+v", got)
	}

	e := verifyFull()
	e["CNPG_CLIENT_RETRY_BUDGET"] = "20s"
	cfg, err = runtime.DatabaseConfig(env(e))
	if err != nil {
		t.Fatal(err)
	}
	if got := runtime.RequestRetry(t.Context(), cfg, slog.New(slog.DiscardHandler)); got.Budget != 20*time.Second {
		t.Errorf("the environment's retry budget was ignored: %+v", got)
	}
}

// The second database is read from the same libpq names with a prefix, so it
// gets the same refusals as the first, and its own pool ceiling.
func TestCounterDatabaseConfigIsThePrefixedEnvironment(t *testing.T) {
	e := map[string]string{
		"ATOOM_PGHOST":        "pg-rw.shop.svc.cluster.example",
		"ATOOM_PGDATABASE":    "atoom_primary",
		"ATOOM_PGUSER":        "atoom_primary_app",
		"ATOOM_PGSSLROOTCERT": "/etc/url-shortener-atoom-pg-ca/ca.crt",
		"ATOOM_PGSSLCERT":     "/etc/url-shortener-atoom-pg-client/tls.crt",
		"ATOOM_PGSSLKEY":      "/etc/url-shortener-atoom-pg-client/tls.key",
		// The main database's variables are not what this reads.
		"PGHOST":     "main-host",
		"PGDATABASE": "url_shortener",
	}
	cfg, err := runtime.CounterDatabaseConfig(env(e))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "pg-rw.shop.svc.cluster.example" || cfg.Database != "atoom_primary" || cfg.User != "atoom_primary_app" {
		t.Errorf("the connection parts did not arrive: %v", cfg)
	}
	if cfg.SSLCert == "" || cfg.SSLKey == "" || cfg.SSLRootCert == "" {
		t.Errorf("the certificate parts did not arrive: %v", cfg)
	}
	if cfg.MaxConns != 4 {
		t.Errorf("the counters' pool is %d connections, want 4", cfg.MaxConns)
	}
}

// With no second database named, the answer is a refusal that says what to set,
// and the main database's variables are never borrowed for it.
func TestCounterDatabaseConfigRefusesWithoutADatabase(t *testing.T) {
	e := verifyFull()
	if runtime.CounterDatabaseConfigured(env(e)) {
		t.Fatal("the counters' database was found in the main database's variables")
	}
	_, err := runtime.CounterDatabaseConfig(env(e))
	if !errors.Is(err, runtime.ErrNoCounterDatabase) {
		t.Fatalf("got %v, want ErrNoCounterDatabase", err)
	}
	if !strings.Contains(err.Error(), "postgres.extraDatabases.atoom") {
		t.Errorf("the refusal does not say what to set: %v", err)
	}
}
