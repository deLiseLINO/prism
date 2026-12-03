// Package promptcache turns an OpenAI-protocol request's prompt caching into
// the per-block cache hints the Anthropic runner sends as cache_control. Marks
// go on blocks rather than on the request, since some Anthropic-compatible
// upstreams reject a request-level mark.
//
// Prepare runs once per request, before routing: it resolves the client's
// explicit marks. Place runs for each Anthropic target that allows automatic
// caching: it adds the implicit marks on a copy, so a failover to another
// target starts from the client's marks again.
package promptcache

import "github.com/deLiseLINO/prism/internal/canon"

// maxBreakpoints is Anthropic's limit of cache_control marks per request.
const maxBreakpoints = 4

// Prepare resolves an OpenAI-protocol request's explicit marks: a mark without
// a ttl takes the request's lifetime, and the marks fit Anthropic's limits. In
// implicit mode it records that Place may add marks.
func Prepare(req *canon.Request) {
	ttl := lifetime(*req)
	slots := slotsOf(req)
	for _, s := range slots {
		if s.get() == canon.CacheDefault {
			s.set(ttl)
		}
	}
	fit(slots)
	req.PromptCache.Implicit = !req.PromptCache.Explicit
}

// Place returns req with implicit marks added within Anthropic's limit of
// four, counting the client's: the last tool, the end of the system prompt,
// the latest message, and the user message before it, which keeps the prefix
// in reach when a long run of tool results pushes it out of Anthropic's
// 20-block lookback. A request Prepare did not mark implicit is returned as is.
func Place(req canon.Request) canon.Request {
	if !req.PromptCache.Implicit {
		return req
	}
	req = clone(req)
	ttl := lifetime(req)
	slots := slotsOf(&req)
	budget := maxBreakpoints - marked(slots)
	mark := func(s *slot) {
		if budget > 0 && s != nil && s.get() == canon.CacheNone {
			s.set(ttl)
			budget--
		}
	}
	mark(lastSlot(slots, partTools))
	mark(lastSlot(slots, partSystem))
	latest, users := false, 0
	for i := len(req.Input) - 1; i >= 0 && budget > 0; i-- {
		item := req.Input[i]
		if isSystem(item) {
			continue
		}
		if !latest {
			if s := itemSlot(&req, i); s != nil {
				latest = true
				mark(s)
			}
		}
		if m, ok := item.(canon.Message); ok && m.Role == canon.RoleUser {
			if users++; users == 2 && len(req.Input) >= 4 {
				mark(itemSlot(&req, i))
				break
			}
		}
	}
	fit(slots)
	return req
}

func lifetime(req canon.Request) canon.CacheHint {
	if req.PromptCache.TTL != canon.CacheNone {
		return req.PromptCache.TTL
	}
	return canon.CacheDefault
}

// fit drops marks beyond Anthropic's limit, messages first, then system, then
// tools, and shortens a 1h mark that follows a shorter one on the wire, as
// Anthropic requires longer lifetimes first.
func fit(slots []slot) {
	excess := marked(slots) - maxBreakpoints
	for _, part := range []part{partMessages, partSystem, partTools} {
		for _, s := range slots {
			if excess <= 0 {
				break
			}
			if s.part == part && s.get() != canon.CacheNone {
				s.set(canon.CacheNone)
				excess--
			}
		}
	}
	short := false
	for _, s := range slots {
		switch h := s.get(); {
		case h == canon.CacheNone:
		case h != canon.Cache1h:
			short = true
		case short:
			s.set(canon.Cache5m)
		}
	}
}

// clone copies the slices Place writes to, so marks it adds stay off the
// request other targets receive.
func clone(req canon.Request) canon.Request {
	req.Tools = append([]canon.Tool(nil), req.Tools...)
	req.Instructions = append([]canon.Content(nil), req.Instructions...)
	req.Input = append([]canon.Item(nil), req.Input...)
	for i, item := range req.Input {
		switch v := item.(type) {
		case canon.Message:
			v.Content = append([]canon.Content(nil), v.Content...)
			req.Input[i] = v
		case canon.FunctionOutput:
			v.Output = append([]canon.Content(nil), v.Output...)
			req.Input[i] = v
		}
	}
	return req
}

// slot is one block that can carry a cache_control mark.
type slot struct {
	get  func() canon.CacheHint
	set  func(canon.CacheHint)
	part part
}

// part is where a block lands on the Anthropic wire.
type part uint8

const (
	partTools part = iota
	partSystem
	partMessages
)

func marked(slots []slot) int {
	n := 0
	for _, s := range slots {
		if s.get() != canon.CacheNone {
			n++
		}
	}
	return n
}

func lastSlot(slots []slot, p part) *slot {
	for i := len(slots) - 1; i >= 0; i-- {
		if slots[i].part == p {
			return &slots[i]
		}
	}
	return nil
}

func isSystem(item canon.Item) bool {
	m, ok := item.(canon.Message)
	return ok && (m.Role == canon.RoleSystem || m.Role == canon.RoleDeveloper)
}

// slotsOf lists req's markable blocks in Anthropic wire order: tools, the
// system prompt (instructions, then system and developer messages), then the
// conversation.
func slotsOf(req *canon.Request) []slot {
	var slots []slot
	for i := range req.Tools {
		if _, ok := req.Tools[i].(canon.FunctionTool); ok {
			slots = append(slots, slot{
				part: partTools,
				get:  func() canon.CacheHint { return req.Tools[i].(canon.FunctionTool).Cache },
				set: func(h canon.CacheHint) {
					t := req.Tools[i].(canon.FunctionTool)
					t.Cache = h
					req.Tools[i] = t
				},
			})
		}
	}
	slots = appendContent(slots, req.Instructions, partSystem)
	for _, item := range req.Input {
		if isSystem(item) {
			slots = appendContent(slots, item.(canon.Message).Content, partSystem)
		}
	}
	for i, item := range req.Input {
		switch v := item.(type) {
		case canon.Message:
			if !isSystem(v) {
				slots = appendContent(slots, v.Content, partMessages)
			}
		case canon.FunctionOutput:
			slots = appendContent(slots, v.Output, partMessages)
			slots = append(slots, *itemSlot(req, i))
		case canon.FunctionCall:
			slots = append(slots, *itemSlot(req, i))
		}
	}
	return slots
}

// itemSlot is the slot for the end of input item i, or nil when it has none.
func itemSlot(req *canon.Request, i int) *slot {
	switch v := req.Input[i].(type) {
	case canon.Message:
		if len(v.Content) == 0 {
			return nil
		}
		slots := appendContent(nil, v.Content[len(v.Content)-1:], partMessages)
		if len(slots) == 0 {
			return nil
		}
		return &slots[0]
	case canon.FunctionCall:
		return &slot{
			part: partMessages,
			get:  func() canon.CacheHint { return req.Input[i].(canon.FunctionCall).Cache },
			set: func(h canon.CacheHint) {
				c := req.Input[i].(canon.FunctionCall)
				c.Cache = h
				req.Input[i] = c
			},
		}
	case canon.FunctionOutput:
		return &slot{
			part: partMessages,
			get:  func() canon.CacheHint { return req.Input[i].(canon.FunctionOutput).Cache },
			set: func(h canon.CacheHint) {
				o := req.Input[i].(canon.FunctionOutput)
				o.Cache = h
				req.Input[i] = o
			},
		}
	}
	return nil
}

func appendContent(slots []slot, contents []canon.Content, p part) []slot {
	for i := range contents {
		switch contents[i].(type) {
		case canon.TextContent:
			slots = append(slots, slot{
				part: p,
				get:  func() canon.CacheHint { return contents[i].(canon.TextContent).Cache },
				set: func(h canon.CacheHint) {
					c := contents[i].(canon.TextContent)
					c.Cache = h
					contents[i] = c
				},
			})
		case canon.ImageContent:
			slots = append(slots, slot{
				part: p,
				get:  func() canon.CacheHint { return contents[i].(canon.ImageContent).Cache },
				set: func(h canon.CacheHint) {
					c := contents[i].(canon.ImageContent)
					c.Cache = h
					contents[i] = c
				},
			})
		}
	}
	return slots
}
