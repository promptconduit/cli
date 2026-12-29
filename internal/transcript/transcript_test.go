package transcript

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const redPixelPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8DwHwAFBQIAX8jx0gAAAABJRU5ErkJggg=="

// Claude Code records a text-only prompt with content as a JSON string, which
// must match too.
func TestExtractForPrompt_StringContentPromptIsFound(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.jsonl")
	content := `{"type":"user","message":{"role":"user","content":"have we pulled the latest main"},"timestamp":"2026-11-05T15:20:00Z"}
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	found, atts, err := extractAttachmentsForPrompt(path, "have we pulled the latest main")
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Error("found = false, want the string-content prompt to match")
	}
	if len(atts) != 0 {
		t.Errorf("attachments = %d, want 0", len(atts))
	}
}

// TestExtractForPrompt_TextPromptAfterImageDoesNotResendOldImage: a text-only
// prompt following an image prompt must not pick up the earlier image.
func TestExtractForPrompt_TextPromptAfterImageDoesNotResendOldImage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.jsonl")
	content := `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"look at this"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + redPixelPNG + `"}}]}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"ok"}]}}
{"type":"user","message":{"role":"user","content":"thanks, now fix it"}}
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	found, atts, err := extractAttachmentsForPrompt(path, "thanks, now fix it")
	if err != nil || !found || len(atts) != 0 {
		t.Fatalf("got %d attachment(s), found=%v, err=%v; want 0, true, nil", len(atts), found, err)
	}
}

// TestExtractForPrompt_EmptyTextDoesNotMatchEveryPrompt: an empty text block
// in an older message is contained in every string and must not count as a
// match for the current prompt.
func TestExtractForPrompt_EmptyTextDoesNotMatchEveryPrompt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.jsonl")
	content := `{"type":"user","message":{"role":"user","content":[{"type":"text","text":""},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + redPixelPNG + `"}}]}}
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	found, _, err := extractAttachmentsForPrompt(path, "a brand new prompt")
	if err != nil {
		t.Fatal(err)
	}
	if found {
		t.Error("an empty text block matched an unrelated prompt")
	}
}

// A new prompt that shares words with an earlier one must not get its image.
func TestExtractForPrompt_MatchesOnlyThatPrompt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.jsonl")
	content := `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"[Image #1] look at this"},{"type":"text","text":"and fix it"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + redPixelPNG + `"}}]}}
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	for prompt, want := range map[string]bool{
		"[Image #1] look at this":              true,
		"look  at this\n":                      true,
		"[Image #1] look at this\nand fix it":  true,
		"look at this function and fix it":     false,
		"look":                                 false,
		"[Image #1] look at this other screen": false,
		"[Image #2] look at this":              false,
	} {
		found, atts, err := extractAttachmentsForPrompt(path, prompt)
		if err != nil {
			t.Fatal(err)
		}
		if found != want || (len(atts) == 1) != want {
			t.Errorf("%q: found=%v with %d attachment(s), want found=%v", prompt, found, len(atts), want)
		}
	}
}

func TestClaudeCodeExtractor(t *testing.T) {
	tmpDir := t.TempDir()
	transcriptPath := filepath.Join(tmpDir, "test_transcript.jsonl")

	testImageBase64 := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8DwHwAFBQIAX8jx0gAAAABJRU5ErkJggg=="

	transcriptContent := `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"Test prompt"},{"type":"image","source":{"type":"base64","media_type":"image/jpeg","data":"` + testImageBase64 + `"}}]},"uuid":"msg-1","timestamp":"2025-01-01T00:00:00Z"}
`

	if err := os.WriteFile(transcriptPath, []byte(transcriptContent), 0644); err != nil {
		t.Fatalf("Failed to write test transcript: %v", err)
	}

	extractor := GetExtractor("claude-code")
	if !extractor.SupportsAttachments() {
		t.Error("ClaudeCodeExtractor should support attachments")
	}

	nativeEvent := map[string]interface{}{
		"transcript_path": transcriptPath,
		"prompt":          "Test prompt",
	}

	attachments, promptText, err := extractor.ExtractAttachments(nativeEvent)
	if err != nil {
		t.Fatalf("ExtractAttachments failed: %v", err)
	}

	if len(attachments) != 1 {
		t.Fatalf("Expected 1 attachment, got %d", len(attachments))
	}

	if promptText != "Test prompt" {
		t.Errorf("Expected prompt 'Test prompt', got '%s'", promptText)
	}
}

// TestClaudeCodeExtractor_DoesNotWaitForUnwrittenPrompt: when the current
// prompt isn't in the transcript yet, the UserPromptSubmit hook must return at
// once (it used to poll for 5s, delaying every prompt) and must not fall back
// to the previous prompt's image.
func TestClaudeCodeExtractor_DoesNotWaitForUnwrittenPrompt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.jsonl")
	content := `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"an older prompt"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + redPixelPNG + `"}}]}}
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	atts, _, err := GetExtractor("claude-code").ExtractAttachments(map[string]interface{}{
		"transcript_path": path,
		"prompt":          "the prompt being submitted now",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(atts) != 0 {
		t.Errorf("got %d attachment(s) from an earlier prompt, want 0", len(atts))
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Errorf("took %s, want no waiting in the hook", elapsed)
	}

	// A transcript that doesn't exist yet is not an error.
	if _, _, err := GetExtractor("claude-code").ExtractAttachments(map[string]interface{}{
		"transcript_path": filepath.Join(t.TempDir(), "missing.jsonl"),
		"prompt":          "hi",
	}); err != nil {
		t.Errorf("missing transcript: %v", err)
	}
}

func TestNoOpExtractor(t *testing.T) {
	extractor := GetExtractor("unknown-tool")
	if extractor.SupportsAttachments() {
		t.Error("NoOpExtractor should not support attachments")
	}

	attachments, text, err := extractor.ExtractAttachments(map[string]interface{}{})
	if err != nil {
		t.Errorf("Unexpected error: %v", err)
	}
	if attachments != nil {
		t.Error("Expected nil attachments from NoOpExtractor")
	}
	if text != "" {
		t.Error("Expected empty text from NoOpExtractor")
	}
}

func TestExtractForPrompt_MultipleTypes(t *testing.T) {
	tmpDir := t.TempDir()
	transcriptPath := filepath.Join(tmpDir, "test_transcript.jsonl")

	testImageBase64 := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8DwHwAFBQIAX8jx0gAAAABJRU5ErkJggg=="
	testPDFBase64 := base64.StdEncoding.EncodeToString([]byte("%PDF-1.4 fake pdf"))

	// Create transcript with both image and document
	transcriptContent := `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"Here are files"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + testImageBase64 + `"}},{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"` + testPDFBase64 + `"}}]},"uuid":"msg-1","timestamp":"2025-01-01T00:00:00Z"}
`

	if err := os.WriteFile(transcriptPath, []byte(transcriptContent), 0644); err != nil {
		t.Fatalf("Failed to write test transcript: %v", err)
	}

	found, attachments, err := extractAttachmentsForPrompt(transcriptPath, "Here are files")
	if err != nil || !found {
		t.Fatalf("extractAttachmentsForPrompt: found=%v, err=%v", found, err)
	}

	if len(attachments) != 2 {
		t.Fatalf("Expected 2 attachments, got %d", len(attachments))
	}

	// Check image
	if attachments[0].Type != "image" {
		t.Errorf("Expected first attachment to be image, got '%s'", attachments[0].Type)
	}
	if attachments[0].MediaType != "image/png" {
		t.Errorf("Expected image/png, got '%s'", attachments[0].MediaType)
	}
	if attachments[0].Filename != "image_1.png" {
		t.Errorf("Expected filename 'image_1.png', got '%s'", attachments[0].Filename)
	}

	// Check document
	if attachments[1].Type != "document" {
		t.Errorf("Expected second attachment to be document, got '%s'", attachments[1].Type)
	}
	if attachments[1].MediaType != "application/pdf" {
		t.Errorf("Expected application/pdf, got '%s'", attachments[1].MediaType)
	}
	if attachments[1].Filename != "document_1.pdf" {
		t.Errorf("Expected filename 'document_1.pdf', got '%s'", attachments[1].Filename)
	}
	if string(attachments[1].Data) != "%PDF-1.4 fake pdf" {
		t.Errorf("document data = %q, want the decoded bytes", attachments[1].Data)
	}
}
