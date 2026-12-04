package eventlog

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
)

// minImageBase64 is the shortest base64 run OmitImages replaces. Anything
// smaller (a favicon in a data: URI) isn't worth losing.
const minImageBase64 = 1024

// OmitImages replaces base64 image data in a JSON document with a short note
// of its type, decoded size and SHA-256, e.g.
//
//	[image/png omitted: 360477 bytes, sha256 9f86d0…]
//
// A screenshot is hundreds of KB of base64, and Claude Code reports it twice
// (PostToolUse and PostToolBatch). It works on the raw bytes, whatever field
// the data is in, so it covers every tool's payload shape. The note needs no
// JSON escaping, so valid JSON stays valid. Returns b itself when there is
// nothing to replace; b is never modified.
func OmitImages(b []byte) []byte {
	var out []byte
	copied := 0 // b[:copied] is already in out
	for i := 0; i < len(b); i++ {
		start := i
		for i < len(b) && isBase64Char(b[i]) {
			i++
		}
		if i-start < minImageBase64 {
			continue
		}
		if note, ok := imageNote(b[start:i]); ok {
			out = append(out, b[copied:start]...)
			out = append(out, note...)
			copied = i
		}
	}
	if copied == 0 {
		return b
	}
	return append(out, b[copied:]...)
}

// imageNote describes a base64 run, or returns false if it isn't an image.
func imageNote(run []byte) (string, bool) {
	head := make([]byte, 48)
	if _, err := base64.RawStdEncoding.Decode(head, run[:64]); err != nil {
		return "", false
	}
	mediaType := http.DetectContentType(head)
	if !strings.HasPrefix(mediaType, "image/") {
		return "", false
	}
	run = bytes.TrimRight(run, "=")
	data := make([]byte, base64.RawStdEncoding.DecodedLen(len(run)))
	if _, err := base64.RawStdEncoding.Decode(data, run); err != nil {
		return "", false
	}
	return fmt.Sprintf("[%s omitted: %d bytes, sha256 %x]", mediaType, len(data), sha256.Sum256(data)), true
}

func isBase64Char(c byte) bool {
	return isASCIILetter(c) || (c >= '0' && c <= '9') || c == '+' || c == '/' || c == '='
}
