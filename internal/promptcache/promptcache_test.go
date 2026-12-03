package promptcache

import (
	"testing"

	"github.com/deLiseLINO/prism/internal/canon"
)

func text(s string, h canon.CacheHint) canon.TextContent { return canon.TextContent{Text: s, Cache: h} }

func message(role canon.Role, s string, h canon.CacheHint) canon.Message {
	return canon.Message{Role: role, Content: []canon.Content{text(s, h)}}
}

func last(contents []canon.Content) canon.CacheHint {
	switch c := contents[len(contents)-1].(type) {
	case canon.TextContent:
		return c.Cache
	case canon.ImageContent:
		return c.Cache
	}
	return canon.CacheNone
}

func count(req canon.Request) int { return marked(slotsOf(&req)) }

// A tool-using chat turn: system, user, tool call, tool result, user.
func agentTurn() canon.Request {
	return canon.Request{
		Tools: []canon.Tool{canon.FunctionTool{Name: "a"}, canon.FunctionTool{Name: "b"}},
		Input: []canon.Item{
			message(canon.RoleSystem, "rules", canon.CacheNone),
			message(canon.RoleUser, "first", canon.CacheNone),
			canon.FunctionCall{CallID: "c1", Name: "a"},
			canon.FunctionOutput{CallID: "c1", Output: []canon.Content{text("result", canon.CacheNone)}},
			message(canon.RoleUser, "second", canon.CacheNone),
		},
	}
}

func TestPlaceMarksToolsSystemAndLatestTurns(t *testing.T) {
	req := agentTurn()
	Prepare(&req)
	got := Place(req)
	if got.Tools[0].(canon.FunctionTool).Cache != canon.CacheNone || got.Tools[1].(canon.FunctionTool).Cache != canon.CacheDefault {
		t.Fatalf("tools = %+v, want only the last marked", got.Tools)
	}
	in := got.Input
	if last(in[0].(canon.Message).Content) != canon.CacheDefault || last(in[1].(canon.Message).Content) != canon.CacheDefault ||
		last(in[4].(canon.Message).Content) != canon.CacheDefault || in[3].(canon.FunctionOutput).Cache != canon.CacheNone {
		t.Fatalf("input = %+v, want system, previous user and latest message marked", in)
	}
	if n := count(got); n != 4 || got.Cache != canon.CacheNone {
		t.Fatalf("marks = %d, request-level %v; want 4 block marks and no request-level mark", n, got.Cache)
	}
	// Place works on a copy: the request other targets receive keeps none.
	if n := count(req); n != 0 {
		t.Fatalf("Place marked the shared request: %d marks", n)
	}
}

func TestPlaceMarksALatestToolResult(t *testing.T) {
	req := canon.Request{
		Instructions: []canon.Content{text("rules", canon.CacheNone)},
		Input: []canon.Item{
			canon.FunctionCall{CallID: "c1", Name: "a"},
			canon.FunctionOutput{CallID: "c1", Output: []canon.Content{text("result", canon.CacheNone)}},
		},
	}
	Prepare(&req)
	got := Place(req)
	if last(got.Instructions) != canon.CacheDefault || got.Input[1].(canon.FunctionOutput).Cache != canon.CacheDefault {
		t.Fatalf("request = %+v, want instructions and the tool result marked", got)
	}
}

func TestPrepareFollowsTheClientsOptions(t *testing.T) {
	// A request lifetime of 12h lengthens the implicit marks.
	req := canon.Request{PromptCache: canon.PromptCacheOptions{TTL: canon.Cache1h}, Input: []canon.Item{message(canon.RoleUser, "hi", canon.CacheNone)}}
	Prepare(&req)
	if got := Place(req); last(got.Input[0].(canon.Message).Content) != canon.Cache1h {
		t.Fatalf("12h request = %+v, want a 1h mark", got.Input)
	}

	// Explicit mode keeps only the client's marks; a mark without a ttl takes
	// the request's.
	req = canon.Request{
		PromptCache: canon.PromptCacheOptions{Explicit: true, TTL: canon.Cache5m},
		Input: []canon.Item{
			message(canon.RoleDeveloper, "rules", canon.Cache1h),
			canon.Message{Role: canon.RoleUser, Content: []canon.Content{text("context", canon.CacheDefault), text("question", canon.CacheNone)}},
		},
	}
	Prepare(&req)
	got := Place(req)
	user := got.Input[1].(canon.Message).Content
	if got.PromptCache.Implicit || last(got.Input[0].(canon.Message).Content) != canon.Cache1h ||
		user[0].(canon.TextContent).Cache != canon.Cache5m || last(user) != canon.CacheNone || count(got) != 2 {
		t.Fatalf("explicit request = %+v, want only the two client marks", got.Input)
	}

	// A request Prepare never saw is left alone.
	req = agentTurn()
	if got := Place(req); count(got) != 0 {
		t.Fatalf("unprepared request got %d marks", count(got))
	}
}

// Anthropic rejects more than four marks and a 1h mark after a shorter one.
func TestPrepareKeepsAnthropicLimits(t *testing.T) {
	req := canon.Request{
		PromptCache:  canon.PromptCacheOptions{Explicit: true},
		Instructions: []canon.Content{text("rules", canon.CacheDefault)},
		Input: []canon.Item{
			message(canon.RoleUser, "a", canon.CacheDefault), message(canon.RoleUser, "b", canon.CacheDefault),
			message(canon.RoleUser, "c", canon.CacheDefault), message(canon.RoleUser, "d", canon.CacheDefault),
		},
	}
	Prepare(&req)
	if n := count(req); n != 4 || last(req.Instructions) == canon.CacheNone || last(req.Input[0].(canon.Message).Content) != canon.CacheNone {
		t.Fatalf("marks = %d, instructions %v, first message %v; want 4 with the first message dropped",
			n, last(req.Instructions), last(req.Input[0].(canon.Message).Content))
	}

	req = canon.Request{
		Instructions: []canon.Content{text("rules", canon.CacheNone)},
		Input:        []canon.Item{message(canon.RoleUser, "question", canon.Cache1h)},
	}
	Prepare(&req)
	got := Place(req)
	if last(got.Instructions) != canon.CacheDefault || last(got.Input[0].(canon.Message).Content) != canon.Cache5m {
		t.Fatalf("instructions %v, message %v; want default then 5m", last(got.Instructions), last(got.Input[0].(canon.Message).Content))
	}
}
