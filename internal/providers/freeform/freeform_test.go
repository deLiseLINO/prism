package freeform

import (
	"testing"

	"github.com/deLiseLINO/prism/internal/canon"
)

func TestDescriptionCarriesTheGrammar(t *testing.T) {
	const said = "The tool can be used to edit files. This is a FREEFORM tool, so do not wrap the patch in JSON."
	grammar := &canon.ToolGrammar{Syntax: "lark", Definition: "start: begin_patch hunk+ end_patch"}
	const rules = "The \"input\" string must match this lark grammar:\nstart: begin_patch hunk+ end_patch"
	for _, tc := range []struct {
		tool canon.CustomToolDef
		want string
	}{
		{canon.CustomToolDef{Description: said, Grammar: grammar}, "The tool can be used to edit files.\n\n" + rules},
		{canon.CustomToolDef{Description: said}, "The tool can be used to edit files."},
		{canon.CustomToolDef{Grammar: grammar}, rules},
		{canon.CustomToolDef{Description: "Run code.", Grammar: &canon.ToolGrammar{}}, "Run code."},
	} {
		if got := Description(tc.tool); got != tc.want {
			t.Errorf("Description(%+v) = %q, want %q", tc.tool, got, tc.want)
		}
	}
}

func TestInputUnwrapsWhatModelsWrite(t *testing.T) {
	const patch = "*** Begin Patch\n*** Delete File: a\n*** End Patch"
	for _, tc := range []struct {
		tool            canon.ToolName
		arguments, want string
	}{
		{"note", `{"input":"hi"}`, "hi"},
		{"note", `{"input":""}`, ""},
		{"note", `{}`, ""},
		{"note", ``, ""},
		{"note", `{"text":"hi"}`, `{"text":"hi"}`},
		{"apply_patch", `{"patch":"*** Begin Patch ***\n*** Delete File: a\n*** End Patch ***"}`, patch},
		{"exec", "{\"input\":\"```js\\nrun()\\n```\"}", "run()"},
	} {
		if got := Input(tc.arguments, tc.tool); got != tc.want {
			t.Errorf("Input(%s, %s) = %q, want %q", tc.arguments, tc.tool, got, tc.want)
		}
	}
}
