package tools

import (
	"bufio"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"hash/crc32"
	"html/template"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"charm.land/fantasy"
	"github.com/hackafterdark/phosphor/internal/filepathext"
	"github.com/hackafterdark/phosphor/internal/fsext"
	"github.com/hackafterdark/phosphor/internal/workspaceindex"
	"github.com/hackafterdark/phosphor/pkg/filetracker"
	"github.com/hackafterdark/phosphor/pkg/lsp"
	"github.com/hackafterdark/phosphor/pkg/otel"
	"github.com/hackafterdark/phosphor/pkg/permission"
	"github.com/hackafterdark/phosphor/pkg/phosphordocs"
	"github.com/hackafterdark/phosphor/pkg/skills"
	"go.opentelemetry.io/otel/attribute"
)

//go:embed view.md.tpl
var viewDescriptionTmpl []byte

var viewDescriptionTpl = template.Must(
	template.New("viewDescription").
		Parse(string(viewDescriptionTmpl)),
)

// isDocExt checks if the file extension is a supported document format.
func isDocExt(ext string) bool {
	switch ext {
	case ".pdf", ".docx", ".doc", ".xlsx", ".xls", ".rtf", ".html", ".htm", ".xml":
		return true
	default:
		return false
	}
}

type viewDescriptionData struct {
	DefaultReadLimit int
	MaxViewSizeKB    int
}

func viewDescription() string {
	return renderTemplate(viewDescriptionTpl, viewDescriptionData{
		DefaultReadLimit: DefaultReadLimit,
		MaxViewSizeKB:    MaxViewSize / 1024,
	})
}

type ViewParams struct {
	FilePath    string `json:"file_path" description:"The path to the file to read"`
	Offset      int    `json:"offset,omitempty" description:"The line number to start reading from (0-based)"`
	Limit       int    `json:"limit,omitempty" description:"The number of lines to read (defaults to 200)"`
	Summarize   bool   `json:"summarize,omitempty" description:"If true and tree-sitter is available, returns a file outline containing only public function/struct signatures instead of the full content"`
	UseHashline bool   `json:"use_hashline,omitempty" description:"If true, prefixes lines with a CRC32 checksum of their contents in the format '<line_number>:<hash>|'"`
}

type ViewPermissionsParams struct {
	FilePath string `json:"file_path"`
	Offset   int    `json:"offset"`
	Limit    int    `json:"limit"`
}

type ViewResourceType string

const (
	ViewResourceUnset ViewResourceType = ""
	ViewResourceSkill ViewResourceType = "skill"
	ViewResourceDocs  ViewResourceType = "docs"
)

type ViewResponseMetadata struct {
	FilePath            string           `json:"file_path"`
	Content             string           `json:"content"`
	ResourceType        ViewResourceType `json:"resource_type,omitempty"`
	ResourceName        string           `json:"resource_name,omitempty"`
	ResourceDescription string           `json:"resource_description,omitempty"`
}

const (
	ViewToolName     = "view"
	MaxViewSize      = 200 * 1024 // 200KB
	DefaultReadLimit = 200
	MaxLineLength    = 2000
)

type contentTooLargeError struct {
	Size int
	Max  int
}

func (e contentTooLargeError) Error() string {
	return fmt.Sprintf("content section is too large (%d bytes). Maximum size is %d bytes", e.Size, e.Max)
}

func NewViewTool(
	lspManager *lsp.Manager,
	permissions permission.Service,
	filetracker filetracker.Service,
	skillTracker *skills.Tracker,
	workingDir string,
	policy *Policy,
	skillsPaths ...string,
) fantasy.AgentTool {
	return fantasy.NewParallelAgentTool(
		ViewToolName,
		viewDescription(),
		func(ctx context.Context, params ViewParams, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
			ctx, span := otel.StartSpan(ctx, "execute_tool view")
			defer span.End()
			span.SetAttributes(
				attribute.String("gen_ai.tool.name", ViewToolName),
				attribute.String("gen_ai.tool.call.id", call.ID),
				attribute.String("gen_ai.tool.call.arguments", RedactTraceArg(call.Input)),
			)
			if params.FilePath == "" {
				return fantasy.NewTextErrorResponse("file_path is required"), nil
			}

			// Handle builtin skill files (phosphor: prefix).
			if strings.HasPrefix(params.FilePath, skills.BuiltinPrefix) {
				resp, err := readBuiltinFile(params, skillTracker)
				return resp, err
			}

			// Handle embedded documentation files (phosphor://docs/ prefix). Served
			// from the binary, so they resolve from any workspace without touching
			// disk. Kept side-effect-free: no permission gate, filetracker, or LSP
			// diagnostics, and handled ahead of the workspace bounds check.
			if phosphordocs.IsDocsPath(params.FilePath) {
				return readDocsFile(params), nil
			}

			// Handle relative paths
			filePath := filepathext.SmartJoin(workingDir, params.FilePath)

			// Enforce workspace bounds
			absWorkingDir, err := filepath.Abs(workingDir)
			if err != nil {
				return fantasy.ToolResponse{}, fmt.Errorf("error resolving working directory: %w", err)
			}

			absFilePath, err := filepath.Abs(filePath)
			if err != nil {
				return fantasy.ToolResponse{}, fmt.Errorf("error resolving file path: %w", err)
			}

			if !filepathext.IsInside(absFilePath, absWorkingDir) {
				return fantasy.NewTextErrorResponse(fmt.Sprintf("Security violation: path %s is outside workspace", absFilePath)), nil
			}
			filePath = absFilePath

			// Check if file exists
			fileInfo, err := os.Stat(filePath)
			if err != nil {
				if os.IsNotExist(err) {
					// Try to offer suggestions for similarly named files
					dir := filepath.Dir(filePath)
					base := filepath.Base(filePath)

					dirEntries, dirErr := os.ReadDir(dir)
					if dirErr == nil {
						var suggestions []string
						for _, entry := range dirEntries {
							if strings.Contains(strings.ToLower(entry.Name()), strings.ToLower(base)) ||
								strings.Contains(strings.ToLower(base), strings.ToLower(entry.Name())) {
								suggestions = append(suggestions, filepath.Join(dir, entry.Name()))
								if len(suggestions) >= 3 {
									break
								}
							}
						}

						if len(suggestions) > 0 {
							return fantasy.NewTextErrorResponse(fmt.Sprintf("File not found: %s\n\nDid you mean one of these?\n%s",
								filePath, strings.Join(suggestions, "\n"))), nil
						}
					}

					return fantasy.NewTextErrorResponse(fmt.Sprintf("File not found: %s", filePath)), nil
				}
				return fantasy.ToolResponse{}, fmt.Errorf("error accessing file: %w", err)
			}

			// Check if it's a directory
			if fileInfo.IsDir() {
				return fantasy.NewTextErrorResponse(fmt.Sprintf("Path is a directory, not a file: %s", filePath)), nil
			}

			// Set default limit if not provided
			if params.Limit <= 0 {
				params.Limit = DefaultReadLimit
			}

			isSupportedImage, mimeType := getImageMimeType(filePath)
			if isSupportedImage {
				if fileInfo.Size() > MaxViewSize {
					return fantasy.NewTextErrorResponse(fmt.Sprintf("Image file is too large (%d bytes). Maximum size is %d bytes",
						fileInfo.Size(), MaxViewSize)), nil
				}
				if !GetSupportsImagesFromContext(ctx) {
					modelName := GetModelNameFromContext(ctx)
					return fantasy.NewTextErrorResponse(fmt.Sprintf("This model (%s) does not support image data.", modelName)), nil
				}

				imageData, readErr := os.ReadFile(filePath)
				if readErr != nil {
					return fantasy.ToolResponse{}, fmt.Errorf("error reading image file: %w", readErr)
				}

				// Some tools save files with a mismatched extension
				// (e.g. pinchtab writes JPEG bytes to a .png file).
				// Providers like Anthropic strictly validate the
				// media type against the base64 magic bytes and 400
				// on mismatch, so prefer the sniffed type whenever
				// it identifies a supported image format.
				mimeType = sniffImageMimeType(imageData, mimeType)

				return fantasy.NewImageResponse(imageData, mimeType), nil
			}

			if params.Summarize {
				fileBytes, readErr := os.ReadFile(filePath)
				if readErr != nil {
					return fantasy.ToolResponse{}, fmt.Errorf("error reading file: %w", readErr)
				}
				var outline string
				var outlineErr error
				if isSitterAvailable() {
					outline, outlineErr = generateOutline(fileBytes, filePath)
				} else {
					outline, outlineErr = generateOutlineFallback(fileBytes, filePath)
					outline = "[Tree-sitter unavailable, showing regex-based outline fallback]\n" + outline
				}
				if outlineErr != nil {
					return fantasy.ToolResponse{}, fmt.Errorf("failed to generate outline: %w", outlineErr)
				}
				outline = redactReadContent(outline, filePath, "view", policy)
				outline = DefangSpecialTokens(outline)
				output := "<file_outline>\n" + outline + "\n</file_outline>\n"
				return fantasy.WithResponseMetadata(
					fantasy.NewTextResponse(output),
					ViewResponseMetadata{
						FilePath: filePath,
						Content:  outline,
					},
				), nil
			}

			// Read the file content
			content, hasMore, err := readTextFile(filePath, params.Offset, params.Limit, MaxViewSize)
			if err != nil {
				var tooLarge contentTooLargeError
				if errors.As(err, &tooLarge) {
					return fantasy.NewTextErrorResponse(fmt.Sprintf("Content section is too large (%d bytes). Maximum size is %d bytes",
						tooLarge.Size, tooLarge.Max)), nil
				}
				return fantasy.ToolResponse{}, fmt.Errorf("error reading file: %w", err)
			}

			// Drop a leading UTF-8 BOM so displayed content and hashline tags
			// match the BOM-stripped representation the edit tools verify against.
			content, _ = fsext.StripUTF8BOM(content)

			ext := strings.ToLower(filepath.Ext(filePath))
			if !utf8.ValidString(content) || isDocExt(ext) {
				// Try document conversion for binary formats.
				data, readErr := os.ReadFile(filePath)
				if readErr == nil {
					converted, convErr := workspaceindex.ConvertDocument(data, ext)
					if convErr != nil {
						return fantasy.NewTextErrorResponse(fmt.Sprintf("Document conversion failed: %v", convErr)), nil
					}
					if converted != "" {
						content = converted
						hasMore = false
					}
				}
				if !utf8.ValidString(content) {
					return fantasy.NewTextErrorResponse("File content is not valid UTF-8"), nil
				}
			}

			// Scrub credentials from the file body before it is line-numbered into
			// the response or copied into metadata, so it never enters the transcript.
			content = redactReadContent(content, filePath, "view", policy)
			content = DefangSpecialTokens(content)

			openInLSPs(ctx, lspManager, filePath)
			waitForLSPDiagnostics(ctx, lspManager, filePath, 300*time.Millisecond)
			output := "<file>\n"
			output += addLineNumbers(content, params.Offset+1, params.UseHashline)

			if hasMore {
				output += fmt.Sprintf("\n\n(File has more lines. Use 'offset' parameter to read beyond line %d)",
					params.Offset+len(strings.Split(content, "\n")))
			}
			output += "\n</file>\n"
			output += getDiagnostics(filePath, lspManager)
			sessionID := GetSessionFromContext(ctx)
			if sessionID != "" {
				filetracker.RecordRead(ctx, sessionID, filePath)
			}

			meta := ViewResponseMetadata{
				FilePath: filePath,
				Content:  content,
			}

			return fantasy.WithResponseMetadata(
				fantasy.NewTextResponse(output),
				meta,
			), nil
		},
	)
}

func addLineNumbers(content string, startLine int, useHashline bool) string {
	if content == "" {
		return ""
	}

	lines := strings.Split(content, "\n")

	var result []string
	for i, line := range lines {
		line = strings.TrimSuffix(line, "\r")

		lineNum := i + startLine
		numStr := fmt.Sprintf("%d", lineNum)

		var prefix string
		if useHashline {
			hashVal := crc32.ChecksumIEEE([]byte(line))
			paddedNum := numStr
			if len(numStr) < 6 {
				paddedNum = fmt.Sprintf("%6s", numStr)
			}
			prefix = fmt.Sprintf("%s:%08x", paddedNum, hashVal)
		} else {
			prefix = numStr
		}

		if useHashline || len(prefix) >= 6 {
			result = append(result, fmt.Sprintf("%s|%s", prefix, line))
		} else {
			paddedPrefix := fmt.Sprintf("%6s", prefix)
			result = append(result, fmt.Sprintf("%s|%s", paddedPrefix, line))
		}
	}

	return strings.Join(result, "\n")
}

func readTextFile(filePath string, offset, limit, maxContentSize int) (string, bool, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return "", false, err
	}
	defer file.Close()

	reader := bufio.NewReader(file)
	skipped := 0
	for skipped < offset {
		_, err := reader.ReadString('\n')
		if err != nil {
			if err == io.EOF {
				return "", false, nil
			}
			return "", false, err
		}
		skipped++
	}

	lines := make([]string, 0, min(limit, DefaultReadLimit))
	contentSize := 0

	for len(lines) < limit {
		lineText, err := reader.ReadString('\n')
		if err != nil && err != io.EOF {
			return "", false, err
		}
		lineText = strings.TrimSuffix(lineText, "\n")
		lineText = strings.TrimSuffix(lineText, "\r")
		if len(lineText) > MaxLineLength {
			lineText = lineText[:MaxLineLength] + "..."
		}
		projectedSize := contentSize + len(lineText)
		if len(lines) > 0 {
			projectedSize++
		}
		if maxContentSize > 0 && projectedSize > maxContentSize {
			return "", false, contentTooLargeError{Size: projectedSize, Max: maxContentSize}
		}
		contentSize = projectedSize
		lines = append(lines, lineText)
		if err == io.EOF {
			break
		}
	}

	// Peek one more line only when we filled the limit.
	hasMore := false
	if len(lines) == limit {
		lineText, peekErr := reader.ReadString('\n')
		hasMore = len(lineText) > 0 || peekErr == nil
	}

	return strings.Join(lines, "\n"), hasMore, nil
}

func getImageMimeType(filePath string) (bool, string) {
	ext := strings.ToLower(filepath.Ext(filePath))
	switch ext {
	case ".jpg", ".jpeg":
		return true, "image/jpeg"
	case ".png":
		return true, "image/png"
	case ".gif":
		return true, "image/gif"
	case ".webp":
		return true, "image/webp"
	default:
		return false, ""
	}
}

// sniffImageMimeType returns the content-sniffed MIME type when it identifies
// a supported image format. Otherwise it returns the provided fallback, which
// is usually the extension-derived type. Providers that validate the image
// media type against the base64 magic bytes (e.g. Anthropic) reject mismatched
// requests with a 400, so trusting the filename alone is unsafe.
func sniffImageMimeType(data []byte, fallback string) string {
	sniffed := http.DetectContentType(data)
	// http.DetectContentType may return the MIME with a ";" parameter
	// (e.g. "image/svg+xml; charset=utf-8") although current image sniffers
	// return bare types; strip defensively.
	if i := strings.IndexByte(sniffed, ';'); i >= 0 {
		sniffed = strings.TrimSpace(sniffed[:i])
	}
	switch sniffed {
	case "image/jpeg", "image/png", "image/gif", "image/webp":
		return sniffed
	}
	return fallback
}

// readBuiltinFile reads a file from the embedded builtin skills filesystem.
func readBuiltinFile(params ViewParams, skillTracker *skills.Tracker) (fantasy.ToolResponse, error) {
	embeddedPath := "builtin/" + strings.TrimPrefix(params.FilePath, skills.BuiltinPrefix)
	builtinFS := skills.BuiltinFS()

	data, err := fs.ReadFile(builtinFS, embeddedPath)
	if err != nil {
		return fantasy.NewTextErrorResponse(fmt.Sprintf("Builtin file not found: %s", params.FilePath)), nil
	}

	content := string(data)
	if !utf8.ValidString(content) {
		return fantasy.NewTextErrorResponse("File content is not valid UTF-8"), nil
	}

	limit := params.Limit
	if limit <= 0 {
		limit = 1000000 // Effectively no limit for skill files.
	}

	lines := strings.Split(content, "\n")
	offset := min(params.Offset, len(lines))
	lines = lines[offset:]

	hasMore := len(lines) > limit
	if hasMore {
		lines = lines[:limit]
	}

	output := "<file>\n"
	output += addLineNumbers(strings.Join(lines, "\n"), offset+1, params.UseHashline)
	if hasMore {
		output += fmt.Sprintf("\n\n(File has more lines. Use 'offset' parameter to read beyond line %d)",
			offset+len(lines))
	}
	output += "\n</file>\n"

	meta := ViewResponseMetadata{
		FilePath: params.FilePath,
		Content:  strings.Join(lines, "\n"),
	}
	if skill, err := skills.ParseContent(data); err == nil {
		meta.ResourceType = ViewResourceSkill
		meta.ResourceName = skill.Name
		meta.ResourceDescription = skill.Description
		skillTracker.MarkLoaded(skill.Name)
	}

	return fantasy.WithResponseMetadata(
		fantasy.NewTextResponse(output),
		meta,
	), nil
}

// readDocsFile serves an embedded documentation file from the binary. It mirrors
// readBuiltinFile but is bounded by DefaultReadLimit (a single doc must not be able
// to flood a turn) and stays side-effect-free: it never runs the permission gate,
// records into the file tracker, or triggers LSP diagnostics, because an embedded
// doc is read-only product help rather than a workspace file.
func readDocsFile(params ViewParams) fantasy.ToolResponse {
	data, ok := phosphordocs.ReadFile(params.FilePath)
	if !ok {
		return fantasy.NewTextErrorResponse(fmt.Sprintf(
			"Embedded doc not found: %s. Use the phosphor_docs tool to search the corpus, or open %sREADME.md for the index.",
			params.FilePath, phosphordocs.DocsPrefix))
	}

	content := string(data)
	if !utf8.ValidString(content) {
		return fantasy.NewTextErrorResponse("Doc content is not valid UTF-8")
	}

	limit := params.Limit
	if limit <= 0 {
		limit = DefaultReadLimit
	}

	lines := strings.Split(content, "\n")
	offset := min(params.Offset, len(lines))
	lines = lines[offset:]

	hasMore := len(lines) > limit
	if hasMore {
		lines = lines[:limit]
	}

	output := "<file>\n"
	output += addLineNumbers(strings.Join(lines, "\n"), offset+1, params.UseHashline)
	if hasMore {
		output += fmt.Sprintf("\n\n(File has more lines. Use 'offset' parameter to read beyond line %d)",
			offset+len(lines))
	}
	output += "\n</file>\n"

	meta := ViewResponseMetadata{
		FilePath:     params.FilePath,
		Content:      strings.Join(lines, "\n"),
		ResourceType: ViewResourceDocs,
		ResourceName: phosphordocs.RelFromVirtual(params.FilePath),
	}
	return fantasy.WithResponseMetadata(fantasy.NewTextResponse(output), meta)
}
