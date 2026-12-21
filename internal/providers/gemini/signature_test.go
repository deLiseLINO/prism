package gemini

import "testing"

func TestLikelyRealSignature(t *testing.T) {
	valid := []string{
		"AbCdEf123456+/7890_-sig",
		"0123456789abcdef",
		"aGVsbG8gd29ybGQgYmFzZTY0",
		"sig_signature_value_1234",
	}
	for _, sig := range valid {
		if !LikelyRealSignature(sig) {
			t.Errorf("signature %q should be real", sig)
		}
	}
	invalid := []string{
		"",
		"short",
		"skip_thought_signature_validator",
		"fc_0123456789abcdef",
		"toolu_0123456789abcdef",
		"call_0123456789abcdef",
		"FUNC-0123456789abcdef",
		"has space in the sig",
		"unicode-\u00e9-0123456789",
	}
	for _, sig := range invalid {
		if LikelyRealSignature(sig) {
			t.Errorf("signature %q should be rejected", sig)
		}
	}
}
