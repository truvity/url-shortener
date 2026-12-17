package audit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/truvity/audit/emitter"
)

// The committed documents, from the repository's root: the payloads of the documents the writer of url-shortener's project
// reads. `just catalogue` writes them and `just check-catalogue` (part of `just drift`) fails while either differs from the
// table. A payload is not a whole document: the deployment publishes each as a plain document (`kind`, `seq`, `payload`) to the
// writer's configuration source.
const (
	CatalogueFile = "deploy/audit/audit-catalogue.json"
	MeterFile     = "deploy/audit/meter.json"
)

// CatalogueRelease is the release of the committed catalogue. A writer refuses a record whose release is newer than the
// catalogue's, and the image of a release X.Y.Z makes its own with `urls catalogue --release X.Y.Z`. The committed one is for
// 0.0.0, which every pre-release of 0.0.0 is covered by; it is the table's, for review and for the check.
const CatalogueRelease = "0.0.0"

// CatalogueItem is the id of the catalogue's one item: AuditCatalogue is a singleton for each project (audit record 0015).
const CatalogueItem = "default"

// The item of audit's kind AuditCatalogue (audit.config.v1alpha1, audit records 0023 and 0028), in its field order.
type catalogue struct {
	Release      string          `json:"release"`
	Actions      []string        `json:"actions"`
	Schemas      []catalogueFile `json:"schemas"`
	Policy       int             `json:"policy"`
	ActionMeters []actionMeters  `json:"action_meters,omitempty"`
}

type catalogueFile struct {
	Name string `json:"name"`
	JSON string `json:"json"`
}

// actionMeters names the meters one action may carry (audit record 0028). Their unit and kind are the Meter document's.
type actionMeters struct {
	Action string   `json:"action"`
	Meters []string `json:"meters"`
}

// The item of audit's kind Meter, one for each meter, whose id is its name.
type meterItem struct {
	Name     string   `json:"name"`
	Unit     string   `json:"unit"`
	Kind     string   `json:"kind"`
	Combine  string   `json:"combine,omitempty"`
	Outcomes []string `json:"outcomes,omitempty"`
	Retired  bool     `json:"retired,omitempty"`
}

// Catalogue is the payload of url-shortener's AuditCatalogue for release: the one item CatalogueItem, holding the release,
// the action names, the schema of each action and the shared definitions, the schema policy's version, and the meters of each
// metered action. The same table always gives the same bytes. It fails unless release is a semantic version, the table loads
// with its schemas, and the schemas pass the emitter's schema policy, so that a catalogue a writer would refuse at its start is
// never made.
func Catalogue(release string) ([]byte, error) {
	if !emitter.ValidRelease(release) {
		return nil, fmt.Errorf("audit: the release %q is not a semantic version", release)
	}
	if _, err := Table(); err != nil {
		return nil, err
	}
	files := Schemas()
	if err := emitter.CheckPolicy(files); err != nil {
		return nil, fmt.Errorf("audit: the schemas fail the schema policy: %w", err)
	}
	c := catalogue{Release: release, Policy: emitter.PolicyVersion}
	for _, a := range parsed.Actions {
		c.Actions = append(c.Actions, a.Name)
		if len(a.Meters) > 0 {
			am := actionMeters{Action: a.Name}
			for _, m := range a.Meters {
				am.Meters = append(am.Meters, m.Name)
			}
			c.ActionMeters = append(c.ActionMeters, am)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		c.Schemas = append(c.Schemas, catalogueFile{Name: name, JSON: files[name]})
	}
	return encode(map[string]catalogue{CatalogueItem: c})
}

// Meters is the payload of url-shortener's Meter document: one item for each meter of the table, by its name. A meter is
// declared once, whichever actions carry it. Like the catalogue's, it is a payload: the deployment publishes it as a plain
// document beside the catalogue.
func Meters() ([]byte, error) {
	if _, err := Table(); err != nil {
		return nil, err
	}
	items := map[string]meterItem{}
	for _, a := range parsed.Actions {
		for _, m := range a.Meters {
			items[m.Name] = meterItem(m)
		}
	}
	return encode(items)
}

func encode(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}
