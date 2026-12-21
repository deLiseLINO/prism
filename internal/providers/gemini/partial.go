package gemini

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// PartialArg is one part of a call's arguments when the model streams them
// (FunctionCallingConfig.StreamFunctionCallArguments): a value at a JSON path,
// a string in several parts under one path. A path ending in "{}" or "[]"
// marks an object or array at that path, empty unless members follow.
type PartialArg struct {
	JSONPath     string          `json:"jsonPath"`
	StringValue  *string         `json:"stringValue"`
	NumberValue  json.RawMessage `json:"numberValue"`
	BoolValue    *bool           `json:"boolValue"`
	NullValue    json.RawMessage `json:"nullValue"`
	WillContinue bool            `json:"willContinue"`
}

// pathStep is one step of a JSON path: an object member name or an array index.
type pathStep struct {
	name  string
	index int
	array bool
}

// container is an open object (its member names so far) or array (its length so far).
type container struct {
	array  bool
	names  map[string]struct{}
	length int
}

// ArgsWriter turns streamed partial arguments into the arguments JSON text in
// the order the model writes them. Everything it has returned is always a
// prefix of the final arguments object, so a client can show a long file grow
// while the call is still being written.
type ArgsWriter struct {
	open       []container // the arguments object first
	path       []pathStep  // path[i] is the member of open[i] that open[i+1] is
	openString string      // jsonPath of the string still being written
	out        []byte
}

func NewArgsWriter() *ArgsWriter {
	return &ArgsWriter{open: []container{{names: map[string]struct{}{}}}, out: []byte{'{'}}
}

// Push applies one part and returns the JSON text it appends. It fails when
// the path is malformed or does not continue the arguments in order: a member
// written twice or an array index skipped.
func (w *ArgsWriter) Push(arg PartialArg) ([]byte, error) {
	if arg.JSONPath == "" {
		return w.take(), nil
	}
	if arg.StringValue == nil || arg.JSONPath != w.openString {
		ok, err := w.apply(arg)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("streamed argument %s does not continue the arguments in order", arg.JSONPath)
		}
	}
	if arg.StringValue != nil {
		w.out = appendStringBody(w.out, *arg.StringValue)
	}
	return w.take(), nil
}

// Finish closes the open string and every open container and returns the
// closing text.
func (w *ArgsWriter) Finish() []byte {
	w.closeString()
	for len(w.path) > 0 {
		w.closeContainer()
	}
	w.out = append(w.out, '}')
	return w.take()
}

func (w *ArgsWriter) apply(arg PartialArg) (bool, error) {
	steps, marker, err := parseJSONPath(arg.JSONPath)
	if err != nil {
		return false, err
	}
	if marker != 0 {
		return w.declare(steps, marker == '['), nil
	}
	var value []byte
	switch {
	case arg.StringValue != nil:
		value = []byte{'"'}
	case len(arg.NumberValue) > 0:
		n := bytes.TrimSpace(arg.NumberValue)
		var f json.Number
		if json.Unmarshal(n, &f) != nil || len(n) == 0 || n[0] == '"' {
			return false, fmt.Errorf("streamed argument %s has a malformed number %s", arg.JSONPath, n)
		}
		value = n
	case arg.BoolValue != nil:
		value = strconv.AppendBool(nil, *arg.BoolValue)
	case len(arg.NullValue) > 0:
		value = []byte("null")
	default:
		// A part without a value ends a string written in parts; the
		// string closes when the next path arrives.
		return true, nil
	}
	if len(steps) == 0 {
		return false, nil
	}
	name := steps[len(steps)-1]
	if !w.seek(steps[:len(steps)-1], name) || !w.member(name) {
		return false, nil
	}
	w.out = append(w.out, value...)
	if arg.StringValue != nil {
		w.openString = arg.JSONPath
	}
	return true, nil
}

// declare applies an object or array marker: it opens the container unless
// it is already written.
func (w *ArgsWriter) declare(steps []pathStep, array bool) bool {
	if len(steps) <= len(w.path) && samePrefix(steps, w.path) {
		return true
	}
	name := steps[len(steps)-1]
	if !w.seek(steps[:len(steps)-1], name) {
		return false
	}
	top := &w.open[len(w.open)-1]
	if top.array {
		if name.array && name.index < top.length {
			return true
		}
	} else if _, written := top.names[name.name]; written && !name.array {
		return true
	}
	if !w.member(name) {
		return false
	}
	w.openContainer(name, array)
	return true
}

// seek makes parents the open container chain: it closes the containers
// parents leaves and opens the ones it enters. child, the member about to be
// written, decides the kind of the innermost one.
func (w *ArgsWriter) seek(parents []pathStep, child pathStep) bool {
	w.closeString()
	shared := 0
	for shared < len(parents) && shared < len(w.path) && parents[shared] == w.path[shared] {
		shared++
	}
	for len(w.path) > shared {
		w.closeContainer()
	}
	for i := shared; i < len(parents); i++ {
		if !w.member(parents[i]) {
			return false
		}
		next := child
		if i+1 < len(parents) {
			next = parents[i+1]
		}
		w.openContainer(parents[i], next.array)
	}
	return true
}

// member writes the separator and name of a new member of the innermost container.
func (w *ArgsWriter) member(step pathStep) bool {
	top := &w.open[len(w.open)-1]
	if !top.array {
		if step.array {
			return false
		}
		if _, dup := top.names[step.name]; dup {
			return false
		}
		if len(top.names) > 0 {
			w.out = append(w.out, ',')
		}
		top.names[step.name] = struct{}{}
		w.out = appendString(w.out, step.name)
		w.out = append(w.out, ':')
		return true
	}
	if !step.array || step.index != top.length {
		return false
	}
	if top.length > 0 {
		w.out = append(w.out, ',')
	}
	top.length++
	return true
}

func (w *ArgsWriter) openContainer(step pathStep, array bool) {
	if array {
		w.out = append(w.out, '[')
		w.open = append(w.open, container{array: true})
	} else {
		w.out = append(w.out, '{')
		w.open = append(w.open, container{names: map[string]struct{}{}})
	}
	w.path = append(w.path, step)
}

func (w *ArgsWriter) closeContainer() {
	if w.open[len(w.open)-1].array {
		w.out = append(w.out, ']')
	} else {
		w.out = append(w.out, '}')
	}
	w.open = w.open[:len(w.open)-1]
	w.path = w.path[:len(w.path)-1]
}

func (w *ArgsWriter) closeString() {
	if w.openString == "" {
		return
	}
	w.out = append(w.out, '"')
	w.openString = ""
}

func (w *ArgsWriter) take() []byte {
	out := w.out
	w.out = nil
	return out
}

func samePrefix(a, b []pathStep) bool {
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// pathSegment matches ".name", "[0]", "['name']" and `["name"]` at the start.
var pathSegment = regexp.MustCompile(`^(?:\.([^.\[]+)|\[(\d+)\]|\['((?:[^'\\]|\\.)*)'\]|\["((?:[^"\\]|\\.)*)"\])`)

var pathEscape = regexp.MustCompile(`\\(?:u([0-9a-fA-F]{4})|(.))`)

// parseJSONPath splits a part's jsonPath into steps. A trailing "[]" or "{}"
// comes back as the marker '[' or '{'.
func parseJSONPath(p string) ([]pathStep, byte, error) {
	if !strings.HasPrefix(p, "$") {
		return nil, 0, fmt.Errorf("streamed argument has a malformed path %q", p)
	}
	var marker byte
	if strings.HasSuffix(p, "[]") || strings.HasSuffix(p, "{}") {
		marker = p[len(p)-2]
		p = p[:len(p)-2]
	}
	var steps []pathStep
	for rest := p[1:]; rest != ""; {
		m := pathSegment.FindStringSubmatchIndex(rest)
		if m == nil {
			return nil, 0, fmt.Errorf("streamed argument has a malformed path %q", p)
		}
		switch {
		case m[2] >= 0:
			steps = append(steps, pathStep{name: rest[m[2]:m[3]]})
		case m[4] >= 0:
			n, err := strconv.Atoi(rest[m[4]:m[5]])
			if err != nil {
				return nil, 0, fmt.Errorf("streamed argument has a malformed path %q", p)
			}
			steps = append(steps, pathStep{index: n, array: true})
		case m[6] >= 0:
			steps = append(steps, pathStep{name: unescapePathName(rest[m[6]:m[7]])})
		default:
			steps = append(steps, pathStep{name: unescapePathName(rest[m[8]:m[9]])})
		}
		rest = rest[m[1]:]
	}
	return steps, marker, nil
}

func unescapePathName(s string) string {
	return pathEscape.ReplaceAllStringFunc(s, func(esc string) string {
		if len(esc) == 6 && esc[1] == 'u' {
			n, _ := strconv.ParseUint(esc[2:], 16, 32)
			return string(rune(n))
		}
		switch esc[1] {
		case 'b':
			return "\b"
		case 'f':
			return "\f"
		case 'n':
			return "\n"
		case 'r':
			return "\r"
		case 't':
			return "\t"
		}
		return esc[1:]
	})
}

// appendString appends s as a JSON string literal, leaving <, > and & as is.
func appendString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	dst = appendStringBody(dst, s)
	return append(dst, '"')
}

// appendStringBody appends s as the inside of a JSON string literal.
func appendStringBody(dst []byte, s string) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	b := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	return append(dst, b[1:len(b)-1]...)
}
