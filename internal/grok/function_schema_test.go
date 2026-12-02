package grok

import (
	"encoding/json"
	"reflect"
	"testing"

	"orchids-api/internal/testutil"
)

func TestBuildFunctionSchemaRetainsConstraintsAndCallerInput(t *testing.T) {
	var schema map[string]any
	const original = `{"type":"object","$defs":{"text":{"type":["string","null"]}},"properties":{"text":{"$ref":"#/$defs/text"}},"additionalProperties":false,"allOf":[{"minProperties":1}],"anyOf":[{"required":["text"]},{"required":["file"]}],"oneOf":[{"maxProperties":1},{"minProperties":2}]}`
	testutil.NoError(t, json.Unmarshal([]byte(original), &schema))
	before, _ := json.Marshal(schema)
	got := normalizeBuildFunctionSchema(schema)
	after, _ := json.Marshal(schema)
	testutil.False(t, string(before) != string(after), "normalization changed caller schema")
	for _, key := range []string{"type", "$defs", "properties", "additionalProperties"} {
		testutil.Falsef(t, !reflect.DeepEqual(got[key], schema[key]), "lost %s", key)
	}
	want := []any{schema["allOf"].([]any)[0], map[string]any{"anyOf": schema["anyOf"]}, map[string]any{"oneOf": schema["oneOf"]}}
	testutil.Falsef(t, !reflect.DeepEqual(got["allOf"], want) || got["anyOf"] != nil || got["oneOf"] != nil, "lost root conjunctions: %#v", got)
	// A non-object union must remain a union; guessing an object type would
	// silently alter a declaration the gateway does not understand.
	var nonObject map[string]any
	json.Unmarshal([]byte(`{"anyOf":[{"type":"object"},{"type":"string"}]}`), &nonObject)
	testutil.True(t, reflect.DeepEqual(normalizeBuildFunctionSchema(nonObject), nonObject), "changed non-object union")
}
