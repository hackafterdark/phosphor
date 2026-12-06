# Workspace Search

Zero-API full-text (FTS5) indexing:

```json
{
  "workspace_search": {
    "fulltext": {
      "enabled": true,
      "auto_index": true,
      "debounce_ms": 2000,
      "exclude_patterns": ["node_modules/**", "dist/**"],
      "max_file_size": 1048576,
      "index_documents": true
    }
  }
}
```

## `fulltext`

| Field | Type | Default | Description |
|-------|------|---------|-------------|
| `enabled` | bool | `false` | `true` enables full-text search |
| `auto_index` | bool | `true` | `true` re-indexes on file changes |
| `debounce_ms` | int | `2000` | Debounce interval (ms) before indexing |
| `exclude_patterns` | string[] | `[]` | Glob patterns to exclude |
| `max_file_size` | int | `1048576` | Max file size in bytes to index |
| `index_documents` | bool | `true` | `true` also indexes non-code documents |

## Notes

Full-text indexing is cheap and stays fresh automatically once enabled.

## Related Docs

- [tools/WORKSPACE_SEARCH.md](../tools/WORKSPACE_SEARCH.md) — Search tool usage