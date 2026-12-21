package proto_test

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/hackafterdark/phosphor/internal/proto"
	"github.com/stretchr/testify/require"
)

func TestAttachmentJSON(t *testing.T) {
	t.Parallel()

	original := proto.Attachment{
		FilePath: "test_path.png",
		FileName: "test_path.png",
		MimeType: "image/png",
		Content:  []byte("fake-binary-image-data-here-12345"),
	}

	data, err := json.Marshal(original)
	require.NoError(t, err)

	t.Logf("Serialized JSON: %s", string(data))

	var decoded proto.Attachment
	err = json.Unmarshal(data, &decoded)
	require.NoError(t, err)

	require.Equal(t, original.FilePath, decoded.FilePath)
	require.Equal(t, original.FileName, decoded.FileName)
	require.Equal(t, original.MimeType, decoded.MimeType)
	require.Equal(t, original.Content, decoded.Content)
}

// TestAttachmentJSON_URLSafeBase64 verifies that URL-safe base64 content
// (with - and _ instead of + and /) is accepted by the decoder.
func TestAttachmentJSON_URLSafeBase64(t *testing.T) {
	t.Parallel()

	raw := []byte{0xFB, 0xFF, 0xFE, 0x02, 0x03}
	urlSafe := base64.URLEncoding.EncodeToString(raw)

	payload := map[string]any{
		"file_name": "img.webp",
		"mime_type": "image/webp",
		"content":   urlSafe,
	}
	data, err := json.Marshal(payload)
	require.NoError(t, err)

	var decoded proto.Attachment
	require.NoError(t, json.Unmarshal(data, &decoded))
	require.Equal(t, raw, decoded.Content)
}

// TestAttachmentJSON_UnpaddedBase64 verifies that unpadded (raw) base64
// content is accepted by the decoder.
func TestAttachmentJSON_UnpaddedBase64(t *testing.T) {
	t.Parallel()

	raw := []byte("some image bytes here")
	unpadded := base64.RawStdEncoding.EncodeToString(raw)

	payload := map[string]any{
		"file_name": "img.png",
		"mime_type": "image/png",
		"content":   unpadded,
	}
	data, err := json.Marshal(payload)
	require.NoError(t, err)

	var decoded proto.Attachment
	require.NoError(t, json.Unmarshal(data, &decoded))
	require.Equal(t, raw, decoded.Content)
}

// TestAttachmentJSON_InvalidBase64 verifies that genuinely invalid base64
// returns an error rather than panicking or silently succeeding.
func TestAttachmentJSON_InvalidBase64(t *testing.T) {
	t.Parallel()

	payload := map[string]any{
		"file_name": "img.png",
		"mime_type": "image/png",
		"content":   "not valid base64 !!!",
	}
	data, err := json.Marshal(payload)
	require.NoError(t, err)

	var decoded proto.Attachment
	err = json.Unmarshal(data, &decoded)
	require.Error(t, err)
}

// TestToMessage_ReadsFileWhenContentEmpty verifies that ToMessage reads
// from FilePath when Content is empty.
func TestToMessage_ReadsFileWhenContentEmpty(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	filePath := filepath.Join(dir, "test.png")
	content := []byte("fake png data")
	require.NoError(t, os.WriteFile(filePath, content, 0o644))

	att := proto.Attachment{
		FilePath: filePath,
		FileName: "test.png",
		MimeType: "image/png",
		// Content intentionally empty; should be read from FilePath.
	}

	msg, err := att.ToMessage()
	require.NoError(t, err)
	require.Equal(t, content, msg.Content)
	require.Equal(t, filePath, msg.FilePath)
}

// TestToMessage_ErrorOnMissingFile verifies that ToMessage returns an error
// when FilePath points to a nonexistent file, instead of silently returning
// empty content.
func TestToMessage_ErrorOnMissingFile(t *testing.T) {
	t.Parallel()

	att := proto.Attachment{
		FilePath: "/nonexistent/path/to/file.png",
		FileName: "file.png",
		MimeType: "image/png",
	}

	_, err := att.ToMessage()
	require.Error(t, err)
	require.Contains(t, err.Error(), "failed to read attachment file")
}

// TestToMessage_PrefersContentOverFilePath verifies that when both Content
// and FilePath are set, Content wins and no disk read happens.
func TestToMessage_PrefersContentOverFilePath(t *testing.T) {
	t.Parallel()

	content := []byte("inline content")
	att := proto.Attachment{
		FilePath: "/nonexistent/path.png", // would fail if read
		FileName: "test.png",
		MimeType: "image/png",
		Content:  content,
	}

	msg, err := att.ToMessage()
	require.NoError(t, err)
	require.Equal(t, content, msg.Content)
}

// TestAttachmentsToMessage_ErrorPropagates verifies that a single bad
// attachment fails the whole batch with a descriptive error.
func TestAttachmentsToMessage_ErrorPropagates(t *testing.T) {
	t.Parallel()

	attachments := []proto.Attachment{
		{FileName: "good.png", MimeType: "image/png", Content: []byte("ok")},
		{FilePath: "/nonexistent/bad.png", FileName: "bad.png", MimeType: "image/png"},
	}

	_, err := proto.AttachmentsToMessage(attachments)
	require.Error(t, err)
	require.Contains(t, err.Error(), "attachment 1")
}
