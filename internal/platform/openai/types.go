// Package openai implements OpenAI-compatible API endpoints for Phosphor.
//
// This package provides HTTP handlers that accept requests in OpenAI's wire
// format (chat completions, responses API, models listing) and route them
// through Phosphor's backend to the agent core. Streaming is implemented via
// SSE with OpenAI-compatible chunk format.
package openai

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/hackafterdark/phosphor/internal/proto"
)

// ----- Request types -----

// ChatCompletionRequest represents an OpenAI chat completions request.
type ChatCompletionRequest struct {
	Model             string         `json:"model"`
	Messages          []ChatMessage  `json:"messages"`
	Stream            bool           `json:"stream"`
	StreamOptions     *StreamOptions `json:"stream_options,omitempty"`
	Temperature       *float64       `json:"temperature,omitempty"`
	MaxTokens         *int           `json:"max_tokens,omitempty"`
	TopP              *float64       `json:"top_p,omitempty"`
	TopK              *int64         `json:"top_k,omitempty"`
	FrequencyPenalty  *float64       `json:"frequency_penalty,omitempty"`
	PresencePenalty   *float64       `json:"presence_penalty,omitempty"`
	Seed              *int64         `json:"seed,omitempty"`
	MinP              *float64       `json:"min_p,omitempty"`
	RepetitionPenalty *float64       `json:"repetition_penalty,omitempty"`
	Stop              []string       `json:"stop,omitempty"`
	TopLogProbs       *int64         `json:"top_logprobs,omitempty"`
	MaxThinkingTokens *int64         `json:"max_thinking_tokens,omitempty"`

	// SessionID is the optional session identifier for persistent
	// conversations. Populated from the X-Phosphor-Session-Id header or
	// the request body's session_id field. Empty means auto-create.
	SessionID string `json:"session_id,omitempty"`
}

// ChatMessage represents a single message in a chat completion request.
type ChatMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

// StreamOptions controls streaming behavior.
type StreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

// ResponseCreateRequest represents an OpenAI responses API request.
type ResponseCreateRequest struct {
	Model              string            `json:"model"`
	Input              json.RawMessage   `json:"input"`
	PreviousResponseID string            `json:"previous_response_id,omitempty"`
	Metadata           map[string]string `json:"metadata,omitempty"`
	Stream             bool              `json:"stream"`
}

// ----- Response types -----

// ChatCompletionResponse represents an OpenAI chat completions response.
type ChatCompletionResponse struct {
	ID      string                 `json:"id"`
	Object  string                 `json:"object"` // "chat.completion" or "chat.completion.chunk"
	Created int64                  `json:"created"`
	Model   string                 `json:"model"`
	Choices []ChatCompletionChoice `json:"choices"`
	Usage   *UsageInfo             `json:"usage,omitempty"`
}

// ChatCompletionChoice represents a single choice in a chat completion response.
type ChatCompletionChoice struct {
	Index        int          `json:"index"`
	Message      *ChatMessage `json:"message,omitempty"`
	Delta        *ChatMessage `json:"delta,omitempty"`
	FinishReason string       `json:"finish_reason"`
}

// UsageInfo represents token usage information.
type UsageInfo struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// ResponseCreateResponse represents an OpenAI responses API response.
type ResponseCreateResponse struct {
	ID     string           `json:"id"`
	Object string           `json:"object"` // "response" or "response.output_text.delta"
	Model  string           `json:"model"`
	Output []ResponseOutput `json:"output"`
	Usage  *UsageInfo       `json:"usage,omitempty"`
}

// ResponseOutput represents an output item in a responses API response.
type ResponseOutput struct {
	ID      string            `json:"id"`
	Type    string            `json:"type"` // "message"
	Role    string            `json:"role"`
	Content []ResponseContent `json:"content"`
}

// ResponseContent represents a content item in a responses API output.
type ResponseContent struct {
	Type  string `json:"type"` // "output_text"
	Text  string `json:"text"`
	Delta string `json:"delta,omitempty"`
}

// ----- Helper functions -----

// contentPart represents a single part of an OpenAI multimodal content
// array (the "content" field as a list of typed parts rather than a string).
type contentPart struct {
	Type     string    `json:"type"`
	Text     string    `json:"text"`
	ImageURL *imageURL `json:"image_url"`
}

// imageURL is the image_url part of an OpenAI content array.
type imageURL struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

// parseContent parses an OpenAI message content field, which may be either
// a plain string or an array of content parts (text + image_url). It returns
// the concatenated text and any image attachments decoded from data URLs.
// Non-data image URLs (e.g. http://) are skipped for now.
func parseContent(raw json.RawMessage) (text string, attachments []proto.Attachment) {
	if raw == nil {
		return "", nil
	}
	// Try a plain string first (the common case).
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s, nil
	}
	// Try an array of content parts.
	var parts []contentPart
	if err := json.Unmarshal(raw, &parts); err != nil {
		return "", nil
	}
	var sb strings.Builder
	for _, p := range parts {
		switch p.Type {
		case "text":
			if p.Text == "" {
				continue
			}
			if sb.Len() > 0 {
				sb.WriteString("\n")
			}
			sb.WriteString(p.Text)
		case "image_url":
			if p.ImageURL == nil {
				continue
			}
			if att, ok := dataURLToAttachment(p.ImageURL.URL); ok {
				attachments = append(attachments, att)
			}
		}
	}
	return sb.String(), attachments
}

// dataURLToAttachment decodes a data URL (data:<mime>[;base64],<data>) into a
// proto Attachment. It returns ok=false for anything that is not a data URL
// (e.g. an http(s) image URL), which callers skip.
func dataURLToAttachment(rawURL string) (proto.Attachment, bool) {
	if !strings.HasPrefix(rawURL, "data:") {
		return proto.Attachment{}, false
	}
	seg := strings.SplitN(rawURL, ",", 2)
	if len(seg) != 2 {
		return proto.Attachment{}, false
	}
	header := seg[0]  // "data:image/png;base64"
	payload := seg[1] // the encoded bytes
	mediatype := strings.TrimPrefix(header, "data:")
	isBase64 := strings.HasSuffix(mediatype, ";base64")
	mediatype = strings.TrimSuffix(mediatype, ";base64")
	// Strip any media type parameters (e.g. ;charset=utf-8) so the base type
	// matches the exact comparisons used in attachment classification.
	if idx := strings.Index(mediatype, ";"); idx >= 0 {
		mediatype = mediatype[:idx]
	}
	if mediatype == "" {
		mediatype = "text/plain"
	}

	var content []byte
	var err error
	if isBase64 {
		content, err = decodeBase64Tolerant(payload)
	} else {
		// Use PathUnescape, not QueryUnescape: data-URL payloads are
		// percent-encoded, where a literal "+" is a plus sign, not a space.
		decoded, uerr := url.PathUnescape(payload)
		if uerr != nil {
			err = uerr
		} else {
			content = []byte(decoded)
		}
	}
	if err != nil {
		return proto.Attachment{}, false
	}
	return proto.Attachment{
		FileName: fileNameFromMime(mediatype),
		MimeType: mediatype,
		Content:  content,
	}, true
}

// decodeBase64Tolerant decodes base64, tolerating standard, URL-safe, and
// unpadded variants that third-party clients may emit.
func decodeBase64Tolerant(s string) ([]byte, error) {
	if data, err := base64.StdEncoding.DecodeString(s); err == nil {
		return data, nil
	}
	if data, err := base64.URLEncoding.DecodeString(s); err == nil {
		return data, nil
	}
	if data, err := base64.RawStdEncoding.DecodeString(s); err == nil {
		return data, nil
	}
	if data, err := base64.RawURLEncoding.DecodeString(s); err == nil {
		return data, nil
	}
	return nil, fmt.Errorf("invalid base64 content")
}

// fileNameFromMime derives a reasonable file name from a media type.
func fileNameFromMime(mime string) string {
	ext := "bin"
	switch {
	case strings.HasPrefix(mime, "image/"):
		ext = strings.TrimPrefix(mime, "image/")
	case mime == "application/pdf":
		ext = "pdf"
	case strings.HasPrefix(mime, "text/"):
		ext = strings.TrimPrefix(mime, "text/")
	}
	if ext == "" {
		ext = "bin"
	}
	return "attachment." + ext
}

// extractPrompt stitches all messages from an OpenAI messages array into a
// single prompt string with role prefixes. This preserves conversation
// history so the agent sees the full context, not just the last user message.
// Only the text portions of each message are stitched; images are handled
// separately via extractLastUserAttachments.
func extractPrompt(messages []ChatMessage) string {
	var sb strings.Builder
	for _, msg := range messages {
		if msg.Role == "" || msg.Content == nil {
			continue
		}
		text, _ := parseContent(msg.Content)
		if text == "" {
			continue
		}
		if sb.Len() > 0 {
			sb.WriteByte('\n')
		}
		switch msg.Role {
		case "system":
			sb.WriteString("System: ")
		case "assistant":
			sb.WriteString("Assistant: ")
		case "user":
			sb.WriteString("User: ")
		default:
			sb.WriteString(msg.Role + ": ")
		}
		sb.WriteString(text)
	}
	return sb.String()
}

// extractLastUserMessage returns the text of the last user message in the
// array, or empty string if none found. This is used for persistence so we
// don't store the stitched prompt (which would duplicate conversation history).
func extractLastUserMessage(messages []ChatMessage) string {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "user" {
			text, _ := parseContent(messages[i].Content)
			return text
		}
	}
	return ""
}

// extractLastUserAttachments returns the image attachments found in the last
// user message, or nil if there are none. This lets OpenAI-compatible clients
// send images (as data URLs) and have them reach the model.
func extractLastUserAttachments(messages []ChatMessage) []proto.Attachment {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "user" {
			_, attachments := parseContent(messages[i].Content)
			return attachments
		}
	}
	return nil
}

// extractSystemPrompt extracts the system message from an OpenAI messages array,
// if one is present. Returns empty string if no system message is found.
func extractSystemPrompt(messages []ChatMessage) string {
	for _, msg := range messages {
		if msg.Role == "system" {
			var text string
			if err := json.Unmarshal(msg.Content, &text); err == nil {
				return text
			}
		}
	}
	return ""
}
