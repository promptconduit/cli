package transcript

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const redPixelPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8DwHwAFBQIAX8jx0gAAAABJRU5ErkJggg=="

// TestExtractWithWait_StringContentPromptIsFoundImmediately: Claude Code
// records a text-only prompt with content as a JSON string. It used to never
// match, so the UserPromptSubmit hook polled for the full timeout (5s in
// production) on every text prompt, holding up the user's prompt.
func TestExtractWithWait_StringContentPromptIsFoundImmediately(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.jsonl")
	content := `{"type":"user","message":{"role":"user","content":"have we pulled the latest main"},"timestamp":"2026-11-05T15:20:00Z"}
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	atts, found, err := ExtractLatestAttachmentsWithWait(path, "have we pulled the latest main", 3*time.Second)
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

// TestExtractWithWait_TextPromptAfterImageDoesNotResendOldImage: a text-only
// prompt following an image prompt must not pick up the earlier image.
func TestExtractWithWait_TextPromptAfterImageDoesNotResendOldImage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.jsonl")
	content := `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"look at this"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + redPixelPNG + `"}}]}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"ok"}]}}
{"type":"user","message":{"role":"user","content":"thanks, now fix it"}}
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	atts, found, err := ExtractLatestAttachmentsWithWait(path, "thanks, now fix it", time.Second)
	if err != nil || !found || len(atts) != 0 {
		t.Fatalf("got %d attachment(s), found=%v, err=%v; want 0, true, nil", len(atts), found, err)
	}

	// The no-prompt / timeout fallback reads the LAST user message, which is
	// the text-only one.
	atts, err = ExtractLatestAttachments(path)
	if err != nil || len(atts) != 0 {
		t.Fatalf("fallback got %d attachment(s), err=%v; want 0 (the old image was re-extracted)", len(atts), err)
	}
}

// TestExtractWithWait_EmptyTextDoesNotMatchEveryPrompt: an empty text block
// in an older message is contained in every string and must not count as a
// match for the current prompt.
func TestExtractWithWait_EmptyTextDoesNotMatchEveryPrompt(t *testing.T) {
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

func TestExtractLatestAttachments_Image(t *testing.T) {
	// Create a temporary transcript file with test data
	tmpDir := t.TempDir()
	transcriptPath := filepath.Join(tmpDir, "test_transcript.jsonl")

	// Create a test image (1x1 red PNG)
	testImageBase64 := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8DwHwAFBQIAX8jx0gAAAABJRU5ErkJggg=="

	// Create test transcript content
	transcriptContent := `{"type":"summary","summary":"Test session","leafUuid":"test-uuid"}
{"type":"user","message":{"role":"user","content":[{"type":"text","text":"Here is an image"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + testImageBase64 + `"}}]},"uuid":"msg-1","timestamp":"2025-01-01T00:00:00Z"}
`

	if err := os.WriteFile(transcriptPath, []byte(transcriptContent), 0644); err != nil {
		t.Fatalf("Failed to write test transcript: %v", err)
	}

	// Test extraction
	attachments, err := ExtractLatestAttachments(transcriptPath)
	if err != nil {
		t.Fatalf("ExtractLatestAttachments failed: %v", err)
	}

	if len(attachments) != 1 {
		t.Fatalf("Expected 1 attachment, got %d", len(attachments))
	}

	att := attachments[0]
	if att.MediaType != "image/png" {
		t.Errorf("Expected media_type 'image/png', got '%s'", att.MediaType)
	}

	if att.Filename != "image_1.png" {
		t.Errorf("Expected filename 'image_1.png', got '%s'", att.Filename)
	}

	// Verify the data matches
	expectedData, _ := base64.StdEncoding.DecodeString(testImageBase64)
	if len(att.Data) != len(expectedData) {
		t.Errorf("Data length mismatch: expected %d, got %d", len(expectedData), len(att.Data))
	}
}

func TestExtractLatestAttachments_NoAttachments(t *testing.T) {
	tmpDir := t.TempDir()
	transcriptPath := filepath.Join(tmpDir, "test_transcript.jsonl")

	// Create transcript with only text
	transcriptContent := `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"Just text, no attachments"}]},"uuid":"msg-1","timestamp":"2025-01-01T00:00:00Z"}
`

	if err := os.WriteFile(transcriptPath, []byte(transcriptContent), 0644); err != nil {
		t.Fatalf("Failed to write test transcript: %v", err)
	}

	attachments, err := ExtractLatestAttachments(transcriptPath)
	if err != nil {
		t.Fatalf("ExtractLatestAttachments failed: %v", err)
	}

	if len(attachments) != 0 {
		t.Errorf("Expected 0 attachments, got %d", len(attachments))
	}
}

func TestExtractLatestAttachments_NonexistentFile(t *testing.T) {
	attachments, err := ExtractLatestAttachments("/nonexistent/file.jsonl")
	if err != nil {
		t.Errorf("Expected nil error for nonexistent file, got: %v", err)
	}
	if attachments != nil {
		t.Errorf("Expected nil attachments for nonexistent file")
	}
}

func TestExtractLatestAttachments_EmptyPath(t *testing.T) {
	attachments, err := ExtractLatestAttachments("")
	if err != nil {
		t.Errorf("Expected nil error for empty path, got: %v", err)
	}
	if attachments != nil {
		t.Errorf("Expected nil attachments for empty path")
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

func TestExtractLatestAttachments_SkipsToolResults(t *testing.T) {
	// This test verifies that tool_result messages (which also have type="user")
	// are correctly skipped when looking for the last user message with attachments
	tmpDir := t.TempDir()
	transcriptPath := filepath.Join(tmpDir, "test_transcript.jsonl")

	testImageBase64 := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8DwHwAFBQIAX8jx0gAAAABJRU5ErkJggg=="

	// Create transcript with:
	// 1. A user message with an image
	// 2. An assistant message with tool_use
	// 3. A tool_result message (which has type="user" but should be skipped)
	transcriptContent := `{"type":"summary","summary":"Test session","leafUuid":"test-uuid"}
{"type":"user","message":{"role":"user","content":[{"type":"text","text":"Here is an image"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + testImageBase64 + `"}}]},"uuid":"msg-1","timestamp":"2025-01-01T00:00:00Z"}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_123","name":"Read","input":{"file_path":"/test.txt"}}]},"uuid":"msg-2","timestamp":"2025-01-01T00:00:01Z"}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_123","content":"file contents here"}]},"uuid":"msg-3","timestamp":"2025-01-01T00:00:02Z"}
`

	if err := os.WriteFile(transcriptPath, []byte(transcriptContent), 0644); err != nil {
		t.Fatalf("Failed to write test transcript: %v", err)
	}

	// Should still find the image from the first user message
	attachments, err := ExtractLatestAttachments(transcriptPath)
	if err != nil {
		t.Fatalf("ExtractLatestAttachments failed: %v", err)
	}

	if len(attachments) != 1 {
		t.Fatalf("Expected 1 attachment (tool_result should be skipped), got %d", len(attachments))
	}

	att := attachments[0]
	if att.MediaType != "image/png" {
		t.Errorf("Expected media_type 'image/png', got '%s'", att.MediaType)
	}
}

func TestExtractPromptText_SkipsToolResults(t *testing.T) {
	tmpDir := t.TempDir()
	transcriptPath := filepath.Join(tmpDir, "test_transcript.jsonl")

	// Create transcript with user message followed by tool_result
	transcriptContent := `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"My actual prompt"}]},"uuid":"msg-1","timestamp":"2025-01-01T00:00:00Z"}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_123","content":"tool output"}]},"uuid":"msg-2","timestamp":"2025-01-01T00:00:01Z"}
`

	if err := os.WriteFile(transcriptPath, []byte(transcriptContent), 0644); err != nil {
		t.Fatalf("Failed to write test transcript: %v", err)
	}

	text, err := ExtractPromptText(transcriptPath)
	if err != nil {
		t.Fatalf("ExtractPromptText failed: %v", err)
	}

	if text != "My actual prompt" {
		t.Errorf("Expected 'My actual prompt', got '%s'", text)
	}
}

func TestExtractLatestAttachments_Document(t *testing.T) {
	tmpDir := t.TempDir()
	transcriptPath := filepath.Join(tmpDir, "test_transcript.jsonl")

	// Create a fake PDF content (just for testing, not a real PDF)
	testPDFBase64 := base64.StdEncoding.EncodeToString([]byte("%PDF-1.4 fake pdf content"))

	// Create transcript with a document attachment
	transcriptContent := `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"Here is a PDF"},{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"` + testPDFBase64 + `"}}]},"uuid":"msg-1","timestamp":"2025-01-01T00:00:00Z"}
`

	if err := os.WriteFile(transcriptPath, []byte(transcriptContent), 0644); err != nil {
		t.Fatalf("Failed to write test transcript: %v", err)
	}

	attachments, err := ExtractLatestAttachments(transcriptPath)
	if err != nil {
		t.Fatalf("ExtractLatestAttachments failed: %v", err)
	}

	if len(attachments) != 1 {
		t.Fatalf("Expected 1 attachment, got %d", len(attachments))
	}

	att := attachments[0]
	if att.MediaType != "application/pdf" {
		t.Errorf("Expected media_type 'application/pdf', got '%s'", att.MediaType)
	}

	if att.Type != "document" {
		t.Errorf("Expected type 'document', got '%s'", att.Type)
	}

	if att.Filename != "document_1.pdf" {
		t.Errorf("Expected filename 'document_1.pdf', got '%s'", att.Filename)
	}
}

func TestExtractLatestAttachments_MultipleTypes(t *testing.T) {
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

	attachments, err := ExtractLatestAttachments(transcriptPath)
	if err != nil {
		t.Fatalf("ExtractLatestAttachments failed: %v", err)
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

	// Check document
	if attachments[1].Type != "document" {
		t.Errorf("Expected second attachment to be document, got '%s'", attachments[1].Type)
	}
	if attachments[1].MediaType != "application/pdf" {
		t.Errorf("Expected application/pdf, got '%s'", attachments[1].MediaType)
	}
}
