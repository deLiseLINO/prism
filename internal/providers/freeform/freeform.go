// Package freeform carries custom (freeform) tools over wires that only know
// function tools: the tool is declared as a function with one string argument,
// "input", and the model's arguments are turned back into the raw input.
package freeform

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/wirejson"
)

const (
	applyPatch            = "apply_patch"
	applyPatchDescription = "Raw tool input. For apply_patch, begin exactly with `*** Begin Patch` (no trailing `***`), then use its standard patch envelope."
	genericDescription    = "Raw freeform input for this tool."
)

// Names is the set of custom tools a request declares.
type Names map[canon.ToolName]struct{}

func NamesOf(tools []canon.Tool) Names {
	var names Names
	for _, t := range tools {
		if def, ok := t.(canon.CustomToolDef); ok {
			if names == nil {
				names = make(Names)
			}
			names[def.Name] = struct{}{}
		}
	}
	return names
}

func (n Names) Has(name canon.ToolName) bool {
	_, ok := n[name]
	return ok
}

type inputProperty struct {
	Type        string `json:"type"`
	Description string `json:"description"`
}

type inputSchema struct {
	Type       string                   `json:"type"`
	Properties map[string]inputProperty `json:"properties"`
	Required   []string                 `json:"required"`
}

// Schema is the parameters schema of the function that stands for a tool.
func Schema(tool canon.ToolName) (json.RawMessage, error) {
	desc := genericDescription
	if tool == applyPatch {
		desc = applyPatchDescription
	}
	return wirejson.Marshal(inputSchema{
		Type:       "object",
		Properties: map[string]inputProperty{"input": {Type: "string", Description: desc}},
		Required:   []string{"input"},
	})
}

// Codex says this about a tool it takes as raw text. Behind a function it
// contradicts the schema.
const noWrapping = "This is a FREEFORM tool, so do not wrap the patch in JSON."

// Description describes the function that stands for a tool. The function's
// schema cannot carry the tool's grammar, so the text does.
func Description(tool canon.CustomToolDef) string {
	text := strings.TrimSpace(strings.ReplaceAll(tool.Description, noWrapping, ""))
	if tool.Grammar == nil || tool.Grammar.Definition == "" {
		return text
	}
	rules := "The \"input\" string must match this " + tool.Grammar.Syntax + " grammar:\n" + tool.Grammar.Definition
	if text == "" {
		return rules
	}
	return text + "\n\n" + rules
}

// Arguments wraps a raw input into the function's arguments.
func Arguments(input string) (json.RawMessage, error) {
	return wirejson.Marshal(struct {
		Input string `json:"input"`
	}{input})
}

var (
	fallbackKeys = map[canon.ToolName][]string{
		"exec":     {"code", "script", "js", "javascript", "command", "cmd", "content"},
		applyPatch: {"patch", "content"},
	}
	outerCodeFence     = regexp.MustCompile("(?s)^```[^\\r\\n]*\\r?\\n(.*?)\\r?\\n```$")
	patchEnvelope      = regexp.MustCompile(`(?s)^(\*\*\* Begin Patch(?: \*\*\*)?)(\r?\n)(.*)(\r?\n)(\*\*\* End Patch(?: \*\*\*)?)(\r?\n)?$`)
	patchOperationLine = regexp.MustCompile(`(?m)^\*\*\* (?:Add|Update|Delete) File: [^\r\n]+$`)
	fenceTargets       = map[canon.ToolName]struct{}{"exec": {}, applyPatch: {}}
)

// Input returns the raw input held in the arguments a model wrote for tool.
func Input(arguments string, tool canon.ToolName) string {
	input := unwrap(arguments, tool)
	if tool == applyPatch {
		return normalizePatchDelimiters(input)
	}
	return input
}

func unwrap(arguments string, tool canon.ToolName) string {
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(arguments), &fields) != nil || fields == nil {
		return stripOuterCodeFence(arguments, tool)
	}
	if len(fields) == 0 {
		return ""
	}
	if raw, ok := fields["input"]; ok {
		var value string
		if json.Unmarshal(raw, &value) != nil {
			return arguments
		}
		return stripOuterCodeFence(value, tool)
	}
	if value, ok := singleStringAlternate(fields, tool); ok {
		return stripOuterCodeFence(value, tool)
	}
	return stripOuterCodeFence(arguments, tool)
}

func stripOuterCodeFence(text string, tool canon.ToolName) string {
	if _, ok := fenceTargets[tool]; !ok {
		return text
	}
	if m := outerCodeFence.FindStringSubmatch(strings.TrimSpace(text)); m != nil {
		return m[1]
	}
	return text
}

func normalizePatchDelimiters(text string) string {
	m := patchEnvelope.FindStringSubmatch(text)
	if m == nil || !patchOperationLine.MatchString(m[3]) {
		return text
	}
	if m[1] == "*** Begin Patch" && m[5] == "*** End Patch" {
		return text
	}
	return "*** Begin Patch" + m[2] + m[3] + m[4] + "*** End Patch" + m[6]
}

func singleStringAlternate(fields map[string]json.RawMessage, tool canon.ToolName) (string, bool) {
	var found string
	count := 0
	for _, key := range fallbackKeys[tool] {
		raw, ok := fields[key]
		if !ok {
			continue
		}
		var value string
		if json.Unmarshal(raw, &value) != nil {
			continue
		}
		found = value
		count++
	}
	return found, count == 1
}
