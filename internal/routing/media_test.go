package routing

import (
	"context"
	"testing"

	"github.com/deLiseLINO/prism/internal/account"
	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/execution"
	"github.com/deLiseLINO/prism/internal/provider"
)

func mediaTarget(pid account.ProviderID, wire provider.Wire, audio, video bool) provider.Target {
	target := testTarget(pid)
	target.Wire, target.AudioInput, target.VideoInput = wire, audio, video
	return target
}

func userTurn(content ...canon.Content) canon.Request {
	return canon.Request{Model: "gpt-5.2", Input: []canon.Item{canon.Message{Role: canon.RoleUser, Content: content}}}
}

// mediaTurn routes req over targets and returns the providers that got it.
func mediaTurn(t *testing.T, req canon.Request, targets ...provider.Target) (TurnResult, []account.ProviderID) {
	t.Helper()
	var served []account.ProviderID
	runners := fakeRunners{}
	for _, target := range targets {
		runners[target.Provider] = runnerFunc(func(req provider.RunRequest, sink provider.Sink) error {
			served = append(served, req.Target.Provider)
			return sink.Emit(canon.TurnFinished{})
		})
	}
	planner := fakePlanner{"gpt-5.2": Plan{Targets: targets}}
	res := NewRouter(poolWith(targets[len(targets)-1].Provider, 1), runners, planner, account.QuotaGroup("default"), testJournal(t)).Turn(
		context.Background(), req, execution.Facts{}, fakeLifecycle{}, &recordingSink{},
	)
	return res, served
}

func TestTurnRoutesMediaOnlyToTargetsThatTakeIt(t *testing.T) {
	audio := canon.AudioContent{MIMEType: "audio/wav", Data: "UklGRg=="}
	video := canon.VideoContent{MIMEType: "video/mp4", Data: "AAAA"}
	toolResult := canon.Request{Model: "gpt-5.2", Input: []canon.Item{canon.FunctionOutput{CallID: "c1", Output: []canon.Content{audio}}}}
	reference := userTurn(canon.VideoReference{Execution: "client", VideoID: "v1"})
	readCall := canon.Request{Model: "gpt-5.2", Input: []canon.Item{canon.VideoReadItem{Type: "video_read_call", Raw: []byte(`{"type":"video_read_call","call_id":"c1"}`)}}}
	readTool := userTurn(canon.TextContent{Text: "watch"})
	readTool.Tools = []canon.Tool{canon.VideoReadTool{Execution: "client"}}

	blindChat := mediaTarget("blind", provider.WireChat, false, false)
	chat := mediaTarget("chat", provider.WireChat, true, true)
	responses := mediaTarget("responses", provider.WireResponses, true, true)

	cases := []struct {
		name    string
		req     canon.Request
		targets []provider.Target
		// want is the provider that serves the turn; empty when it is refused
		// for the lack of kind.
		want account.ProviderID
		kind string
	}{
		{"audio to a model without it", userTurn(audio), []provider.Target{mediaTarget("p", provider.WireChat, false, true)}, "", "audio"},
		{"audio in a tool result to a model without it", toolResult, []provider.Target{blindChat}, "", "audio"},
		{"video to a model without it", userTurn(video), []provider.Target{mediaTarget("p", provider.WireChat, true, false)}, "", "video"},
		{"video file to a responses model", userTurn(video), []provider.Target{responses}, "", "video"},
		{"video reference to a chat model", reference, []provider.Target{chat}, "", "video"},
		{"video_read call to a chat model", readCall, []provider.Target{chat}, "", "video"},
		{"video_read tool to a chat model", readTool, []provider.Target{chat}, "", "video"},
		{"video_read tool to a responses model without video", readTool, []provider.Target{mediaTarget("p", provider.WireResponses, true, false)}, "", "video"},
		{"no target of a combo takes it", userTurn(audio), []provider.Target{blindChat, mediaTarget("p", provider.WireResponses, false, true)}, "", "audio"},

		{"combo skips to the audio target", userTurn(audio), []provider.Target{blindChat, chat}, "chat", ""},
		{"combo takes a video file past the responses target", userTurn(video), []provider.Target{responses, chat}, "chat", ""},
		{"combo takes a video_read call past the chat target", readCall, []provider.Target{chat, responses}, "responses", ""},
		{"audio to a responses model", userTurn(audio), []provider.Target{responses}, "responses", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res, served := mediaTurn(t, c.req, c.targets...)
			if c.want != "" {
				if _, ok := res.Terminal.(Finished); !ok || len(served) != 1 || served[0] != c.want {
					t.Fatalf("terminal = %#v, served by %v, want %s", res.Terminal, served, c.want)
				}
				return
			}
			failed, ok := res.Terminal.(Failed)
			if !ok || len(served) != 0 {
				t.Fatalf("terminal = %#v, served by %v, want a refusal before any runner", res.Terminal, served)
			}
			failure := failed.Event.Failure
			if want := "routing: model gpt-5.2 does not support " + c.kind + " input"; failure.Reason != canon.FailInvalidRequest || failure.Message != want {
				t.Fatalf("failure = %v %q, want an invalid request with %q", failure.Reason, failure.Message, want)
			}
		})
	}
}
