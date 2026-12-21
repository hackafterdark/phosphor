package openai

import (
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseContent_String(t *testing.T) {
	t.Parallel()
	text, attachments := parseContent(json.RawMessage(`"Hello world"`))
	assert.Equal(t, "Hello world", text)
	assert.Empty(t, attachments)
}

func TestParseContent_TextParts(t *testing.T) {
	t.Parallel()
	raw := json.RawMessage(`[
		{"type": "text", "text": "What is in this image?"},
		{"type": "text", "text": "Be specific."}
	]`)
	text, attachments := parseContent(raw)
	assert.Equal(t, "What is in this image?\nBe specific.", text)
	assert.Empty(t, attachments)
}

func TestParseContent_ImageDataURL(t *testing.T) {
	t.Parallel()
	// 1x1 transparent PNG.
	pngBytes := []byte{
		0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
		0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
	}
	encoded := base64.StdEncoding.EncodeToString(pngBytes)
	raw := json.RawMessage(`[
		{"type": "text", "text": "Describe this"},
		{"type": "image_url", "image_url": {"url": "data:image/png;base64,` + encoded + `"}}
	]`)

	text, attachments := parseContent(raw)
	assert.Equal(t, "Describe this", text)
	require.Len(t, attachments, 1)
	assert.Equal(t, "image/png", attachments[0].MimeType)
	assert.Equal(t, pngBytes, attachments[0].Content)
}

func TestParseContent_MultipleImages(t *testing.T) {
	t.Parallel()
	img1 := base64.StdEncoding.EncodeToString([]byte("first-image-bytes"))
	img2 := base64.StdEncoding.EncodeToString([]byte("second-image-bytes"))
	raw := json.RawMessage(`[
		{"type": "image_url", "image_url": {"url": "data:image/png;base64,` + img1 + `"}},
		{"type": "image_url", "image_url": {"url": "data:image/jpeg;base64,` + img2 + `"}}
	]`)

	text, attachments := parseContent(raw)
	assert.Equal(t, "", text)
	require.Len(t, attachments, 2)
	assert.Equal(t, "image/png", attachments[0].MimeType)
	assert.Equal(t, "image/jpeg", attachments[1].MimeType)
}

func TestParseContent_HttpURLSkipped(t *testing.T) {
	t.Parallel()
	raw := json.RawMessage(`[
		{"type": "text", "text": "Look at this"},
		{"type": "image_url", "image_url": {"url": "https://example.com/image.png"}}
	]`)
	text, attachments := parseContent(raw)
	assert.Equal(t, "Look at this", text)
	// http URLs are not downloaded; they are skipped.
	assert.Empty(t, attachments)
}

func TestParseContent_InvalidJSON(t *testing.T) {
	t.Parallel()
	text, attachments := parseContent(json.RawMessage(`{"not": "valid"}`))
	assert.Equal(t, "", text)
	assert.Empty(t, attachments)
}

func TestDataURLToAttachment(t *testing.T) {
	t.Parallel()
	t.Run("base64 png", func(t *testing.T) {
		data := base64.StdEncoding.EncodeToString([]byte("hello"))
		att, ok := dataURLToAttachment("data:image/png;base64," + data)
		require.True(t, ok)
		assert.Equal(t, "image/png", att.MimeType)
		assert.Equal(t, []byte("hello"), att.Content)
	})
	t.Run("url-safe base64", func(t *testing.T) {
		// Use a payload that produces URL-safe characters (+ and /).
		data := base64.URLEncoding.EncodeToString([]byte{0xFB, 0xFF, 0xFE, 0x02})
		att, ok := dataURLToAttachment("data:image/webp;base64," + data)
		require.True(t, ok)
		assert.Equal(t, "image/webp", att.MimeType)
	})
	t.Run("non-data url", func(t *testing.T) {
		_, ok := dataURLToAttachment("https://example.com/img.png")
		assert.False(t, ok)
	})
	t.Run("invalid base64", func(t *testing.T) {
		_, ok := dataURLToAttachment("data:image/png;base64,!!!invalid!!!")
		assert.False(t, ok)
	})
	t.Run("media type with charset parameter", func(t *testing.T) {
		// The ;charset parameter must be stripped so the base type matches
		// the exact comparisons used in attachment classification.
		svg := base64.StdEncoding.EncodeToString([]byte("<svg>hi</svg>"))
		att, ok := dataURLToAttachment("data:image/svg+xml;charset=utf-8;base64," + svg)
		require.True(t, ok)
		assert.Equal(t, "image/svg+xml", att.MimeType)
	})
	t.Run("percent-encoded payload preserves plus", func(t *testing.T) {
		// Non-base64 data URLs are percent-encoded; a literal "+" must stay
		// a plus sign, not become a space (QueryUnescape would corrupt it).
		att, ok := dataURLToAttachment("data:text/plain,%3Csvg%3E1+1%3C/svg%3E")
		require.True(t, ok)
		assert.Equal(t, "<svg>1+1</svg>", string(att.Content))
		assert.Equal(t, "text/plain", att.MimeType)
	})
}

func TestDecodeBase64Tolerant(t *testing.T) {
	t.Parallel()
	original := []byte("The quick brown fox")

	t.Run("standard", func(t *testing.T) {
		enc := base64.StdEncoding.EncodeToString(original)
		got, err := decodeBase64Tolerant(enc)
		require.NoError(t, err)
		assert.Equal(t, original, got)
	})
	t.Run("url-safe", func(t *testing.T) {
		enc := base64.URLEncoding.EncodeToString(original)
		got, err := decodeBase64Tolerant(enc)
		require.NoError(t, err)
		assert.Equal(t, original, got)
	})
	t.Run("raw unpadded", func(t *testing.T) {
		enc := base64.RawStdEncoding.EncodeToString(original)
		got, err := decodeBase64Tolerant(enc)
		require.NoError(t, err)
		assert.Equal(t, original, got)
	})
	t.Run("invalid", func(t *testing.T) {
		_, err := decodeBase64Tolerant("not valid base64 !!!")
		assert.Error(t, err)
	})
}

func TestExtractLastUserAttachments(t *testing.T) {
	t.Parallel()
	imgData := base64.StdEncoding.EncodeToString([]byte("image-content"))
	messages := []ChatMessage{
		{Role: "system", Content: json.RawMessage(`"You are helpful"`)},
		{Role: "user", Content: json.RawMessage(`"Hello"`)},
		{Role: "assistant", Content: json.RawMessage(`"Hi there"`)},
		{Role: "user", Content: json.RawMessage(`[
			{"type": "text", "text": "What is this?"},
			{"type": "image_url", "image_url": {"url": "data:image/png;base64,` + imgData + `"}}
		]`)},
	}

	attachments := extractLastUserAttachments(messages)
	require.Len(t, attachments, 1)
	assert.Equal(t, "image/png", attachments[0].MimeType)
	assert.Equal(t, []byte("image-content"), attachments[0].Content)
}

func TestExtractLastUserMessage_Multimodal(t *testing.T) {
	t.Parallel()
	messages := []ChatMessage{
		{Role: "user", Content: json.RawMessage(`[
			{"type": "text", "text": "Describe this image"},
			{"type": "image_url", "image_url": {"url": "data:image/png;base64,AAAA"}}
		]`)},
	}
	text := extractLastUserMessage(messages)
	assert.Equal(t, "Describe this image", text)
}

func TestExtractPrompt_Multimodal(t *testing.T) {
	t.Parallel()
	messages := []ChatMessage{
		{Role: "user", Content: json.RawMessage(`"First"`)},
		{Role: "user", Content: json.RawMessage(`[
			{"type": "text", "text": "Second with image"},
			{"type": "image_url", "image_url": {"url": "data:image/png;base64,AAAA"}}
		]`)},
	}
	result := extractPrompt(messages)
	assert.Contains(t, result, "User: First")
	assert.Contains(t, result, "User: Second with image")
}

// TestFullRequestPipeline simulates a realistic client request (as sent by an
// OpenAI SDK or Open WebUI) and verifies that all extraction helpers work
// together: the stitched prompt, the persisted user prompt, and the image
// attachments all come out correctly.
func TestFullRequestPipeline(t *testing.T) {
	t.Parallel()

	// A 2x2 red PNG in base64.
	png := base64.StdEncoding.EncodeToString([]byte{
		0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
		0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
	})

	messages := []ChatMessage{
		{Role: "system", Content: json.RawMessage(`"You are a helpful vision assistant."`)},
		{Role: "user", Content: json.RawMessage(`"What can you do?"`)},
		{Role: "assistant", Content: json.RawMessage(`"I can analyze images!"`)},
		{Role: "user", Content: json.RawMessage(`[
			{"type": "text", "text": "Describe this image in detail."},
			{"type": "image_url", "image_url": {"url": "data:image/png;base64,` + png + `", "detail": "auto"}}
		]`)},
	}

	// 1. The stitched prompt should include all text, skipping images.
	prompt := extractPrompt(messages)
	assert.Contains(t, prompt, "System: You are a helpful vision assistant.")
	assert.Contains(t, prompt, "User: What can you do?")
	assert.Contains(t, prompt, "Assistant: I can analyze images!")
	assert.Contains(t, prompt, "User: Describe this image in detail.")
	assert.NotContains(t, prompt, "base64")

	// 2. The persisted user prompt should be the last user message's text.
	userPrompt := extractLastUserMessage(messages)
	assert.Equal(t, "Describe this image in detail.", userPrompt)

	// 3. The image attachment should be extracted from the last user message.
	attachments := extractLastUserAttachments(messages)
	require.Len(t, attachments, 1)
	assert.Equal(t, "image/png", attachments[0].MimeType)
	assert.NotEmpty(t, attachments[0].Content)
}
