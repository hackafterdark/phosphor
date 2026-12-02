# Workspace Search (FTS5)

## Description

`workspace_search` performs full-text search over a local SQLite FTS5 index. It searches code symbols (functions, types, methods) and document text (Markdown, config files, and — when `workspace_search.fulltext.index_documents` is enabled, which it is by default — extracted office documents such as PDF, DOCX, XLSX, and PPTX) with zero API calls and sub-millisecond latency. The document tier is a locator: a hit points you at the right file, so use `view` to read it and reason over its structure (for example a spreadsheet's rows and columns are flattened in the index).

## Usage

### Parameters

| Parameter | Type | Required | Description |
|---|---|---|---|
| `query` | string | Yes | Search query (keywords or identifier) |
| `table` | string | No | Which table to search: `symbols`, `docs`, or `all` (default: `all`) |
| `limit` | int | No | Max results (default: 10, max: 50) |

### Example

```
Tool: workspace_search
Parameters:
  query: "Coordinator"
  table: symbols
  limit: 5
```

### Output

Returns up to `limit` results, each containing:

| Field | Type | Description |
|---|---|---|
| `path` | string | File path |
| `name` | string | Symbol name (functions, types) |
| `qualified_name` | string | Fully qualified name (e.g., `package.Type`) |
| `signature` | string | Function signature or type definition |
| `content` | string | Document text snippet (for docs table) |

## Requirements

- `workspace_search.fulltext.enabled` or `workspace_search.fulltext.auto_index` must be true in `phosphor.json`
- The workspace must be indexed (auto-index or manual `phosphor index` CLI command)

## How It Works

1. Code files are parsed with Tree-sitter to extract symbols (functions, types, methods).
2. Non-code files are indexed as text: Markdown and config files directly, and office documents (PDF, DOCX, XLSX, PPTX) via their converters when `workspace_search.fulltext.index_documents` is enabled (on by default).
3. Both are stored in an FTS5 virtual table (`symbols_fts` and `docs_fts`).
4. Searches use SQLite FTS5 match queries — instant, local, zero API calls.
5. File watcher with configurable debounce keeps the index up-to-date.
6. Unreadable files and directories encountered during the walk are skipped
   with a warning; they never fail the overall build, so a stray
   permission-restricted tree (e.g. leftover benchmark artifacts) cannot
   block indexing of the rest of the workspace.

## Tips

- Use `workspace_search` for fast identifier lookups and keyword searches.
- Use `semantic_search` for conceptual/natural language queries where keyword matching falls short.
- The `all` table option searches both symbols and docs in a single call.
- Index size is typically 2–5× the source text — much smaller than vector embeddings.