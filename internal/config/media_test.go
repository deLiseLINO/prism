package config

import (
	"path/filepath"
	"testing"
)

func TestResolveMediaInput(t *testing.T) {
	on, off := boolPtr(true), boolPtr(false)
	cases := []struct {
		name           string
		wire           Wire
		manual, listed *bool
		videoRead      bool
		audio, video   bool
	}{
		{"listed", WireOpenAIChat, nil, on, false, true, true},
		{"listed on google", WireGoogle, nil, on, false, true, true},
		{"listed off", WireOpenAIChat, nil, off, false, false, false},
		{"no answer", WireOpenAIChat, nil, nil, false, false, false},
		{"manual off beats listing", WireOpenAIChat, off, on, false, false, false},
		{"manual on beats listing", WireOpenAIChat, on, off, false, true, true},
		// Naming video says nothing about the video_read tool.
		{"listed on responses", WireOpenAIResponses, nil, on, false, true, false},
		{"listed with video_read on responses", WireOpenAIResponses, nil, on, true, true, true},
		{"manual off beats video_read", WireOpenAIResponses, off, on, true, false, false},
		// The same model on chat has no way to take the file.
		{"listed with video_read on chat", WireOpenAIChat, nil, on, true, true, false},
		{"manual on responses", WireOpenAIResponses, on, off, false, true, true},
		{"messages carries no media", WireAnthropicMessages, on, on, false, false, false},
		{"codex carries no media", WireCodex, on, on, false, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			doc := Document{Providers: map[string]Provider{"p": {
				Wire:          c.wire,
				ModelSettings: map[string]ModelSettings{"m": {AudioInput: c.manual, VideoInput: c.manual}},
				Discovered:    map[string]DiscoveredFacts{"m": {Audio: c.listed, Video: c.listed, VideoRead: c.videoRead}},
			}}}
			if audio, video := doc.ResolveAudioInput("p", "m"), doc.ResolveVideoInput("p", "m"); audio != c.audio || video != c.video {
				t.Fatalf("audio = %v, video = %v; want %v, %v", audio, video, c.audio, c.video)
			}
		})
	}
}

// One provider can serve models over several wires.
func TestResolveMediaInputFollowsTheModelWire(t *testing.T) {
	on := boolPtr(true)
	doc := Document{Providers: map[string]Provider{"p": {
		Wire: WireAnthropicMessages,
		ModelSettings: map[string]ModelSettings{
			"chat": {Wire: WireOpenAIChat, AudioInput: on, VideoInput: on},
			"own":  {AudioInput: on, VideoInput: on},
		},
	}}}
	if !doc.ResolveAudioInput("p", "chat") || !doc.ResolveVideoInput("p", "chat") {
		t.Fatal("the chat model lost its media to the provider's wire")
	}
	if doc.ResolveAudioInput("p", "own") || doc.ResolveVideoInput("p", "own") {
		t.Fatal("a model on the messages wire takes media")
	}
}

func TestMediaSettingsSurviveReload(t *testing.T) {
	on, off := boolPtr(true), boolPtr(false)
	path := filepath.Join(t.TempDir(), "config.json")
	m, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	doc := validDoc()
	doc.Providers["media"] = Provider{
		Wire:    WireOpenAIChat,
		BaseURL: "https://media.example/v1",
		Models:  []string{"manual", "listed", "plain"},
		ModelSettings: map[string]ModelSettings{
			"manual": {AudioInput: off, VideoInput: on},
		},
		Discovered: map[string]DiscoveredFacts{
			"manual": {Audio: on, Video: off},
			"listed": {Audio: on, Video: off},
		},
	}
	if _, err := m.Update(doc, m.Get().Generation); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got := reopened.Get().Config
	for model, want := range map[string][2]bool{"manual": {false, true}, "listed": {true, false}, "plain": {false, false}} {
		if have := [2]bool{got.ResolveAudioInput("media", model), got.ResolveVideoInput("media", model)}; have != want {
			t.Errorf("%s audio, video = %v, want %v", model, have, want)
		}
	}
	if s := got.Providers["media"].ModelSettings["plain"]; s.AudioInput != nil || s.VideoInput != nil {
		t.Errorf("an untouched model came back with a manual setting: %+v", s)
	}
}
