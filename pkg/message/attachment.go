package message

import (
	"slices"
	"strings"
)

type Attachment struct {
	FilePath string
	FileName string
	MimeType string
	Content  []byte
}

func (a Attachment) IsText() bool     { return strings.HasPrefix(a.MimeType, "text/") }
func (a Attachment) IsImage() bool    { return strings.HasPrefix(a.MimeType, "image/") }
func (a Attachment) IsMarkdown() bool { return a.MimeType == "text/markdown" }

// IsTextLike reports whether the attachment should be inlined into the
// prompt as text rather than sent as a binary FilePart. Besides proper
// text/* types, this includes structured/textual formats that providers
// do not accept as FilePart (application/json, application/xml,
// image/svg+xml).
func (a Attachment) IsTextLike() bool {
	if a.IsText() {
		return true
	}
	switch a.MimeType {
	case "application/json", "application/xml", "image/svg+xml":
		return true
	}
	return false
}

// IsSupportedFile reports whether the attachment's media type can be sent
// to the provider as a binary FilePart. The fantasy provider only accepts
// raster images (image/* except SVG) and application/pdf; every other type
// must be inlined as text or skipped.
func (a Attachment) IsSupportedFile() bool {
	if a.MimeType == "image/svg+xml" {
		return false
	}
	if strings.HasPrefix(a.MimeType, "image/") {
		return true
	}
	return a.MimeType == "application/pdf"
}

// ContainsTextAttachment returns true if any of the attachments is a text
// or text-like attachment (i.e. one that will be inlined into the prompt).
func ContainsTextAttachment(attachments []Attachment) bool {
	return slices.ContainsFunc(attachments, func(a Attachment) bool {
		return a.IsTextLike()
	})
}
