package charts_test

import (
	"os/exec"
	"strings"
	"testing"

	yaml "go.yaml.in/yaml/v3"
)

// url-shortener-notes is installed beside the product as a chart of its own, by
// a platform that passes it only the product's values for it (none, by
// default). It renders one ConfigMap and nothing that holds a secret, reaches a
// cloud or opens a route.
func TestTheNotesChartIsOneConfigMap(t *testing.T) {
	cmd := exec.Command("helm", "template", "url-shortener-notes", chartDir(t, "url-shortener-notes"),
		"--namespace", "example")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the notes chart does not render: %v\n%s", err, out)
	}

	var kinds []string

	decoder := yaml.NewDecoder(strings.NewReader(string(out)))
	for {
		var doc map[string]any
		if err := decoder.Decode(&doc); err != nil {
			break
		}
		if doc != nil {
			kinds = append(kinds, doc["kind"].(string))
		}
	}

	if len(kinds) != 1 || kinds[0] != "ConfigMap" {
		t.Fatalf("the notes chart renders %v, want one ConfigMap", kinds)
	}
}

// Its values are closed: a key it does not read is refused, not ignored.
func TestTheNotesChartRefusesAnUnknownKey(t *testing.T) {
	cmd := exec.Command("helm", "template", "url-shortener-notes", chartDir(t, "url-shortener-notes"),
		"--set", "replicas=2")
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("an unknown key rendered:\n%s", out)
	}
}
