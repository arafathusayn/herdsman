package apischema

import (
	"os"
	"strings"
	"testing"
)

func loadGolden(t *testing.T) *Schema {
	t.Helper()
	data, err := os.ReadFile("../testdata/herdr-schema.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	s, err := Load(data)
	if err != nil {
		t.Fatalf("Load(golden): %v", err)
	}
	return s
}

func TestGoldenLoads(t *testing.T) {
	s := loadGolden(t)
	if s.Protocol() != 22 || s.SchemaVersion() != 1 {
		t.Fatalf("protocol=%d schema_version=%d, want 22 and 1", s.Protocol(), s.SchemaVersion())
	}
	for _, name := range []string{"request", "success_response", "error_response", "event", "subscription_event"} {
		if !s.Has(name) {
			t.Errorf("golden schema has no %q schema", name)
		}
	}
}

func TestGoldenLines(t *testing.T) {
	s := loadGolden(t)
	valid := []struct {
		schema, line string
	}{
		{"request", `{"id":"herdsman:1","method":"ping","params":{}}`},
		{"request", `{"id":"herdsman:2","method":"session.snapshot","params":{}}`},
		{"request", `{"id":"herdsman:3","method":"pane.read","params":{"pane_id":"p1","source":"visible"}}`},
		{"request", `{"id":"herdsman:4","method":"events.subscribe","params":{"subscriptions":[{"type":"pane.scroll_changed","pane_id":"p1"}]}}`},
		{"success_response", `{"id":"herdsman:1","result":{"type":"pong","version":"0.9.5","protocol":22}}`},
		{"error_response", `{"id":"herdsman:5","error":{"code":"pane_not_found","message":"pane p1"}}`},
		{"subscription_event", `{"event":"pane.scroll_changed","data":{"pane_id":"p1","workspace_id":"w1","scroll":{"offset_from_bottom":0,"max_offset_from_bottom":0,"viewport_rows":24}}}`},
	}
	for _, c := range valid {
		if err := s.Validate(c.schema, []byte(c.line)); err != nil {
			t.Errorf("%s accepted line failed: %v\n%s", c.schema, err, c.line)
		}
	}
	invalid := []struct {
		name, schema, line, want string
	}{
		{"bad request method type", "request", `{"method":42,"params":{}}`, "oneOf"},
		{"unknown request method", "request", `{"method":"nope","params":{}}`, "oneOf"},
		{"ping missing params", "request", `{"method":"ping"}`, "oneOf"},
		{"pong bad protocol type", "success_response", `{"id":"1","result":{"type":"pong","version":"0.9.5","protocol":"22"}}`, "oneOf"},
		{"error missing code", "error_response", `{"id":"1","error":{"message":"x"}}`, "code"},
		{"subscription negative minimum", "subscription_event", `{"event":"pane.scroll_changed","data":{"pane_id":"p1","workspace_id":"w1","scroll":{"offset_from_bottom":-1,"max_offset_from_bottom":0,"viewport_rows":24}}}`, "minimum"},
		{"subscription unknown kind", "subscription_event", `{"event":"pane.updated","data":{"pane_id":"p1","workspace_id":"w1","scroll":{"offset_from_bottom":0,"max_offset_from_bottom":0,"viewport_rows":24}}}`, "enum"},
		{"event trailing", "event", `{"event":"workspace_focused","data":{}} {}`, "trailing"},
	}
	for _, c := range invalid {
		t.Run(c.name, func(t *testing.T) {
			err := s.Validate(c.schema, []byte(c.line))
			if err == nil {
				t.Fatalf("Validate(%s) accepted invalid line %s", c.schema, c.line)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q does not contain %q", err, c.want)
			}
		})
	}
}

const fixtureSchema = `{
  "protocol": 1,
  "schema_version": 2,
  "schemas": {
    "request": {
      "$schema": "https://json-schema.org/draft/2020-12/schema",
      "$defs": {
        "node": {
          "type": "object",
          "properties": {
            "name": {"type": "string", "pattern": "^[a-z]+$"},
            "next": {"anyOf": [{"$ref": "#/schemas/request/$defs/node"}, {"type": "null"}]}
          },
          "required": ["name"],
          "additionalProperties": false
        }
      },
      "oneOf": [
        {
          "type": "object",
          "properties": {
            "method": {"const": "echo", "type": "string"},
            "params": {
              "type": "object",
              "properties": {
                "n": {"type": ["integer", "null"], "minimum": 0, "maximum": 10},
                "ratio": {"type": "number"},
                "flag": {"type": "boolean"},
                "anything": true
              },
              "required": ["n"],
              "propertyNames": {"pattern": "^[a-z]+$"},
              "maxProperties": 3,
              "additionalProperties": {"type": "string"}
            }
          },
          "required": ["method", "params"]
        },
        {
          "type": "object",
          "properties": {
            "method": {"const": "tree", "type": "string"},
            "params": {"$ref": "#/schemas/request/$defs/node"}
          },
          "required": ["method", "params"]
        }
      ]
    },
    "kind": {"type": "string", "enum": ["a", "b"]},
    "never": false
  }
}`

func loadFixture(t *testing.T) *Schema {
	t.Helper()
	s, err := Load([]byte(fixtureSchema))
	if err != nil {
		t.Fatalf("Load(fixture): %v", err)
	}
	return s
}

func TestFeatureSubset(t *testing.T) {
	s := loadFixture(t)
	valid := []struct{ name, line string }{
		{"echo", `{"method":"echo","params":{"n":1}}`},
		{"echo null n", `{"method":"echo","params":{"n":null,"ratio":1.5,"flag":true}}`},
		{"echo integer float", `{"method":"echo","params":{"n":1.0}}`},
		{"echo bool anything", `{"method":"echo","params":{"n":1,"x":"ok","anything":{"deep":[1,2]}}}`},
		{"tree recursive", `{"method":"tree","params":{"name":"a","next":{"name":"b","next":null}}}`},
		{"enum ok", `"a"`},
	}
	schemas := []string{"request", "request", "request", "request", "request", "kind"}
	for i, c := range valid {
		name := schemas[i]
		if err := s.Validate(name, []byte(c.line)); err != nil {
			t.Errorf("%s (%s) failed: %v", c.name, name, err)
		}
	}
	invalid := []struct{ name, want, line string }{
		{"echo missing n", "required", `{"method":"echo","params":{"ratio":1}}`},
		{"echo fractional integer", "type", `{"method":"echo","params":{"n":1.5}}`},
		{"echo below minimum", "minimum", `{"method":"echo","params":{"n":-1}}`},
		{"echo above maximum", "maximum", `{"method":"echo","params":{"n":11}}`},
		{"echo ratio integer ok type", "type", `{"method":"echo","params":{"n":1,"ratio":"x"}}`},
		{"echo bad additional property", "type", `{"method":"echo","params":{"n":1,"x":1}}`},
		{"echo bad property key", "pattern", `{"method":"echo","params":{"n":1,"X":"x"}}`},
		{"echo max properties", "maxProperties", `{"method":"echo","params":{"n":1,"a":"a","b":"b","c":"c"}}`},
		{"echo bad const", "oneOf", `{"method":"other","params":{"n":1}}`},
		{"tree missing name", "required", `{"method":"tree","params":{"next":null}}`},
		{"tree pattern", "pattern", `{"method":"tree","params":{"name":"A"}}`},
		{"tree recursive fail", "pattern", `{"method":"tree","params":{"name":"a","next":{"name":"B"}}}`},
		{"tree additionalProperties false", "additional", `{"method":"tree","params":{"name":"a","extra":1}}`},
		{"enum fail", "enum", `"c"`},
		{"never", "false", `{}`},
	}
	for _, c := range invalid {
		t.Run(c.name, func(t *testing.T) {
			name := "request"
			if c.name == "enum fail" {
				name = "kind"
			}
			if c.name == "never" {
				name = "never"
			}
			err := s.Validate(name, []byte(c.line))
			if err == nil {
				t.Fatal("accepted invalid line")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q does not contain %q", err, c.want)
			}
		})
	}
}

func TestPropertyNamesAppliesToDeclaredProperties(t *testing.T) {
	s, err := Load([]byte(`{"schemas":{"s":{"type":"object","properties":{"UPPER":{"type":"string"},"lower":{"type":"string"}},"propertyNames":{"pattern":"^[a-z]+$"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Validate("s", []byte(`{"lower":"ok"}`)); err != nil {
		t.Fatalf("valid object: %v", err)
	}
	err = s.Validate("s", []byte(`{"lower":"ok","UPPER":"bad"}`))
	if err == nil {
		t.Fatal("declared property name violating propertyNames was accepted")
	}
	if !strings.Contains(err.Error(), "propertyName") {
		t.Fatalf("error %q does not mention propertyName", err)
	}
}

func TestLoadRejectsUnknownKeywordsAndBadRefs(t *testing.T) {
	cases := map[string]struct{ doc, want string }{
		"unknown keyword": {`{"schemas":{"s":{"type":"string","minLength":1}}}`, "minLength"},
		"unresolved ref":  {`{"schemas":{"s":{"$ref":"#/schemas/s/$defs/nope"}}}`, "nope"},
		"remote ref":      {`{"schemas":{"s":{"$ref":"https://example.invalid/s.json"}}}`, "remote"},
		"bad pattern":     {`{"schemas":{"s":{"type":"string","pattern":"("}}}`, "pattern"},
		"unknown type":    {`{"schemas":{"s":{"type":"blob"}}}`, "type"},
		"bad maxProps":    {`{"schemas":{"s":{"type":"object","maxProperties":-1}}}`, "maxProperties"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Load([]byte(c.doc))
			if err == nil {
				t.Fatal("Load accepted bad schema")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q does not contain %q", err, c.want)
			}
		})
	}
	if _, err := Load([]byte(`{"schemas":{}}`)); err == nil {
		t.Fatal("Load accepted no schemas")
	}
	s := loadFixture(t)
	if err := s.Validate("absent", []byte(`{}`)); err == nil {
		t.Fatal("Validate accepted unknown schema name")
	}
	if err := s.Validate("kind", []byte(`"a" "b"`)); err == nil || !strings.Contains(err.Error(), "trailing") {
		t.Fatalf("trailing data error = %v", err)
	}
	if err := s.Validate("kind", []byte(`"a"`)); err != nil {
		t.Fatalf("kind error = %v", err)
	}
}
