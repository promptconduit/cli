package eventlog

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func fakeImage(magic string, size int) ([]byte, string) {
	data := append([]byte(magic), bytes.Repeat([]byte{0x00, 0x9f, 0xff, 0x41, 0x7c}, size/5)...)
	return data, base64.StdEncoding.EncodeToString(data)
}

func TestOmitImages(t *testing.T) {
	png, pngB64 := fakeImage("\x89PNG\r\n\x1a\n", 5000)
	jpg, jpgB64 := fakeImage("\xff\xd8\xff\xe0", 5001)
	note := func(mediaType string, data []byte) string {
		return fmt.Sprintf("[%s omitted: %d bytes, sha256 %x]", mediaType, len(data), sha256.Sum256(data))
	}
	// The shapes Claude Code sends for one Read of an image, plus a data: URI
	// and a result that is itself a JSON string.
	cases := map[string][2]string{
		"PostToolUse Read": {
			`{"tool_response":{"type":"image","file":{"base64":"` + pngB64 + `","type":"image/png","originalSize":5}}}`,
			`{"tool_response":{"type":"image","file":{"base64":"` + note("image/png", png) + `","type":"image/png","originalSize":5}}}`,
		},
		"PostToolBatch, two images": {
			`{"tool_calls":[{"tool_response":[{"source":{"data":"` + pngB64 + `"}},{"source":{"data":"` + jpgB64 + `"}}]}]}`,
			`{"tool_calls":[{"tool_response":[{"source":{"data":"` + note("image/png", png) + `"}},{"source":{"data":"` + note("image/jpeg", jpg) + `"}}]}]}`,
		},
		"data URI":       {`{"c":"data:image/png;base64,` + pngB64 + `)"}`, `{"c":"data:image/png;base64,` + note("image/png", png) + `)"}`},
		"nested in text": {`{"r":"{\"data\":\"` + pngB64 + `\"}"}`, `{"r":"{\"data\":\"` + note("image/png", png) + `\"}"}`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			in := []byte(tc[0])
			got := OmitImages(in)
			if string(got) != tc[1] {
				t.Errorf("got  %.300s\nwant %.300s", got, tc[1])
			}
			if !json.Valid(got) {
				t.Error("result is not valid JSON")
			}
			if string(in) != tc[0] {
				t.Error("input was modified")
			}
		})
	}
}

func TestOmitImagesLeavesOtherDataAlone(t *testing.T) {
	_, pdf := fakeImage("%PDF-1.7\n", 5000)
	_, icon := fakeImage("\x89PNG\r\n\x1a\n", 300)
	for name, in := range map[string]string{
		"text":       `{"stdout":"` + strings.Repeat("hello world ", 500) + `"}`,
		"long run":   `{"stdout":"` + strings.Repeat("a", 5000) + `"}`,
		"padding":    `{"stdout":"` + strings.Repeat("=", 5000) + `"}`,
		"pdf":        `{"base64":"` + pdf + `"}`,
		"small icon": `{"c":"data:image/png;base64,` + icon + `"}`,
		"empty":      ``,
	} {
		if got := OmitImages([]byte(in)); string(got) != in {
			t.Errorf("%s: changed to %.200s", name, got)
		}
	}
}

func BenchmarkOmitImages1MB(b *testing.B) {
	_, img := fakeImage("\x89PNG\r\n\x1a\n", 750_000)
	in := []byte(`{"base64":"` + img + `"}`)
	b.SetBytes(int64(len(in)))
	for i := 0; i < b.N; i++ {
		_ = OmitImages(in)
	}
}
