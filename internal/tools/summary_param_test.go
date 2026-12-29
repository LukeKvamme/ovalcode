package tools

import (
	"encoding/json"
	"testing"
)

func TestDefinitionsInjectOptionalSummaryParam(t *testing.T) {
	reg := NewRegistry(nil)
	if err := RegisterBuiltins(reg); err != nil {
		t.Fatal(err)
	}
	defs := reg.Definitions()
	if len(defs) == 0 {
		t.Fatal("expected registered tool definitions")
	}
	for _, def := range defs {
		var schema map[string]any
		if err := json.Unmarshal(def.Parameters, &schema); err != nil {
			t.Fatalf("%s: invalid schema JSON: %v", def.Name, err)
		}
		props, ok := schema["properties"].(map[string]any)
		if !ok {
			t.Fatalf("%s: expected properties object", def.Name)
		}
		sum, ok := props["summary"].(map[string]any)
		if !ok || sum["type"] != "string" {
			t.Fatalf("%s: expected optional string summary property, got %+v", def.Name, props["summary"])
		}
		if req, ok := schema["required"].([]any); ok {
			for _, r := range req {
				if r == "summary" {
					t.Fatalf("%s: summary must remain optional", def.Name)
				}
			}
		}
	}
}
