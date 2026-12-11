package model

import (
	"encoding/json"
	"slices"
	"testing"

	"charm.land/fantasy"
)

func TestAnthropicSchemaStripsTopLevelCombinators(t *testing.T) {
	t.Parallel()

	t.Run("oneOf_preserves_top_properties_and_nested_anyOf", func(t *testing.T) {
		raw := json.RawMessage(fixture(t, "schema.json"))
		adapted, err := declarationSchema(fantasy.Call{}, "read", raw, "anthropic")
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := json.Unmarshal(adapted, &doc); err != nil {
			t.Fatal(err)
		}
		for _, forbidden := range []string{"oneOf", "allOf", "anyOf"} {
			if _, exists := doc[forbidden]; exists {
				t.Fatalf("top-level %s leaked into Anthropic schema: %s", forbidden, adapted)
			}
		}
		props := doc["properties"].(map[string]any)
		action := props["action"].(map[string]any)
		if action["type"] != "string" || action["const"] != nil {
			t.Fatalf("top-level action property was clobbered by oneOf branch: %+v", action)
		}
		defs := doc["$defs"].(map[string]any)
		opts := defs["Options"].(map[string]any)["properties"].(map[string]any)
		timeout := opts["timeout"].(map[string]any)
		if _, ok := timeout["anyOf"]; !ok {
			t.Fatalf("nested $defs anyOf should be preserved: %s", adapted)
		}
	})

	t.Run("allOf_merges_unconditional_and_skips_conditional_if_then", func(t *testing.T) {
		raw := json.RawMessage(`{
			"type": "object",
			"properties": {"action": {"type": "string", "enum": ["create", "delete"]}},
			"required": ["action"],
			"allOf": [
				{"if": {"properties": {"action": {"const": "create"}}}, "then": {"required": ["title"]}},
				{"properties": {"extra": {"type": "string"}}, "required": ["extra"]}
			]
		}`)
		adapted, err := declarationSchema(fantasy.Call{}, "reminders", raw, "anthropic")
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Type       string         `json:"type"`
			Properties map[string]any `json:"properties"`
			Required   []string       `json:"required"`
			AllOf      any            `json:"allOf"`
		}
		if err := json.Unmarshal(adapted, &doc); err != nil {
			t.Fatal(err)
		}
		if doc.AllOf != nil {
			t.Fatalf("top-level allOf not stripped: %s", adapted)
		}
		if _, ok := doc.Properties["extra"]; !ok {
			t.Fatalf("unconditional allOf property not merged: %s", adapted)
		}
		if !slices.Equal(doc.Required, []string{"action", "extra"}) {
			t.Fatalf("required = %v, want [action extra] (conditional title must not be hoisted)", doc.Required)
		}
	})

	t.Run("anyOf_merges_variant_properties_and_ensures_object_type", func(t *testing.T) {
		raw := json.RawMessage(`{
			"anyOf": [
				{"properties": {"project": {"type": "string"}}, "required": ["project"]},
				{"properties": {"repair_item": {"type": "integer"}}, "required": ["repair_item"]}
			]
		}`)
		adapted, err := declarationSchema(fantasy.Call{}, "dispatch", raw, "anthropic")
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Type       string         `json:"type"`
			Properties map[string]any `json:"properties"`
			AnyOf      any            `json:"anyOf"`
		}
		if err := json.Unmarshal(adapted, &doc); err != nil {
			t.Fatal(err)
		}
		if doc.Type != "object" || doc.AnyOf != nil {
			t.Fatalf("unexpected Anthropic anyOf adaptation: %s", adapted)
		}
		if _, ok := doc.Properties["project"]; !ok {
			t.Fatalf("missing merged project property: %s", adapted)
		}
		if _, ok := doc.Properties["repair_item"]; !ok {
			t.Fatalf("missing merged repair_item property: %s", adapted)
		}
	})
}
