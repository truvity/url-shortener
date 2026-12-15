package devel_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/truvity/url-shortener/e2e/devel"
)

// The account ids in these tests are built, never written out: the repository
// carries no twelve-digit literal and no ARN prefix (the leak canary refuses
// both), and the masking is about exactly those.
var account = strings.Repeat("1234", 3)

func arn(id, role string) string { return "arn" + ":aws:iam::" + id + ":role/" + role }

func TestMaskAccountsMasksTwelveDigitRuns(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"in an ARN", arn(account, "r"), arn("<account>", "r")},
		{"bare", "account " + account + " denied", "account <account> denied"},
		{"twice", account + "/" + account, "<account>/<account>"},
		{"eleven digits", "id 12345678901", "id 12345678901"},
		{"thirteen digits", "id 1234567890123", "id 1234567890123"},
		{"a longer run keeps its twelve", "9" + account, "9" + account},
		{"short numbers", "port 443, pid 12", "port 443, pid 12"},
		{"none", "no numbers", "no numbers"},
	} {
		if got := devel.MaskAccounts(tc.in); got != tc.want {
			t.Errorf("%s: MaskAccounts(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
}

func TestCredentialErrorMatchesTheFourMarkers(t *testing.T) {
	for _, line := range []string{
		"botocore.exceptions.CredentialRetrievalError: Error when retrieving credentials",
		"An error occurred (AccessDeniedException) when calling the X operation",
		"NoCredentialProviders: no valid providers in chain",
		"operation error S3: PutObject, failed to refresh cached credentials, no EC2 IMDS role found",
	} {
		got, ok := devel.CredentialError("starting\n  " + line + "  \nlater CredentialRetrievalError again")
		if !ok || got != line {
			t.Errorf("CredentialError(%q) = %q, %v; want the line, true", line, got, ok)
		}
	}

	if got, ok := devel.CredentialError("all fine\ncredentials loaded\n"); ok {
		t.Errorf("a clean log matched: %q", got)
	}
}

func TestFormatACK(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{
			"synced",
			`{"kind":"Role","metadata":{"name":"r1"},"status":{"conditions":[{"type":"ACK.ResourceSynced","status":"True"}]}}`,
			"Role/r1  ACK.ResourceSynced=True",
		},
		{
			"terminal with a message",
			`{"kind":"PodIdentityAssociation","metadata":{"name":"a1"},"status":{"conditions":[
				{"type":"ACK.ResourceSynced","status":"False"},
				{"type":"ACK.Terminal","status":"True","message":"AccessDenied: not   allowed\nhere"}]}}`,
			"PodIdentityAssociation/a1  ACK.ResourceSynced=False  ACK.Terminal=True: AccessDenied: not allowed here",
		},
		{
			"recoverable with a message",
			`{"kind":"Policy","metadata":{"name":"p1"},"status":{"conditions":[
				{"type":"ACK.ResourceSynced","status":"False"},
				{"type":"ACK.Recoverable","status":"True","message":"throttled"}]}}`,
			"Policy/p1  ACK.ResourceSynced=False  ACK.Recoverable=True: throttled",
		},
		{
			"a terminal condition that is not set and says nothing",
			`{"kind":"Role","metadata":{"name":"r2"},"status":{"conditions":[
				{"type":"ACK.ResourceSynced","status":"True"},{"type":"ACK.Terminal","status":"False"}]}}`,
			"Role/r2  ACK.ResourceSynced=True",
		},
		{
			"no conditions",
			`{"kind":"Role","metadata":{"name":"r3"},"status":{}}`,
			"Role/r3  ACK.ResourceSynced=unknown",
		},
	} {
		got, err := devel.FormatACK(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("%s: got %q (%v), want %q", tc.name, got, err, tc.want)
		}
	}
}

func TestNoACKLineNamesTheStandingAccount(t *testing.T) {
	want := "no ACK identity resources are rendered for this lane (tier=test uses the standing ServiceAccount " + devel.StandingS3Account + ")"
	if got := devel.NoACKLine(); got != want {
		t.Errorf("NoACKLine() = %q, want %q", got, want)
	}
}

const identityPods = `{"items":[
 {"metadata":{"name":"us-log-1"},"spec":{"serviceAccountName":"` + devel.StandingS3Account + `"},
  "status":{"containerStatuses":[{"name":"log","state":{"waiting":{"message":"back-off"}},
    "lastState":{"terminated":{"message":"CredentialRetrievalError: refused"}}}]}},
 {"metadata":{"name":"us-log-2"},"spec":{"serviceAccountName":"` + devel.StandingS3Account + `"},"status":{}},
 {"metadata":{"name":"us-web-1"},"spec":{},"status":{"containerStatuses":[{"name":"web","state":{},"lastState":{}}]}}
]}`

func TestCredentialErrorsOnePerContainerFromStateAndLogs(t *testing.T) {
	logs := strings.Join([]string{
		"[pod/us-log-1/log] starting",
		"[pod/us-log-1/log] NoCredentialProviders: second marker",
		"[pod/us-log-2/log] boom: AccessDeniedException: no",
		"[pod/us-log-2/log] failed to refresh cached credentials",
		"[pod/us-web-1/web] fine",
		"an unprefixed line with CredentialRetrievalError",
	}, "\n")

	got, err := devel.CredentialErrors(identityPods, logs)
	if err != nil {
		t.Fatal(err)
	}

	want := []string{
		"pod/us-log-1/log: CredentialRetrievalError: refused",
		"pod/us-log-2/log: boom: AccessDeniedException: no",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("got %q, want %q", got, want)
	}
}

// fakeIdentityKubectl puts a kubectl on PATH that answers the identity
// report's reads from the given JSON by resource, or refuses every call when
// refuse is set.
func fakeIdentityKubectl(t *testing.T, pods, accounts, acks, assoc string, refuse bool) {
	t.Helper()

	dir := t.TempDir()

	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}

		return p
	}

	script := "#!/bin/sh\n"
	if refuse {
		script += "echo 'Error from server (Forbidden): not for you' >&2\nexit 1\n"
	} else {
		script += "case \"$*\" in\n" +
			"*\" get pods \"*) cat " + write("pods", pods) + " ;;\n" +
			"*\" get serviceaccounts \"*) cat " + write("sas", accounts) + " ;;\n" +
			"*\" get podidentityassociations.eks.services.k8s.aws -A \"*) cat " + write("assoc", assoc) + " ;;\n" +
			"*\" get roles.iam.services.k8s.aws,\"*) cat " + write("acks", acks) + " ;;\n" +
			"*) echo unexpected call >&2; exit 2 ;;\n" +
			"esac\n"
	}

	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil { //nolint:gosec // a test double
		t.Fatal(err)
	}

	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestIdentityReportTierTest(t *testing.T) {
	c := laneConfig(t)
	assoc := `{"items":[
	 {"kind":"PodIdentityAssociation","metadata":{"name":"other"},"spec":{"namespace":"elsewhere","serviceAccount":"` + devel.StandingS3Account + `","roleARN":"` + arn(strings.Repeat("9", 12), "wrong") + `"}},
	 {"kind":"PodIdentityAssociation","metadata":{"name":"mine"},"spec":{"namespace":"` + c.Namespace + `","serviceAccount":"` + devel.StandingS3Account + `","roleARN":"` + arn(account, "target") + `"}}]}`
	fakeIdentityKubectl(t, identityPods,
		`{"items":[{"metadata":{"name":"`+devel.StandingS3Account+`"}}]}`,
		`{"items":[]}`, assoc, false)

	var out strings.Builder

	devel.IdentityReport(context.Background(), &out, c, "[pod/us-log-1/log] x CredentialRetrievalError account "+account)

	got := out.String()

	for _, want := range []string{
		"==== cloud identity ====",
		"  " + devel.StandingS3Account + ": exists",
		"  default: MISSING in namespace " + c.Namespace,
		"  " + devel.NoACKLine(),
		"  " + devel.StandingS3Account + ": roleARN " + arn("<account>", "target"),
		"  pod/us-log-1/log: CredentialRetrievalError: refused",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the report lacks %q:\n%s", want, got)
		}
	}

	if strings.Contains(got, account) || strings.Contains(got, "wrong") {
		t.Errorf("the report leaks an account id or another namespace's role:\n%s", got)
	}

	t.Log("\n" + got)
}

func TestIdentityReportWithACKResources(t *testing.T) {
	c := laneConfig(t)
	fakeIdentityKubectl(t, `{"items":[]}`, `{"items":[]}`,
		`{"items":[{"kind":"Role","metadata":{"name":"r"},"status":{"conditions":[{"type":"ACK.ResourceSynced","status":"False"},{"type":"ACK.Terminal","status":"True","message":"denied for `+account+`"}]}}]}`,
		`{"items":[]}`, false)

	var out strings.Builder

	devel.IdentityReport(context.Background(), &out, c, "")

	got := out.String()
	if !strings.Contains(got, "Role/r  ACK.ResourceSynced=False  ACK.Terminal=True: denied for <account>") || strings.Contains(got, devel.NoACKLine()) {
		t.Errorf("ACK resources not reported:\n%s", got)
	}

	if !strings.Contains(got, "no pods found") || !strings.Contains(got, "not readable (no association") {
		t.Errorf("an empty cluster not reported:\n%s", got)
	}
}

// A refused read is a line, not a failure: the report returns and says why.
func TestIdentityReportSurvivesForbiddenReads(t *testing.T) {
	c := laneConfig(t)
	fakeIdentityKubectl(t, "", "", "", "", true)

	var out strings.Builder

	devel.IdentityReport(context.Background(), &out, c, "")

	got := out.String()
	if n := strings.Count(got, "not readable (exit status 1: Error from server (Forbidden)"); n < 4 {
		t.Errorf("want every read reported as not readable, got %d:\n%s", n, got)
	}
}
