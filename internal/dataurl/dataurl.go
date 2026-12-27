// Package dataurl reads the base64 data URLs clients put media files in.
package dataurl

import (
	"errors"
	"strings"
)

// Split returns the media type and the base64 payload of a data URL. The
// payload is a slice of url and is not decoded.
func Split(url string) (mimeType, payload string, err error) {
	rest, ok := strings.CutPrefix(url, "data:")
	if !ok {
		return "", "", errors.New("not a data URL")
	}
	meta, payload, ok := strings.Cut(rest, ",")
	if !ok || payload == "" {
		return "", "", errors.New("data URL has no payload")
	}
	mimeType, ok = strings.CutSuffix(meta, ";base64")
	if !ok {
		return "", "", errors.New("data URL is not base64")
	}
	return mimeType, payload, nil
}
