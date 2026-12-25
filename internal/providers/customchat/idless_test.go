package customchat

import (
	"strings"
	"testing"
)

// Gateways that omit ids and reuse index 0 for every call announce each call by
// its function name; a second name starts a second call.
func TestStreamIdlessCallsReusingIndexStaySeparate(t *testing.T) {
	calls := finishedCalls(t, frames(
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"f","arguments":"{\"a\":1}"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"g","arguments":"{\"b\":2}"}}]}}]}`,
		finishToolCalls))
	if len(calls) != 2 || calls[0].Name != "f" || string(calls[0].Arguments) != `{"a":1}` || calls[1].Name != "g" || string(calls[1].Arguments) != `{"b":2}` {
		t.Fatalf("calls = %+v", calls)
	}
}

// Some upstreams repeat the function name in every chunk without an id and end
// with a chunk that has no arguments. It is one call.
func TestStreamRepeatedNameIsOneCall(t *testing.T) {
	for name, head := range map[string]string{
		"id in the first chunk": `"index":0,"id":"c1",`,
		"no id at all":          `"index":0,`,
		"no index":              ``,
	} {
		t.Run(name, func(t *testing.T) {
			rest := strings.Replace(head, `"id":"c1",`, "", 1)
			calls := finishedCalls(t, frames(
				`{"choices":[{"delta":{"tool_calls":[{`+head+`"function":{"name":"f","arguments":"{\"a\":"}}]}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{`+rest+`"function":{"name":"f","arguments":"1}"}}]}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{`+rest+`"function":{"name":"f","arguments":""}}]},"finish_reason":"tool_calls"}]}`))
			if len(calls) != 1 || string(calls[0].Arguments) != `{"a":1}` {
				t.Fatalf("calls = %+v", calls)
			}
		})
	}
}

// The same empty chunk is the head of a second call when arguments follow it.
func TestStreamRepeatedNameFollowedByArgumentsIsASecondCall(t *testing.T) {
	calls := finishedCalls(t, frames(
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"f","arguments":"{\"a\":1}"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"f","arguments":""}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"a\":"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"2}"}}]}}]}`,
		finishToolCalls))
	if len(calls) != 2 || string(calls[0].Arguments) != `{"a":1}` || calls[1].Name != "f" || string(calls[1].Arguments) != `{"a":2}` {
		t.Fatalf("calls = %+v", calls)
	}
}
