package server

import (
	"context"
	"slices"

	"github.com/deLiseLINO/prism/internal/account"
	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/compaction"
	"github.com/deLiseLINO/prism/internal/provider"
	"github.com/google/uuid"
)

// compactionTurnRunners serves a turn whose input ends with a compaction
// request.
type compactionTurnRunners struct{ registry *provider.Registry }

func (r compactionTurnRunners) Lookup(id account.ProviderID) (provider.Runner, bool) {
	runner, ok := r.registry.Lookup(id)
	if !ok {
		return nil, false
	}
	return compactionTurnRunner{runner}, true
}

type compactionTurnRunner struct{ inner provider.Runner }

// Only the Codex backend is known to compact by itself, and nothing else can
// read what it returns. Everyone else writes a summary, which any model reads.
func (r compactionTurnRunner) Run(ctx context.Context, req provider.RunRequest, sink provider.Sink) error {
	if req.Target.Wire == provider.WireCodex {
		req.Request.Input = withoutMedia(req.Request.Input, req.Target.ImageInput)
		req.Request.Tools = slices.DeleteFunc(slices.Clone(req.Request.Tools), func(t canon.Tool) bool {
			_, videoRead := t.(canon.VideoReadTool)
			return videoRead
		})
		return r.inner.Run(ctx, req, sink)
	}
	req.Request = summaryRequest(req.Request)
	return compactionRunner{inner: r.inner}.Run(ctx, req, summaryItemSink{sink})
}

type summaryItemSink struct{ provider.Sink }

func (s summaryItemSink) Emit(ev canon.Event) error {
	finished, ok := ev.(canon.ItemFinished)
	if !ok {
		return s.Sink.Emit(ev)
	}
	item := canon.CompactionMarker{
		ID:    canon.ItemID("cmp_" + uuid.NewString()),
		Kind:  canon.CompactionExplicit,
		Type:  "compaction",
		State: canon.OpaqueRef{Store: canon.StoreWire, Key: compaction.Encode(summaryText(finished.Item.(canon.Message)))},
	}
	if err := s.Sink.Emit(canon.ItemStarted{Item: item}); err != nil {
		return err
	}
	return s.Sink.Emit(canon.ItemFinished{Item: item})
}
