package dataurl

import "testing"

func TestSplit(t *testing.T) {
	for _, tc := range []struct{ name, url, mime, payload, err string }{
		{"media type with parameters", "data:audio/ogg;codecs=opus;base64,T2dn", "audio/ogg;codecs=opus", "T2dn", ""},
		{"payload is not decoded", "data:video/mp4;base64,Zm9=", "video/mp4", "Zm9=", ""},
		{"remote file", "https://example.com/a.wav", "", "", "not a data URL"},
		{"no comma", "data:audio/wav;base64", "", "", "data URL has no payload"},
		{"empty payload", "data:audio/wav;base64,", "", "", "data URL has no payload"},
		{"percent-encoded payload", "data:audio/wav,RIFF%20", "", "", "data URL is not base64"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mime, payload, err := Split(tc.url)
			message := ""
			if err != nil {
				message = err.Error()
			}
			if mime != tc.mime || payload != tc.payload || message != tc.err {
				t.Fatalf("Split = %q, %q, %q; want %q, %q, %q", mime, payload, message, tc.mime, tc.payload, tc.err)
			}
		})
	}
}
