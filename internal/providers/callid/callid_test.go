package callid

import (
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/deLiseLINO/prism/internal/canon"
)

func pairs(ids ...canon.CallID) []canon.Item {
	var items []canon.Item
	for _, id := range ids {
		items = append(items,
			canon.FunctionCall{CallID: id, Name: "read"},
			canon.FunctionOutput{CallID: id},
			canon.CustomToolCall{CallID: "c" + id, Name: "apply_patch"},
			canon.CustomToolOutput{CallID: "c" + id})
	}
	return items
}

func callID(item canon.Item) canon.CallID {
	switch v := item.(type) {
	case canon.FunctionCall:
		return v.CallID
	case canon.FunctionOutput:
		return v.CallID
	case canon.CustomToolCall:
		return v.CallID
	case canon.CustomToolOutput:
		return v.CallID
	}
	return ""
}

func TestClaudeGetsValidDistinctPairedIDs(t *testing.T) {
	long := canon.CallID(strings.Repeat("a", 70))
	input := pairs("Read:0", "Read_0", "Read.0", "Read:1", ":::", "чтение", long, long+"b", long[:63], "toolu_01AbC-9")
	before := append([]canon.Item(nil), input...)
	got := ForModel("vendor/Claude-Opus-5-6", input)

	valid := regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
	seen := map[canon.CallID]canon.CallID{}
	for i := 0; i < len(got); i += 2 {
		was, call, result := callID(input[i]), callID(got[i]), callID(got[i+1])
		if call != result {
			t.Errorf("%q: call is %q, result is %q", was, call, result)
		}
		if !valid.MatchString(string(call)) {
			t.Errorf("%q became %q, which is not valid", was, call)
		}
		if other, taken := seen[call]; taken {
			t.Errorf("%q and %q both became %q", other, was, call)
		}
		seen[call] = was
		if valid.MatchString(string(was)) && call != was {
			t.Errorf("valid id %q was rewritten to %q", was, call)
		}
	}
	if !reflect.DeepEqual(input, before) {
		t.Error("the caller's items were changed")
	}
}

func TestOtherModelsKeepTheirIDs(t *testing.T) {
	input := pairs("Read:0", "functions.read:1")
	if got := ForModel("moonshotai/kimi-k3.1-pro", input); !reflect.DeepEqual(got, input) {
		t.Errorf("ids were rewritten: %+v", got)
	}
}
