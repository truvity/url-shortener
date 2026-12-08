package charts_test

import (
	"bytes"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"

	yaml "go.yaml.in/yaml/v3"
)

// assertRestricted fails for every workload in a render that would not be
// admitted under the Pod Security `restricted` profile: a pod without a
// RuntimeDefault seccomp profile or without runAsNonRoot, or a container
// that can escalate privilege or keeps a capability.
//
// It checks the rendered manifest, not a cluster, so it needs nothing the
// gate does not already have. Pods that carry no security context at all are
// exactly what it exists to catch.
func assertRestricted(t *testing.T, rendered string) {
	t.Helper()

	dec := yaml.NewDecoder(bytes.NewReader([]byte(rendered)))
	var pods int

	for {
		var doc map[string]any
		if err := dec.Decode(&doc); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatalf("decode: %v", err)
		}

		kind, _ := doc["kind"].(string)
		if kind != "Deployment" && kind != "Job" && kind != "StatefulSet" && kind != "DaemonSet" {
			continue
		}

		name := dig(doc, "metadata", "name")
		spec, _ := dig(doc, "spec", "template", "spec").(map[string]any)
		if spec == nil {
			t.Errorf("%s %v: no pod spec", kind, name)
			continue
		}
		pods++

		psc, _ := spec["securityContext"].(map[string]any)
		if dig(psc, "runAsNonRoot") != true {
			t.Errorf("%s %v: pod securityContext.runAsNonRoot is not true", kind, name)
		}
		if dig(psc, "seccompProfile", "type") != "RuntimeDefault" {
			t.Errorf("%s %v: pod securityContext.seccompProfile is not RuntimeDefault", kind, name)
		}

		for _, key := range []string{"initContainers", "containers"} {
			list, _ := spec[key].([]any)
			for _, c := range list {
				c, _ := c.(map[string]any)
				csc, _ := c["securityContext"].(map[string]any)
				if dig(csc, "allowPrivilegeEscalation") != false {
					t.Errorf("%s %v container %v: allowPrivilegeEscalation is not false", kind, name, c["name"])
				}
				drop, _ := dig(csc, "capabilities", "drop").([]any)
				if len(drop) != 1 || drop[0] != "ALL" {
					t.Errorf("%s %v container %v: capabilities.drop is not [ALL]", kind, name, c["name"])
				}
			}
		}
	}

	if pods == 0 {
		t.Fatal("the render holds no workload to check")
	}
}

// dig reads a nested value, or nil where any step is missing.
func dig(m any, path ...string) any {
	for _, p := range path {
		mm, ok := m.(map[string]any)
		if !ok {
			return nil
		}
		m = mm[p]
	}
	return m
}

// Every workload of the application chart — services, migration and prober —
// meets `restricted`, with every
// optional workload switched on.
func TestEveryWorkloadMeetsPodSecurityRestricted(t *testing.T) {
	t.Run("application", func(t *testing.T) {
		out, err := render(t, "-f", filepath.Join("testdata", "everything.yaml"))
		if err != nil {
			t.Fatalf("the chart does not render: %v\n%s", err, out)
		}
		assertRestricted(t, out)
	})
}

// The counter is the one JVM component, and its web server makes a temporary
// directory under /tmp at start-up. The root file system is read-only (the
// library's default), so a pod without a volume there fails at start with
// "Unable to create tempDir": it must stay read-only and carry a bounded
// emptyDir at /tmp.
func TestTheCounterHasAWritableTmpAndAReadOnlyRoot(t *testing.T) {
	out, err := render(t, "-f", filepath.Join("testdata", "everything.yaml"))
	if err != nil {
		t.Fatalf("the chart does not render: %v\n%s", err, out)
	}

	dec := yaml.NewDecoder(bytes.NewReader([]byte(out)))
	var seen bool

	for {
		var doc map[string]any
		if err := dec.Decode(&doc); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatalf("decode: %v", err)
		}

		if doc["kind"] != "Deployment" {
			continue
		}
		if name, _ := dig(doc, "metadata", "name").(string); !strings.HasSuffix(name, "-stat") {
			continue
		}
		seen = true

		containers, _ := podOf(doc)["containers"].([]any)
		for _, c := range containers {
			c, _ := c.(map[string]any)
			if dig(c, "securityContext", "readOnlyRootFilesystem") != true {
				t.Errorf("container %v: readOnlyRootFilesystem is not true; the fix is a volume at /tmp, not a writable root", c["name"])
			}
		}

		var mounted string
		for _, c := range containers {
			mounts, _ := c.(map[string]any)["volumeMounts"].([]any)
			for _, m := range mounts {
				m, _ := m.(map[string]any)
				if m["mountPath"] == "/tmp" {
					mounted, _ = m["name"].(string)
				}
			}
		}
		if mounted == "" {
			t.Fatal("stat mounts nothing at /tmp, so its web server cannot create its temporary directory")
		}

		volume := volumeNamed(podOf(doc), mounted)
		if dig(volume, "emptyDir", "sizeLimit") == nil {
			t.Errorf("the /tmp volume %q is not an emptyDir with a sizeLimit: %v", mounted, volume)
		}
	}

	if !seen {
		t.Fatal("the render holds no stat Deployment")
	}
}
