package audit

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"

	"github.com/truvity/audit/emitter"
	yaml "go.yaml.in/yaml/v3"
)

// Product is url-shortener's name in every record (metadata.product.name, the product object unmapped.url-shortener) and the
// product_id of every usage event.
const Product = "url-shortener"

// The actions of the table (metadata.event_code). The prefix is the product's name exactly, hyphen kept.
const (
	ActionLinkCreate   = "url-shortener.link.create"
	ActionLinkRedirect = "url-shortener.link.redirect"
	ActionLinkUpdate   = "url-shortener.link.update"
	ActionLinkDelete   = "url-shortener.link.delete"
	ActionLinkRestore  = "url-shortener.link.restore"
	ActionUsageSample  = "url-shortener.usage.sample"
)

// The meters of the table: the CloudEvents type of their usage events, and the id of their Meter item.
const (
	MeterLinksCreated    = "url-shortener.links.created"
	MeterRedirectsServed = "url-shortener.redirects.served"
	MeterLinksStored     = "url-shortener.links.stored"
)

// The OCSF 1.9.0 classes the table uses, by audit's class mapping.
const (
	classEntityManagement     = 3004
	classApplicationLifecycle = 6002
	classAPIActivity          = 6003
)

// TableFile is the path of the table, from the repository's root.
const TableFile = "internal/audit/actions.yaml"

//go:embed actions.yaml
var tableYAML []byte

// The table file, in the keys of audit's table format.
type tableDoc struct {
	Schema  int               `yaml:"schema"`
	OCSF    string            `yaml:"ocsf"`
	Product string            `yaml:"product"`
	Types   map[string]string `yaml:"types"`
	Actions []actionDoc       `yaml:"actions"`
}

type actionDoc struct {
	Name     string              `yaml:"name"`
	Actor    string              `yaml:"actor"`
	Class    int                 `yaml:"class"`
	Activity activityDoc         `yaml:"activity"`
	Outcomes []string            `yaml:"outcomes"`
	Tenant   string              `yaml:"tenant"`
	Entity   []string            `yaml:"entity"`
	Emit     string              `yaml:"emit"`
	Meters   []meterDoc          `yaml:"meters"`
	Fields   map[string]fieldDoc `yaml:"fields"`
}

type activityDoc struct {
	ID   int    `yaml:"id"`
	Name string `yaml:"name"`
}

type meterDoc struct {
	Name     string   `yaml:"name"`
	Unit     string   `yaml:"unit"`
	Kind     string   `yaml:"kind"`
	Combine  string   `yaml:"combine"`
	Outcomes []string `yaml:"outcomes"`
	Retired  bool     `yaml:"retired"`
}

type fieldDoc struct {
	Type     string `yaml:"type"`
	Required bool   `yaml:"required"`
}

// The value types a field may have. source and ident are patterns of the table's `types`; bool and uint are JSON types.
var fieldTypes = map[string]bool{"source": true, "ident": true, "bool": true, "uint": true}

// emitCalls are the words of a row's `emit`.
var emitCalls = map[string]bool{"required": true, "best-effort": true}

// parsed is the table, read once.
var parsed = func() tableDoc {
	t, err := parseTable(tableYAML)
	if err != nil {
		panic(err) // the file is embedded: a table that does not parse fails every test of this package
	}
	return t
}()

// parseTable reads a table file and refuses what audit's emitter or format would refuse later, by name.
func parseTable(b []byte) (tableDoc, error) {
	var t tableDoc
	if err := yaml.Unmarshal(b, &t); err != nil {
		return t, fmt.Errorf("audit table: %w", err)
	}
	switch {
	case t.Schema != 1:
		return t, fmt.Errorf("audit table: schema %d, want 1", t.Schema)
	case t.OCSF != emitter.OCSFVersion:
		return t, fmt.Errorf("audit table: ocsf %q, want the emitter's %q", t.OCSF, emitter.OCSFVersion)
	case t.Product != Product:
		return t, fmt.Errorf("audit table: product %q, want %q", t.Product, Product)
	case len(t.Actions) == 0:
		return t, fmt.Errorf("audit table: no actions")
	}
	for _, name := range []string{"source", "ident"} {
		if _, err := regexp.Compile(t.Types[name]); err != nil || t.Types[name] == "" {
			return t, fmt.Errorf("audit table: the type %q has no valid pattern", name)
		}
	}
	seen := map[string]bool{}
	for _, a := range t.Actions {
		bad := func(what string) error { return fmt.Errorf("audit table: the action %q: %s", a.Name, what) }
		if a.Name == "" || seen[a.Name] {
			return t, bad("no name, or twice in the table")
		}
		seen[a.Name] = true
		if a.Actor == "" || a.Class == 0 || len(a.Outcomes) == 0 {
			return t, bad("needs an actor, a class and its outcomes")
		}
		if a.Activity.ID == 99 && a.Activity.Name == "" {
			return t, bad("activity 99 needs its name")
		}
		if !emitCalls[a.Emit] {
			return t, bad("emit is required or best-effort")
		}
		if len(a.Meters) > 0 && a.Emit != "required" {
			return t, bad("a metered action is emitted with the required call")
		}
		if (a.Class == classEntityManagement) != (len(a.Entity) > 0) {
			return t, bad("an Entity Management action names its entity, and no other does")
		}
		for _, o := range a.Outcomes {
			if o != "success" && o != "failure" {
				return t, bad("an outcome is success or failure")
			}
		}
		for f, d := range a.Fields {
			if !fieldTypes[d.Type] {
				return t, bad(fmt.Sprintf("the field %q has the unknown type %q", f, d.Type))
			}
			if f == "lost" {
				return t, bad("lost is the emitter's own field")
			}
		}
	}
	return t, nil
}

func status(word string) emitter.Status {
	if word == "failure" {
		return emitter.StatusFailure
	}
	return emitter.StatusSuccess
}

// row is the emitter's row of an action of the table.
func (a actionDoc) row() emitter.Row {
	r := emitter.Row{Name: a.Name, Component: a.Actor, Class: a.Class,
		Activities: []emitter.Activity{{ID: a.Activity.ID, Name: a.Activity.Name}}}
	for _, o := range a.Outcomes {
		r.Outcomes = append(r.Outcomes, status(o))
	}
	for _, m := range a.Meters {
		r.Meters = append(r.Meters, m.meter())
	}
	return r
}

func (m meterDoc) meter() emitter.Meter {
	out := emitter.Meter{Name: m.Name, Unit: m.Unit, Kind: emitter.MeterKind(m.Kind), Combine: m.Combine, Retired: m.Retired}
	for _, o := range m.Outcomes {
		out.Outcomes = append(out.Outcomes, status(o))
	}
	return out
}

func actionOf(name string) actionDoc {
	for _, a := range parsed.Actions {
		if a.Name == name {
			return a
		}
	}
	panic("audit: no action " + name)
}

// action is the emitter's action of a row of the table.
func action(name string) emitter.Action {
	a := actionOf(name)
	return emitter.Action{Name: a.Name, ClassUID: a.Class, ActivityID: a.Activity.ID, ActivityName: a.Activity.Name}
}

const (
	draft2020 = "https://json-schema.org/draft/2020-12/schema"
	maxSafe   = 1<<53 - 1
)

// defs are the shared definitions: the value types the table uses, and the note of lost facts.
func defs() map[string]any {
	return map[string]any{
		"text":   map[string]any{"type": "string", "minLength": 1, "maxLength": emitter.StringMax},
		"reason": map[string]any{"type": "string", "pattern": `^[A-Za-z][A-Za-z0-9_.:\-]{0,63}$`},
		"source": map[string]any{"type": "string", "pattern": parsed.Types["source"]},
		"ident":  map[string]any{"type": "string", "pattern": parsed.Types["ident"]},
		"uint":   map[string]any{"type": "integer", "minimum": 0, "maximum": maxSafe},
		"lost": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"process", "since", "total"},
			"properties": map[string]any{
				"process": map[string]any{"type": "string", "pattern": `^[0-9a-f]{16}$`},
				"since":   map[string]any{"type": "integer", "minimum": 0, "maximum": maxSafe},
				"total":   map[string]any{"type": "integer", "minimum": 1, "maximum": maxSafe},
			}},
	}
}

func ref(name string) map[string]any {
	return map[string]any{"$ref": emitter.DefsName + "#/$defs/" + name}
}

func fieldSchema(typ string) map[string]any {
	if typ == "bool" {
		return map[string]any{"type": "boolean"}
	}
	return ref(typ)
}

// schema is the JSON Schema of the records of one action: the action, its class, activity and outcomes, the product, the
// members its class requires that the emitter fills from the component's own words, and a closed product object.
func (a actionDoc) schema() map[string]any {
	outcomes := []any{}
	for _, o := range a.Outcomes {
		outcomes = append(outcomes, int(status(o)))
	}
	object := map[string]any{"lost": ref("lost")}
	need := []string{}
	for _, f := range slices.Sorted(maps.Keys(a.Fields)) {
		object[f] = fieldSchema(a.Fields[f].Type)
		if a.Fields[f].Required {
			need = append(need, f)
		}
	}
	props := map[string]any{
		"metadata": map[string]any{"type": "object", "required": []string{"event_code", "product"}, "properties": map[string]any{
			"event_code": map[string]any{"const": a.Name},
			"product": map[string]any{"type": "object", "required": []string{"name", "version"}, "properties": map[string]any{
				"name": map[string]any{"const": Product}, "version": ref("text"),
			}},
		}},
		"class_uid":   map[string]any{"const": a.Class},
		"activity_id": map[string]any{"const": a.Activity.ID},
		"status_id":   map[string]any{"enum": outcomes},
		"status_code": ref("reason"),
		"unmapped": map[string]any{"type": "object", "additionalProperties": false, "required": []string{Product},
			"properties": map[string]any{Product: map[string]any{
				"type": "object", "additionalProperties": false, "required": need, "properties": object,
			}}},
	}
	top := []string{"metadata", "class_uid", "activity_id", "status_id"}
	if len(need) > 0 {
		top = append(top, "unmapped")
	}
	switch a.Class {
	case classEntityManagement:
		// The link the action changed: its key, never its long URL.
		props["entity"] = map[string]any{"type": "object", "required": []string{"type", "uid"}, "properties": map[string]any{
			"type": map[string]any{"const": "link"}, "uid": ref("ident"),
		}}
		top = append(top, "entity")
	case classAPIActivity:
		// The caller the transport named, and the operation: both the component's own words.
		props["src_endpoint"] = map[string]any{"type": "object", "required": []string{"name"}, "properties": map[string]any{
			"name": ref("source"),
		}}
		props["api"] = map[string]any{"type": "object", "required": []string{"operation"}, "properties": map[string]any{
			"operation": ref("source"),
		}}
		top = append(top, "src_endpoint", "api")
	}
	return map[string]any{"$schema": draft2020, "title": Product + " " + a.Name, "type": "object", "required": top, "properties": props}
}

// Schemas are the schema documents of the table, by file name: the shared definitions and one document for each action.
func Schemas() map[string]string {
	out := map[string]string{emitter.DefsName: mustJSON(map[string]any{"$schema": draft2020, "$defs": defs()})}
	for _, a := range parsed.Actions {
		out[a.Name+".schema.json"] = mustJSON(a.schema())
	}
	return out
}

// Table is the action table with its schemas, for the emitter.
func Table() (*emitter.Table, error) {
	rows := make([]emitter.Row, 0, len(parsed.Actions))
	for _, a := range parsed.Actions {
		rows = append(rows, a.row())
	}
	return emitter.NewTable(rows, Schemas())
}

func mustJSON(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		panic(err) // maps of strings, numbers and lists always encode
	}
	return string(b) + "\n"
}
