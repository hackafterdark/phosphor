# Attachments

Attach files to a message and the model will be able to see them. This page
covers which file types are supported, how each one is handled, and how to
turn on attachment support for a model.

Related: [KEYBINDINGS.md](KEYBINDINGS.md) (TUI shortcuts),
[configuration/PROVIDERS_AND_MODELS.md](configuration/PROVIDERS_AND_MODELS.md)
(model config), [platform/openai-api.md](platform/openai-api.md) (HTTP API).

## How attachments are handled

Every attachment is classified by its MIME type, and one of three things
happens:

| Path | What happens | Model requirement |
|---|---|---|
| **Inlined as text** | Appended to your prompt as plain text | None — works with every model |
| **Sent as a file** | Sent to the model as a binary file part | Needs `supports_attachments: true` |
| **Skipped** | Dropped, with a warning in the log | — |

### Supported file types

| Category | Examples | Handling |
|---|---|---|
| Text | `.txt` `.md` `.csv` `.html` `.log`, source code | Inlined into the prompt |
| Structured text | `.json` `.xml` `.svg` | Inlined into the prompt as text |
| Images | `.png` `.jpg` `.gif` `.webp` | Sent as a file part; needs an attachment-capable model |
| PDF | `.pdf` | Sent as a file part; needs an attachment-capable model |
| Anything else | `.zip` `.docx` `.xlsx` `.mp3` `.mp4` | Skipped with a warning |

> **MIME types are sniffed from content, not extensions.** In the TUI,
> Phosphor inspects the file's bytes to decide its type. A file that does not
> sniff cleanly becomes `application/octet-stream` and is skipped.

## Enabling attachments for a model

Images and PDFs are only sent to models flagged as attachment-capable. Add
`supports_attachments: true` to the model entry under your provider's
`models` list:

```json
{
  "providers": {
    "my-vllm": {
      "models": [
        { "id": "llava-v1.6", "name": "LLaVA 1.6", "supports_attachments": true }
      ]
    }
  }
}
```

If the active model does not have this flag, image attachments are stripped —
and Phosphor logs a warning and (in the TUI) shows a notification, so you are
not left wondering where your image went.

Auto-discovered models cannot report vision capability, so enable it with
`discover_overrides`. See
[PROVIDERS_AND_MODELS.md](configuration/PROVIDERS_AND_MODELS.md#enabling-attachments-for-discovered-models).

## Adding attachments in the TUI

| Shortcut | Action |
|---|---|
| `ctrl+f` | Add an image attachment (picker or clipboard) |
| `ctrl+v` | Paste an image from the clipboard |
| `/` | Add a file attachment |
| `ctrl+alt+v` | Preview an attachment |
| `ctrl+r` | Enter attachment-delete mode |

See [KEYBINDINGS.md](KEYBINDINGS.md) for the full list.

## Sending attachments through the API

### OpenAI-compatible API

Use OpenAI's multimodal content format. Images go in `image_url` parts and
must be data URLs — remote `http(s)` URLs are not downloaded.

```json
{
  "messages": [
    {
      "role": "user",
      "content": [
        {"type": "text", "text": "What is in this image?"},
        {"type": "image_url", "image_url": {"url": "data:image/png;base64,iVBOR..."}}
      ]
    }
  ]
}
```

Details: [platform/openai-api.md](platform/openai-api.md#image-attachments).

### Workspace API

`POST /v1/workspaces/{id}/agent` accepts an `attachments` array. Each entry
carries a `file_name`, `mime_type`, and either inline `content` (base64) or a
`file_path`:

```json
{
  "session_id": "abc-123",
  "prompt": "Describe these files",
  "attachments": [
    {"file_name": "diagram.png", "mime_type": "image/png", "content": "iVBORw0KGgo..."},
    {"file_name": "notes.md", "mime_type": "text/markdown", "content": "IyBUaXRsZQ=="}
  ]
}
```

## Limitations

- **Office documents and archives are not supported.** `.docx`, `.xlsx`,
  `.zip`, and similar are skipped. Extract the text first and attach it as
  `.txt`/`.md`.
- **The OpenAI API handles images only.** The chat format has no generic
  file-upload field, so only `image_url` parts are parsed.
- **The Workspace API caps the request body at 50 MB.** There is no per-file
  size limit yet.