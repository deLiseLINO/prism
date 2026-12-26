package customchat

import (
	"errors"
	"fmt"
	"strings"
)

// contentText splits an assistant content value into thinking and answer text.
// The value is a string, or a list of typed parts from reasoning models that
// send both in one field. A part that cannot be shown is an error, so that a
// turn never succeeds with a piece of the answer missing.
func contentText(value any) (thinking, text string, err error) {
	switch content := value.(type) {
	case nil:
		return "", "", nil
	case string:
		return "", content, nil
	case []any:
		var thought, answer strings.Builder
		if err := addParts(content, &thought, &answer); err != nil {
			return "", "", err
		}
		return thought.String(), answer.String(), nil
	default:
		return "", "", errors.New("upstream content is neither text nor a list of parts")
	}
}

func addParts(parts []any, thought, answer *strings.Builder) error {
	for _, raw := range parts {
		part, ok := raw.(map[string]any)
		if !ok {
			return errors.New("upstream content part is not an object")
		}
		switch part["type"] {
		case "text":
			text, ok := part["text"].(string)
			if !ok {
				return errors.New("upstream text part carries no text")
			}
			answer.WriteString(text)
		case "thinking":
			nested, ok := part["thinking"].([]any)
			if !ok {
				return errors.New("upstream thinking part carries no list of parts")
			}
			if err := addParts(nested, thought, thought); err != nil {
				return err
			}
		case "reference":
			// Cites a source by id next to the text it belongs to.
		default:
			return fmt.Errorf("upstream content part type %v is not representable", part["type"])
		}
	}
	return nil
}
