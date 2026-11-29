package charts_test

import (
	"slices"
	"strings"
	"testing"
)

// The shared PostgreSQL clusters (truvity/arch D-1680, D-1793, D-1795): the
// platform's database release owns the database and its roles, and hands both
// charts the explicit interface postgres.{host, database, ownerSecret,
// appSecret, serverCASecret}. These tests hold the charts to it.

func sharedPostgres() []string {
	return []string{
		"--set", "postgres.host=primary-pg-rw.ns.svc.example.test",
		"--set", "postgres.database=url_shortener_primary",
		"--set", "postgres.ownerSecret=primary-pg-role-url-shortener-primary-owner",
		"--set", "postgres.appSecret=primary-pg-role-url-shortener-primary-app",
		"--set", "postgres.serverCASecret=primary-pg-server-ca",
	}
}

// envOf is a workload's first container's environment as a map.
func envOf(doc map[string]any) map[string]string {
	got := map[string]string{}
	containers, _ := podOf(doc)["containers"].([]any)
	if len(containers) == 0 {
		return got
	}
	env, _ := containers[0].(map[string]any)["env"].([]any)
	for _, e := range env {
		m, _ := e.(map[string]any)
		name, _ := m["name"].(string)
		value, _ := m["value"].(string)
		got[name] = value
	}

	return got
}

func TestOnTheSharedClusterTheServicesSignInByCertificateAsApp(t *testing.T) {
	out, err := render(t, defaults(sharedPostgres()...)...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}

	workloads := workloadsOf(t, out)
	for _, name := range []string{"example-urls", "example-redirect", "example-migrate"} {
		doc, ok := workloads[name]
		if !ok {
			t.Fatalf("no workload %s", name)
		}

		env := envOf(doc)
		role, secret := "url_shortener_primary_app", "primary-pg-role-url-shortener-primary-app"
		if name == "example-migrate" {
			role, secret = "url_shortener_primary_owner", "primary-pg-role-url-shortener-primary-owner"
		}

		for k, want := range map[string]string{
			"PGHOST":        "primary-pg-rw.ns.svc.example.test",
			"PGDATABASE":    "url_shortener_primary",
			"PGUSER":        role,
			"PGSSLMODE":     "verify-full",
			"PGSSLROOTCERT": "/etc/url-shortener-pg-ca/ca.crt",
			"PGSSLCERT":     "/etc/url-shortener-pg-client/tls.crt",
			"PGSSLKEY":      "/etc/url-shortener-pg-client/tls.key",
		} {
			if env[k] != want {
				t.Errorf("%s: %s = %q, want %q", name, k, env[k], want)
			}
		}
		if _, ok := env["CNPG_CLIENT_PASSWORD_FILE"]; ok {
			t.Errorf("%s: a password file on the shared cluster", name)
		}

		secrets := secretNamesOf(doc)
		if !slices.Contains(secrets, secret) || !slices.Contains(secrets, "primary-pg-server-ca") {
			t.Errorf("%s: mounts %v, want %s and primary-pg-server-ca", name, secrets, secret)
		}
		for _, s := range secrets {
			if strings.Contains(s, "example-pg") {
				t.Errorf("%s: still mounts the legacy credential %s", name, s)
			}
		}
	}

	if strings.Count(out, "secretName: primary-pg-role-url-shortener-primary-owner") != 1 {
		t.Error("only the migration Job may mount the owner's certificate")
	}
}

func TestOnTheSharedClusterTheMigrationGrantsTheAppRole(t *testing.T) {
	out, err := render(t, defaults(sharedPostgres()...)...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}

	if !strings.Contains(out, "appRole: url_shortener_primary_app") || !strings.Contains(out, "ownerRole: url_shortener_primary_owner") {
		t.Errorf("the migration's configuration does not name the slot's roles:\n%s", out)
	}
}

func TestOnTheSharedClusterTheInfraChartRendersNoClusterAndNoRole(t *testing.T) {
	out, err := renderInfra(t, infraDefaults(sharedPostgres()...)...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}

	kinds := kindsIn(t, out)
	for _, k := range []string{"Cluster", "DatabaseRole", "Password", "ExternalSecret"} {
		if slices.Contains(kinds, k) {
			t.Errorf("the shared cluster's release renders a %s", k)
		}
	}
	if !slices.Contains(kinds, "Stream") {
		t.Error("the stream is still this chart's")
	}
}

func TestOnTheSharedClusterTheInfraChartRefusesARoleOfItsOwn(t *testing.T) {
	out, err := renderInfra(t, infraDefaults(append(sharedPostgres(),
		"--set", "cnpg-database.roles[0].name=url_shortener_app")...)...)
	if err == nil {
		t.Fatalf("a role beside the platform's database release was rendered:\n%s", out)
	}
	if !strings.Contains(out, "cnpg-database.roles must be empty while postgres.host is set") {
		t.Errorf("refused for the wrong reason:\n%s", out)
	}
}

func TestATestInstallsClientCABringsItsIssuerAndAdmitsCertificatesOnly(t *testing.T) {
	out, err := renderInfra(t, infraDefaults("--set", "postgres.clientCA=true")...)
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}

	for _, want := range []string{
		"name: example-pg-client\n",
		"clientCASecret: example-pg-client-ca",
		"replicationTLSSecret: example-pg-replication-tls",
		"- hostssl all all all cert",
		"database: placeholder",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}

	cluster := docOfKind(t, out, "Cluster")
	spec, _ := cluster["spec"].(map[string]any)
	if _, ok := spec["managed"]; ok {
		t.Error("a client-CA Cluster declares no managed role: the run's database release makes them")
	}
}
