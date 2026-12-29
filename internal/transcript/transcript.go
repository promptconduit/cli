package transcript

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
)

// Attachment represents an extracted file from the transcript (image, PDF, document, etc.)
type Attachment struct {
	Data      []byte // Raw file bytes
	MediaType string // e.g., "image/jpeg", "application/pdf"
	Filename  string // Generated filename
	Type      string // Content type: "image", "document", "file"
}

// AttachmentContent represents the structure of an attachment in the transcript
// Images: {"type":"image","source":{"type":"base64","media_type":"image/jpeg","data":"..."}}
// Documents: {"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"..."}}
type AttachmentContent struct {
	Type   string `json:"type"`
	Source struct {
		Type      string `json:"type"`
		MediaType string `json:"media_type"`
		Data      string `json:"data"`
	} `json:"source"`
}

// TranscriptMessage represents a message in the JSONL transcript
type TranscriptMessage struct {
	Type    string          `json:"type"`
	Role    string          `json:"role,omitempty"`
	Message json.RawMessage `json:"message,omitempty"`
	Content json.RawMessage `json:"content,omitempty"`
}

// MessageWithContent is for messages that have a content array
type MessageWithContent struct {
	Role    string            `json:"role"`
	Content []json.RawMessage `json:"content"`
}

// ContentTypeCheck is used to check the type field of content items
type ContentTypeCheck struct {
	Type string `json:"type"`
}

// isActualUserPrompt checks if the content contains actual user prompt items
// rather than tool-related items. Tool results are sent by Claude Code with type="user"
// but they don't contain user prompts - they contain tool execution results.
// Uses blocklist approach: skip tool_result/tool_use, accept everything else.
func isActualUserPrompt(content []json.RawMessage) bool {
	for _, item := range content {
		var check ContentTypeCheck
		if err := json.Unmarshal(item, &check); err != nil {
			continue
		}
		// Skip tool-related content types
		if check.Type == "tool_result" || check.Type == "tool_use" {
			continue
		}
		// Any other type (text, image, document, file, etc.) is actual user content
		if check.Type != "" {
			return true
		}
	}
	return false
}

// stringContent returns a user message's content when it is a plain JSON
// string (how Claude Code records a text-only prompt), from either the nested
// message object or a top-level content field.
func stringContent(msg TranscriptMessage) (string, bool) {
	raw := msg.Content
	if msg.Message != nil {
		var inner struct {
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(msg.Message, &inner) != nil {
			return "", false
		}
		raw = inner.Content
	}
	var s string
	if len(raw) == 0 || json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

// imageMarker is what Claude Code puts in the text for a pasted image.
var imageMarker = regexp.MustCompile(`\[Image #\d+\]`)

// promptMatches reports whether transcript text is the hook's prompt, give or
// take whitespace and image markers only the transcript has. One merely
// containing the other is not enough: a prompt that repeats an earlier one's
// words would be given that one's image. An empty text never matches.
func promptMatches(text, expectedPrompt string) bool {
	text, expectedPrompt = oneSpace(text), oneSpace(expectedPrompt)
	if text == "" || expectedPrompt == "" {
		return false
	}
	return text == expectedPrompt || oneSpace(imageMarker.ReplaceAllString(text, " ")) == expectedPrompt
}

func oneSpace(s string) string { return strings.Join(strings.Fields(s), " ") }

// isAttachmentType returns true if the content type represents a file attachment
func isAttachmentType(contentType string) bool {
	switch contentType {
	case "image", "document", "file", "pdf":
		return true
	default:
		return false
	}
}

// extractAttachmentsForPrompt reads the transcript and looks for a user message
// containing the expected prompt text. If found, extracts attachments from that message.
// Returns (found, attachments, error)
func extractAttachmentsForPrompt(transcriptPath, expectedPrompt string) (bool, []Attachment, error) {
	file, err := os.Open(transcriptPath)
	if err != nil {
		return false, nil, fmt.Errorf("failed to open transcript: %w", err)
	}
	defer func() { _ = file.Close() }()

	var matchingMessage *MessageWithContent
	scanner := bufio.NewScanner(file)
	buf := make([]byte, 0, 64*1024)
	scanner.Buffer(buf, 10*1024*1024) // 10MB max line size

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}

		var msg TranscriptMessage
		if err := json.Unmarshal(line, &msg); err != nil {
			continue
		}

		if msg.Type == "user" || msg.Type == "human" || msg.Role == "user" {
			var content MessageWithContent
			var rawContent []json.RawMessage

			if msg.Message != nil {
				if err := json.Unmarshal(msg.Message, &content); err == nil && len(content.Content) > 0 {
					rawContent = content.Content
				}
			} else if msg.Content != nil {
				content.Role = "user"
				if err := json.Unmarshal(msg.Content, &rawContent); err == nil {
					content.Content = rawContent
				}
			}

			// Claude Code records a plain-text prompt (no image or file) with
			// content as a JSON string, not an array. Matching one replaces an
			// earlier matching message, so its old image is not sent again.
			if rawContent == nil {
				if text, ok := stringContent(msg); ok && promptMatches(text, expectedPrompt) {
					matchingMessage = &MessageWithContent{Role: "user"}
				}
				continue
			}

			// Only consider actual user prompts (not tool_result messages)
			if !isActualUserPrompt(rawContent) {
				continue
			}

			// Check if this message is the expected prompt: one of its text
			// blocks, or all of them together.
			var texts []string
			for _, item := range rawContent {
				var textContent struct {
					Type string `json:"type"`
					Text string `json:"text"`
				}
				if err := json.Unmarshal(item, &textContent); err == nil && textContent.Type == "text" {
					texts = append(texts, textContent.Text)
					if promptMatches(textContent.Text, expectedPrompt) {
						matchingMessage = &content
						break
					}
				}
			}
			if promptMatches(strings.Join(texts, "\n"), expectedPrompt) {
				matchingMessage = &content
			}
		}
	}

	if err := scanner.Err(); err != nil {
		return false, nil, fmt.Errorf("error reading transcript: %w", err)
	}

	// Message with expected prompt not found yet
	if matchingMessage == nil {
		return false, nil, nil
	}

	var attachments []Attachment
	counts := make(map[string]int)

	for _, contentItem := range matchingMessage.Content {
		var att AttachmentContent
		if err := json.Unmarshal(contentItem, &att); err != nil {
			continue
		}

		if !isAttachmentType(att.Type) || att.Source.Type != "base64" || att.Source.Data == "" {
			continue
		}

		data, err := base64.StdEncoding.DecodeString(att.Source.Data)
		if err != nil {
			continue
		}

		counts[att.Type]++
		ext := getExtensionForMediaType(att.Source.MediaType)
		filename := fmt.Sprintf("%s_%d%s", att.Type, counts[att.Type], ext)

		attachments = append(attachments, Attachment{
			Data:      data,
			MediaType: att.Source.MediaType,
			Filename:  filename,
			Type:      att.Type,
		})
	}

	return true, attachments, nil
}

// getExtensionForMediaType returns the file extension for a given MIME type
func getExtensionForMediaType(mediaType string) string {
	switch strings.ToLower(mediaType) {
	// Images
	case "image/jpeg", "image/jpg":
		return ".jpg"
	case "image/png":
		return ".png"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	case "image/svg+xml":
		return ".svg"
	case "image/bmp":
		return ".bmp"
	case "image/tiff":
		return ".tiff"
	case "image/heic", "image/heif":
		return ".heic"

	// Documents
	case "application/pdf":
		return ".pdf"
	case "application/msword":
		return ".doc"
	case "application/vnd.openxmlformats-officedocument.wordprocessingml.document":
		return ".docx"
	case "application/vnd.ms-excel":
		return ".xls"
	case "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":
		return ".xlsx"
	case "application/vnd.ms-powerpoint":
		return ".ppt"
	case "application/vnd.openxmlformats-officedocument.presentationml.presentation":
		return ".pptx"

	// Text
	case "text/plain":
		return ".txt"
	case "text/csv":
		return ".csv"
	case "text/html":
		return ".html"
	case "text/markdown":
		return ".md"
	case "application/json":
		return ".json"
	case "application/xml", "text/xml":
		return ".xml"

	// Archives
	case "application/zip":
		return ".zip"
	case "application/gzip":
		return ".gz"

	default:
		return ".bin"
	}
}
