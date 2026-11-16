package tcs

import (
	"strings"
	"testing"
)

func TestLint(t *testing.T) {
	good := Schema{
		"type":     "object",
		"required": []any{"a"},
		"properties": map[string]any{
			"a": map[string]any{"type": "string", "minLength": 1, "maxLength": 9, "enum": []any{"x"}},
			"b": map[string]any{"type": "array", "items": map[string]any{"type": "integer", "minimum": 0}},
			"c": map[string]any{"oneOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "null"}}},
		},
		"additionalProperties": false,
	}
	if errs := Lint(good); len(errs) != 0 {
		t.Errorf("a clean schema has no findings: %v", errs)
	}
	if errs := Lint(Schema{}); len(errs) != 0 {
		t.Errorf("an empty schema is valid: %v", errs)
	}

	cases := []struct {
		name string
		s    Schema
		want string // substring of one finding
	}{
		{"pattern", Schema{"pattern": "^a"}, `$: "pattern" is not supported`},
		{"format", Schema{"format": "email"}, `"format" is not supported`},
		{"$ref", Schema{"$ref": "#/x"}, `"$ref" is not supported`},
		{"allOf", Schema{"allOf": []any{}}, `"allOf" is not supported`},
		{"const", Schema{"const": 1}, `"const" is not supported`},
		{"typo", Schema{"maxLenght": 3}, `unknown keyword "maxLenght"`},
		{"type not a string", Schema{"type": 5}, "type must be a string"},
		{"unknown type", Schema{"type": "float"}, `unknown type "float"`},
		{"nested property", Schema{"properties": map[string]any{"a": map[string]any{"pattern": "x"}}}, `$.a: "pattern"`},
		{"property not an object", Schema{"properties": map[string]any{"a": "string"}}, "$.a: property schema must be an object"},
		{"items", Schema{"items": map[string]any{"format": "uri"}}, `$[]: "format"`},
		{"oneOf not a list", Schema{"oneOf": "x"}, "oneOf must be a non-empty list"},
		{"anyOf empty", Schema{"anyOf": []any{}}, "anyOf must be a non-empty list"},
		{"branch not a schema", Schema{"anyOf": []any{"x"}}, "$/anyOf[0]: branch must be a schema object"},
		{"branch content", Schema{"oneOf": []any{map[string]any{"type": "string"}, map[string]any{"const": 1}}}, `$/oneOf[1]: "const"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			errs := Lint(tc.s)
			for _, e := range errs {
				if strings.Contains(e, tc.want) {
					return
				}
			}
			t.Errorf("want a finding containing %q, got %v", tc.want, errs)
		})
	}

	// Findings come back sorted, so output is stable run to run.
	errs := Lint(Schema{"zzz": 1, "aaa": 2, "type": "nope"})
	if len(errs) != 3 {
		t.Fatalf("%v", errs)
	}
	for i := 1; i < len(errs); i++ {
		if errs[i-1] > errs[i] {
			t.Errorf("not sorted: %v", errs)
		}
	}
}
