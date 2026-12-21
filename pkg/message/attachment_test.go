package message

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestIsText(t *testing.T) {
	t.Parallel()
	assert.True(t, Attachment{MimeType: "text/plain"}.IsText())
	assert.True(t, Attachment{MimeType: "text/markdown"}.IsText())
	assert.True(t, Attachment{MimeType: "text/csv"}.IsText())
	assert.False(t, Attachment{MimeType: "image/png"}.IsText())
	assert.False(t, Attachment{MimeType: "application/json"}.IsText())
}

func TestIsTextLike(t *testing.T) {
	t.Parallel()
	tests := []struct {
		mime string
		want bool
	}{
		{"text/plain", true},
		{"text/markdown", true},
		{"text/csv", true},
		{"application/json", true},
		{"application/xml", true},
		{"image/svg+xml", true},
		{"image/png", false},
		{"image/jpeg", false},
		{"application/pdf", false},
		{"application/octet-stream", false},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, Attachment{MimeType: tt.mime}.IsTextLike(), "mime=%s", tt.mime)
	}
}

func TestIsSupportedFile(t *testing.T) {
	t.Parallel()
	tests := []struct {
		mime string
		want bool
	}{
		{"image/png", true},
		{"image/jpeg", true},
		{"image/gif", true},
		{"image/webp", true},
		{"application/pdf", true},
		{"image/svg+xml", false}, // SVG is text-like, not a binary file
		{"text/plain", false},
		{"application/json", false},
		{"application/octet-stream", false},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, Attachment{MimeType: tt.mime}.IsSupportedFile(), "mime=%s", tt.mime)
	}
}

func TestContainsTextAttachment(t *testing.T) {
	t.Parallel()
	assert.True(t, ContainsTextAttachment([]Attachment{
		{MimeType: "image/png"},
		{MimeType: "text/plain"},
	}))
	assert.True(t, ContainsTextAttachment([]Attachment{
		{MimeType: "application/json"}, // text-like counts
	}))
	assert.False(t, ContainsTextAttachment([]Attachment{
		{MimeType: "image/png"},
		{MimeType: "application/pdf"},
	}))
	assert.False(t, ContainsTextAttachment(nil))
}