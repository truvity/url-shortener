package devel

import (
	"fmt"
	"regexp"
	"strings"
)

// THE SHARED TEST CLUSTER. The platform gives the product one namespace for
// its integration lanes and ONE database Cluster in it. A lane installs no
// Cluster of its own there: it installs its database releases (cnpg-database,
// slot mode) into that Cluster, and the application dials the Cluster's
// read-write Service. Every name the platform fixes for it is in this file and
// nowhere else; the rest of the package builds from these.
//
// The old shape, a Cluster per lane in the lane's own infrastructure release,
// stays behind E2E_OWN_CLUSTER=1 (a laptop or a kind cluster has no shared
// test Cluster); see OwnClusterVar.
const (
	// SharedNamespace is the namespace the lanes live in, CI and people alike.
	// E2E_NAMESPACE overrides it.
	SharedNamespace = "shared-url-shortener-internal-test"

	// SharedClusterName is the one Cluster of that namespace.
	SharedClusterName = "test-pg"

	// OwnClusterVar switches a lane back to its own Cluster (the infra release
	// renders it, with a client CA of its own). Set to 1, true or on.
	OwnClusterVar = "E2E_OWN_CLUSTER"

	// OwnClusterCINamespace is where a CI lane lives in own-Cluster mode: this
	// repository's former CI namespace.
	OwnClusterCINamespace = "ci-truvity-" + App
)

// SharedLaneShape is the lane grammar the shared test Cluster admits roles by:
// emp-<slug> (a slug of 2 to 12 lower-case letters and digits, starting with a
// letter) or ci-<run id> (1 to 12 digits), 16 characters at most. It mirrors
// the platform's grammar and must move with it: the Cluster's approver policy
// admits a role (<component>_<lane>_owner and _app, with "-" as "_") only by a
// pattern built from it, so a lane outside it installs and then has its
// certificates denied.
var SharedLaneShape = regexp.MustCompile(`^(emp-[a-z][a-z0-9]{1,11}|ci-[0-9]{1,12})$`)

// SharedIssuer is the ClusterIssuer of a shared cluster's client certificates:
// cnpg-<namespace>-<cluster> (the cnpg-database chart's own default). The
// platform's approver policy admits a request to it from that namespace only.
func SharedIssuer(namespace, cluster string) string {
	return "cnpg-" + namespace + "-" + cluster
}

// SharedServerCA is the Secret of a shared cluster's server CA (key ca.crt),
// <cluster>-server-ca.
func SharedServerCA(cluster string) string {
	return cluster + "-server-ca"
}

// ClusterHost is the read-write Service of a Cluster, fully qualified, the
// name its server certificate carries.
func ClusterHost(cluster, namespace string) string {
	return cluster + "-rw." + namespace + ".svc." + clusterDomain
}

// ownClusterFromEnv reads E2E_OWN_CLUSTER: unset or empty is the shared
// cluster, the default; 1, true and on are the lane's own; 0, false and off
// are the default said aloud. Anything else is refused rather than guessed.
func ownClusterFromEnv(env func(string) string) (bool, error) {
	switch v := strings.TrimSpace(env(OwnClusterVar)); v {
	case "", "0", "false", "off":
		return false, nil
	case "1", "true", "on":
		return true, nil
	default:
		return false, fmt.Errorf("%s %q is not one of 1, true, on, 0, false, off", OwnClusterVar, v)
	}
}
