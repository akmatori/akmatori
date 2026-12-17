package mcp

import (
	"encoding/json"
	"testing"
)

// Valid JSON Schema that the typed fields of InputSchema cannot hold. Each
// one must decode without an error and encode back unchanged (issue #116).
var richPropertySchemas = map[string]string{
	"type union":       `{"default":null,"description":"Project slug or numeric ID.","type":["string","null"]}`,
	"numeric enum":     `{"enum":[1,2,3],"type":"integer"}`,
	"items type union": `{"items":{"type":["string","null"]},"type":"array"}`,
	"nested object":    `{"properties":{"a":{"type":"string"}},"required":["a"],"type":"object"}`,
	"anyOf":            `{"anyOf":[{"type":"string"},{"type":"null"}],"default":null}`,
	"array of objects": `{"items":{"properties":{"x":{"type":"number"}},"type":"object"},"type":"array"}`,
	"bounds":           `{"maximum":100,"minimum":1,"type":"integer"}`,
}

func TestListToolsResult_KeepsRichSchemasUnchanged(t *testing.T) {
	for name, prop := range richPropertySchemas {
		t.Run(name, func(t *testing.T) {
			schema := `{"additionalProperties":false,"properties":{"p":` + prop + `,"q":{"type":"string"}},"required":["q"],"type":"object"}`
			payload := `{"tools":[{"name":"t","inputSchema":` + schema + `}]}`

			var r ListToolsResult
			if err := json.Unmarshal([]byte(payload), &r); err != nil {
				t.Fatalf("valid tool schema rejected: %v", err)
			}
			got := r.Tools[0].InputSchema

			// The typed fields still hold what fits.
			if got.Type != "object" {
				t.Errorf("Type = %q, want object", got.Type)
			}
			if len(got.Required) != 1 || got.Required[0] != "q" {
				t.Errorf("Required = %v, want [q]", got.Required)
			}
			if got.Properties["q"].Type != "string" {
				t.Errorf("Properties[q].Type = %q, want string", got.Properties["q"].Type)
			}

			out, err := json.Marshal(got)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if !jsonEqual(t, out, []byte(schema)) {
				t.Errorf("schema changed:\n got  %s\n want %s", out, schema)
			}
		})
	}
}

func TestInputSchema_BuiltInSchemaEncodesTypedFields(t *testing.T) {
	s := InputSchema{
		Type:       "object",
		Properties: map[string]Property{"host": {Type: "string", Description: "Host"}},
		Required:   []string{"host"},
	}
	out, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	want := `{"type":"object","properties":{"host":{"type":"string","description":"Host"}},"required":["host"]}`
	if !jsonEqual(t, out, []byte(want)) {
		t.Errorf("got %s, want %s", out, want)
	}
}

func TestInputSchema_EncodesInsideTool(t *testing.T) {
	// MarshalJSON has a value receiver, so the original schema is kept when
	// the schema is a field of a value (Tool, GetToolDetailResult).
	var s InputSchema
	if err := json.Unmarshal([]byte(`{"type":"object","properties":{"p":{"type":["string","null"]}}}`), &s); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	out, err := json.Marshal(GetToolDetailResult{Name: "x.t", InputSchema: s})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var back struct {
		InputSchema map[string]interface{} `json:"input_schema"`
	}
	if err := json.Unmarshal(out, &back); err != nil {
		t.Fatalf("unmarshal detail: %v", err)
	}
	p := back.InputSchema["properties"].(map[string]interface{})["p"].(map[string]interface{})
	if _, ok := p["type"].([]interface{}); !ok {
		t.Errorf("type union lost: %s", out)
	}
}

func TestInputSchema_RejectsMalformedJSON(t *testing.T) {
	var s InputSchema
	if err := s.UnmarshalJSON([]byte(`{"type":`)); err == nil {
		t.Error("expected an error for malformed JSON")
	}
}

func TestInputSchema_NullMissingOrNonObjectSchema(t *testing.T) {
	for _, payload := range []string{
		`{"tools":[{"name":"t","inputSchema":null}]}`,
		`{"tools":[{"name":"t"}]}`,
		`{"tools":[{"name":"t","inputSchema":[]}]}`,
		`{"tools":[{"name":"t","inputSchema":"x"}]}`,
	} {
		var r ListToolsResult
		if err := json.Unmarshal([]byte(payload), &r); err != nil {
			t.Fatalf("%s: %v", payload, err)
		}
		out, err := json.Marshal(r.Tools[0].InputSchema)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if string(out) != `{"type":"object"}` {
			t.Errorf("%s: got %s, want an empty object schema", payload, out)
		}
	}
}

func jsonEqual(t *testing.T, a, b []byte) bool {
	t.Helper()
	var va, vb interface{}
	if err := json.Unmarshal(a, &va); err != nil {
		t.Fatalf("unmarshal %s: %v", a, err)
	}
	if err := json.Unmarshal(b, &vb); err != nil {
		t.Fatalf("unmarshal %s: %v", b, err)
	}
	ja, _ := json.Marshal(va)
	jb, _ := json.Marshal(vb)
	return string(ja) == string(jb)
}
