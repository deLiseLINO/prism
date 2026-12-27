package routing

import (
	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/provider"
)

// unsupportedMedia names the first kind of input in req the target cannot
// take, or "". A video file has no place on the Responses wire, and the
// video_read exchange exists only there.
func unsupportedMedia(req canon.Request, media canon.MediaInput, target provider.Target) string {
	responses := target.Wire == provider.WireResponses
	switch {
	case canon.HasImage(req) && !target.ImageInput:
		return "image"
	case media.Audio && !target.AudioInput:
		return "audio"
	case media.Video && (!target.VideoInput || responses):
		return "video"
	case media.VideoRead && (!target.VideoInput || !responses):
		return "video"
	}
	return ""
}

func mediaUnsupportedFailure(target provider.Target, kind string) canon.TurnFailed {
	return canon.TurnFailed{Failure: canon.Failure{
		Reason:  canon.FailInvalidRequest,
		Message: "routing: model " + string(target.Model) + " does not support " + kind + " input",
	}}
}
