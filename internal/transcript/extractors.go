package transcript

import "os"

// AttachmentExtractor defines the interface for tool-specific attachment extraction
type AttachmentExtractor interface {
	// ExtractAttachments extracts all attachments (images, documents, files) from the tool's storage format
	// Returns extracted attachments and the text prompt (if available)
	ExtractAttachments(nativeEvent map[string]interface{}) ([]Attachment, string, error)

	// SupportsAttachments returns whether this tool supports attachment extraction
	SupportsAttachments() bool
}

// GetExtractor returns the appropriate attachment extractor for the given tool
func GetExtractor(tool string) AttachmentExtractor {
	switch tool {
	case "claude-code", "cline": // Cline uses Claude Code compatible hooks
		return &ClaudeCodeExtractor{}
	default:
		return &NoOpExtractor{}
	}
}

// ClaudeCodeExtractor extracts attachments from Claude Code transcripts
type ClaudeCodeExtractor struct{}

func (e *ClaudeCodeExtractor) SupportsAttachments() bool {
	return true
}

func (e *ClaudeCodeExtractor) ExtractAttachments(nativeEvent map[string]interface{}) ([]Attachment, string, error) {
	transcriptPath, ok := nativeEvent["transcript_path"].(string)
	if !ok || transcriptPath == "" {
		return nil, "", nil
	}

	// Get the prompt text from the native event to match against transcript
	promptText, _ := nativeEvent["prompt"].(string)
	if promptText == "" {
		return nil, "", nil
	}

	// One look, no waiting. This runs inside UserPromptSubmit, which Claude
	// Code waits on before sending the prompt to the model, so any wait here
	// delays every prompt. It used to poll the transcript for up to 5s for the
	// current message to appear; in practice it almost never matched (text-only
	// prompts are stored as a string, and the message may not be written yet
	// when the hook fires), so nearly every prompt paid the full 5s. Nor do we
	// fall back to "the last user message": when the current prompt isn't there
	// yet, that is an EARLIER prompt, whose attachments would be sent again.
	if _, err := os.Stat(transcriptPath); err != nil {
		return nil, promptText, nil // no transcript yet: nothing to attach
	}
	found, attachments, err := extractAttachmentsForPrompt(transcriptPath, promptText)
	if err != nil {
		return nil, "", err
	}
	if !found {
		return nil, promptText, nil
	}
	return attachments, promptText, nil
}

// NoOpExtractor for tools that don't support attachments
type NoOpExtractor struct{}

func (e *NoOpExtractor) SupportsAttachments() bool {
	return false
}

func (e *NoOpExtractor) ExtractAttachments(nativeEvent map[string]interface{}) ([]Attachment, string, error) {
	return nil, "", nil
}
