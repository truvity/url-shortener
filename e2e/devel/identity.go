package devel

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"time"
)

// What a failed run says about the lane's cloud identity. A pod that cannot
// get cloud credentials fails far from the cause: the application logs a
// credential error, while the reason (a ServiceAccount with no association,
// an association whose role refuses the namespace, an ACK resource stuck) is
// in objects the rest of the dump does not print. Everything here is
// read only, best effort and bounded: a call that is refused or slow is a
// line saying so, never a failure of the dump.

// identityTimeout bounds each Kubernetes API call the identity report makes.
const identityTimeout = 15 * time.Second

// maxReason and maxLine keep one refused call or one log line from filling
// the dump.
const (
	maxReason = 200
	maxLine   = 300
)

// ackKinds are the resources a chart renders for a workload's cloud identity.
const (
	ackRoles        = "roles.iam.services.k8s.aws"
	ackPolicies     = "policies.iam.services.k8s.aws"
	ackAssociations = "podidentityassociations.eks.services.k8s.aws"
)

// credentialMarkers are the strings a credential failure leaves in a log or
// in a container's last state, across the SDKs the services use.
var credentialMarkers = []string{
	"CredentialRetrievalError",
	"AccessDeniedException",
	"NoCredentialProviders",
	"failed to refresh cached credentials",
}

var digitRun = regexp.MustCompile(`[0-9]+`)

// maskAccounts replaces every run of exactly twelve digits (an account id,
// bare or inside an ARN) with <account>. A shorter or longer run is not one
// and stays.
func maskAccounts(s string) string {
	return digitRun.ReplaceAllStringFunc(s, func(run string) string {
		if len(run) == 12 {
			return "<account>"
		}

		return run
	})
}

// credentialError returns the first line of text that holds a credential
// marker.
func credentialError(text string) (string, bool) {
	for _, line := range strings.Split(text, "\n") {
		for _, m := range credentialMarkers {
			if strings.Contains(line, m) {
				return strings.TrimSpace(line), true
			}
		}
	}

	return "", false
}

// prefixed is a line of `kubectl logs --prefix`: [pod/<pod>/<container>] text.
var prefixed = regexp.MustCompile(`^\[pod/([^/\]]+)/([^\]]+)\] ?(.*)$`)

// credentialErrors reads the pod and container status and the logs already
// collected, and returns one line per container that shows a credential
// error: pod/container and the first matching line. A container's last state
// goes first, its logs after; each container appears once, in the order first
// seen.
func credentialErrors(pods podList, logs string) []string {
	seen := map[string]bool{}

	var out []string

	add := func(key, line string) {
		if seen[key] {
			return
		}

		seen[key] = true
		out = append(out, key+": "+truncate(line, maxLine))
	}

	for _, p := range pods.Items {
		statuses := append(append([]containerStatus{}, p.Status.InitContainerStatuses...), p.Status.ContainerStatuses...)
		for _, cs := range statuses {
			for _, st := range []containerState{cs.LastState, cs.State} {
				for _, text := range []string{st.Terminated.Message, st.Waiting.Message} {
					if line, ok := credentialError(text); ok {
						add("pod/"+p.Metadata.Name+"/"+cs.Name, line)
					}
				}
			}
		}
	}

	for _, line := range strings.Split(logs, "\n") {
		m := prefixed.FindStringSubmatch(line)
		if m == nil {
			continue
		}

		if text, ok := credentialError(m[3]); ok {
			add("pod/"+m[1]+"/"+m[2], text)
		}
	}

	return out
}

func truncate(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		return s[:n] + "..."
	}

	return s
}

// podList is the part of `kubectl get pods -o json` the report reads.
type podList struct {
	Items []struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Spec struct {
			ServiceAccountName string `json:"serviceAccountName"`
		} `json:"spec"`
		Status struct {
			InitContainerStatuses []containerStatus `json:"initContainerStatuses"`
			ContainerStatuses     []containerStatus `json:"containerStatuses"`
		} `json:"status"`
	} `json:"items"`
}

type containerStatus struct {
	Name      string         `json:"name"`
	State     containerState `json:"state"`
	LastState containerState `json:"lastState"`
}

type containerState struct {
	Terminated struct {
		Message string `json:"message"`
	} `json:"terminated"`
	Waiting struct {
		Message string `json:"message"`
	} `json:"waiting"`
}

// serviceAccountsOf is the ServiceAccounts the pods run as, deduplicated and
// sorted. A pod that names none runs as "default".
func serviceAccountsOf(pods podList) []string {
	set := map[string]bool{}

	for _, p := range pods.Items {
		name := p.Spec.ServiceAccountName
		if name == "" {
			name = "default"
		}

		set[name] = true
	}

	out := make([]string, 0, len(set))
	for name := range set {
		out = append(out, name)
	}

	sort.Strings(out)

	return out
}

// ackList is a list of ACK objects, whatever their kinds.
type ackList struct {
	Items []ackObject `json:"items"`
}

type ackObject struct {
	Kind     string `json:"kind"`
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		Namespace      string `json:"namespace"`
		ServiceAccount string `json:"serviceAccount"`
		RoleARN        string `json:"roleARN"`
	} `json:"spec"`
	Status struct {
		Conditions []struct {
			Type    string `json:"type"`
			Status  string `json:"status"`
			Message string `json:"message"`
		} `json:"conditions"`
	} `json:"status"`
}

// formatACK is one line for an ACK object: kind/name, whether it is synced
// and, when the controller reported one, why it is not (a Terminal or
// Recoverable condition's message).
func formatACK(o ackObject) string {
	synced := "unknown"
	var notes []string

	for _, c := range o.Status.Conditions {
		switch c.Type {
		case "ACK.ResourceSynced":
			synced = c.Status
		case "ACK.Terminal", "ACK.Recoverable":
			if c.Status == "True" || c.Message != "" {
				note := c.Type + "=" + c.Status
				if c.Message != "" {
					note += ": " + truncate(c.Message, maxLine)
				}

				notes = append(notes, note)
			}
		}
	}

	line := fmt.Sprintf("%s/%s  ACK.ResourceSynced=%s", o.Kind, o.Metadata.Name, synced)
	if len(notes) > 0 {
		line += "  " + strings.Join(notes, "; ")
	}

	return line
}

// noACKLine is the answer when the lane renders no ACK identity resource: in
// tier=test the infra chart renders none, and the pods run as the standing
// ServiceAccount.
func noACKLine() string {
	return "no ACK identity resources are rendered for this lane (tier=test uses the standing ServiceAccount " + StandingS3Account + ")"
}

// reasonOf is a refused call as one short line.
func reasonOf(err error) string {
	return truncate(err.Error(), maxReason)
}

// identityReport writes the report of Diagnose's cloud identity section to w.
// Every number of twelve digits in it is masked. logs is the pod log text the
// dump already collected, with kubectl's --prefix.
func identityReport(ctx context.Context, w io.Writer, c Config, logs string) {
	var b strings.Builder

	get := func(out any, args ...string) error {
		ctx, cancel := context.WithTimeout(ctx, identityTimeout)
		defer cancel()

		raw, err := stdout(kubectl(ctx, append(args, "-o", "json")...))
		if err != nil {
			return err
		}

		return json.Unmarshal([]byte(raw), out)
	}

	sel := c.Names.Selector()

	var pods podList

	podsErr := get(&pods, "-n", c.Namespace, "get", "pods", "-l", sel)

	b.WriteString("ServiceAccounts of the lane's pods:\n")

	accounts := serviceAccountsOf(pods)

	switch {
	case podsErr != nil:
		fmt.Fprintf(&b, "  not readable (%s)\n", reasonOf(podsErr))
	case len(accounts) == 0:
		b.WriteString("  no pods found for the lane's releases\n")
	}

	if len(accounts) == 0 {
		accounts = []string{StandingS3Account}

		b.WriteString("  checking the standing ServiceAccount " + StandingS3Account + "\n")
	}

	var existing struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
		} `json:"items"`
	}

	saErr := get(&existing, "-n", c.Namespace, "get", "serviceaccounts")
	exists := map[string]bool{}

	for _, it := range existing.Items {
		exists[it.Metadata.Name] = true
	}

	for _, sa := range accounts {
		switch {
		case saErr != nil:
			fmt.Fprintf(&b, "  %s: not readable (%s)\n", sa, reasonOf(saErr))
		case exists[sa]:
			fmt.Fprintf(&b, "  %s: exists\n", sa)
		default:
			fmt.Fprintf(&b, "  %s: MISSING in namespace %s\n", sa, c.Namespace)
		}
	}

	b.WriteString("ACK identity resources of the lane:\n")

	var acks ackList

	if err := get(&acks, "-n", c.Namespace, "get", ackRoles+","+ackPolicies+","+ackAssociations, "-l", sel); err != nil {
		fmt.Fprintf(&b, "  not readable (%s)\n", reasonOf(err))
	} else if len(acks.Items) == 0 {
		b.WriteString("  " + noACKLine() + "\n")
	} else {
		for _, o := range acks.Items {
			b.WriteString("  " + formatACK(o) + "\n")
		}
	}

	b.WriteString("Pod Identity association target role per ServiceAccount:\n")

	var assoc ackList

	assocErr := get(&assoc, "get", ackAssociations, "-A")

	for _, sa := range accounts {
		role := ""

		for _, o := range assoc.Items {
			if o.Spec.Namespace == c.Namespace && o.Spec.ServiceAccount == sa {
				role = o.Spec.RoleARN
			}
		}

		switch {
		case assocErr != nil:
			fmt.Fprintf(&b, "  %s: not readable (%s)\n", sa, reasonOf(assocErr))
		case role == "":
			fmt.Fprintf(&b, "  %s: not readable (no association for this namespace and ServiceAccount is visible)\n", sa)
		default:
			fmt.Fprintf(&b, "  %s: roleARN %s\n", sa, role)
		}
	}

	b.WriteString("Containers with a credential error:\n")

	if lines := credentialErrors(pods, logs); len(lines) == 0 {
		b.WriteString("  none in the last state or the collected logs\n")
	} else {
		for _, l := range lines {
			b.WriteString("  " + l + "\n")
		}
	}

	_, _ = fmt.Fprintf(w, "\n==== cloud identity ====\n%s", maskAccounts(b.String()))
}
