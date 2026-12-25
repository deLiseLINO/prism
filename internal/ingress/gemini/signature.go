package gemini

import (
	"encoding/base64"
	"encoding/json"

	"github.com/deLiseLINO/prism/internal/canon"
)

// sealedCall is what a call's thoughtSignature holds. Clients return the
// signature untouched but drop the call id, so both travel inside it.
type sealedCall struct {
	Prism  int    `json:"prism"`
	CallID string `json:"id"`
	Store  string `json:"store,omitempty"`
	Key    string `json:"key,omitempty"`
}

// SealCall packs a call's id and upstream state into a thoughtSignature.
func SealCall(id canon.CallID, state canon.OpaqueRef) string {
	raw, _ := json.Marshal(sealedCall{Prism: 1, CallID: string(id), Store: state.Store, Key: state.Key})
	return base64.StdEncoding.EncodeToString(raw)
}

// OpenCall reads a signature SealCall wrote; ok is false for any other one.
func OpenCall(signature string) (canon.CallID, canon.OpaqueRef, bool) {
	raw, err := base64.StdEncoding.DecodeString(signature)
	if err != nil {
		return "", canon.OpaqueRef{}, false
	}
	var s sealedCall
	if json.Unmarshal(raw, &s) != nil || s.Prism != 1 || s.CallID == "" {
		return "", canon.OpaqueRef{}, false
	}
	return canon.CallID(s.CallID), canon.OpaqueRef{Store: s.Store, Key: s.Key}, true
}
