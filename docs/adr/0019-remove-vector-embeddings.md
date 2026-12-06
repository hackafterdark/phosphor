# 19. Remove Vector Embeddings from Workspace Search

- **Status:** Accepted
- **Date:** 2026-12-05
- **Authors:** Phosphor Team
- **Supersedes:** [14. Workspace Search: Dual Indexing](0014-workspace-search-dual-indexing.md)
- **Superseded By:** —

## Context

ADR 0014 introduced a dual indexing strategy for workspace search: FTS5
full-text search as the primary path, plus an optional vector-embedding
tier (`workspace_search.vector_embeddings`) backed by a separate SQLite
database with the sqlite-vec extension. The vector tier was gated behind
an `embedding` model type, off by default, and intended as a semantic
fallback for natural-language queries that keyword matching could not
answer.

In practice the vector tier never earned its keep:

- **FTS5 plus structural search already covers the need.** The
  `workspace_search` tool (symbols and converted documents) and
  `structural_search` (tree-sitter AST queries) answer the queries the
  agent actually runs. Conceptual discovery in practice goes through
  `grep`, `glob`, and reading files — not embedding similarity.
- **The cost is real, the benefit is not.** The tier requires an
  embedding model configured in `phosphor.json` (`models.embedding`),
  spends API calls on every indexed chunk and every query, and stores a
  second database (`.phosphor/codebase_index.db`) that must be kept in
  sync with the workspace.
- **It is slower than the alternatives.** FTS5 lookups are
  sub-millisecond with zero API calls; a semantic query pays an embedding
  round-trip before the ANN lookup even starts.
- **Nobody turned it on.** The feature shipped off by default and stayed
  off; the Codebase Index dialog, the `semantic_search` tool, and the
  `embedding` model type carried maintenance and prompt weight without
  user-visible value.

## Decision

Remove the vector-embedding tier entirely, superseding the dual-indexing
design of ADR 0014. The FTS5 workspace search tier is unchanged and
remains the sole indexing strategy.

Removed:

- The `internal/embeddings` package (embedding client, chunker, indexer,
  sqlite-vec store, and progress state).
- The `semantic_search` agent tool and its prompt-template plumbing
  (`SemanticSearchAvailable` and friends).
- The `workspace_search.vector_embeddings` configuration block and the
  `embedding` model type; configs still containing the block are ignored
  rather than rejected.
- The Codebase Index management dialog, its command-palette entry, and
  the auto-index startup path.

Kept:

- FTS5 indexing (`symbols_fts`, `docs_fts`), the document conversion
  pipeline, the `workspace_search` tool, and the Workspace Index dialog —
  all of ADR 0014 except the vector tier.
- The `modernc.org/sqlite` dependency (used elsewhere); only the
  `sqlite/vec` extension import goes away.

## Rationale / Why This Approach

- **Sufficient coverage**: FTS5 for lexical lookup plus tree-sitter for
  structural navigation covers the search funnel the agent needs; the
  system prompt already steers toward them.
- **Speed**: no embedding round-trips, no ANN index, no second database
  to build or refresh.
- **No new dependency surface**: users no longer need an embedding model
  to get value out of workspace search; the sqlite-vec extension is no
  longer loaded at all.
- **Clean removal over a disable flag**: the feature was off by default
  and never adopted, so there is no migration story to protect. Keeping
  dead config, a dead tool, and dead prompt branches would cost more
  than removing them. If semantic search is ever revisited, it should
  re-enter as a new ADR with a different design.

## Consequences

- Workspace search is FTS5-only; conceptual queries are handled by
  `grep`/`glob`/`structural_search` and file reads, as the tool funnel
  already prescribes.
- Existing `.phosphor/codebase_index.db` files become orphaned. They are
  never opened again and can be deleted; nothing errors on their
  presence.
- Configs with `workspace_search.vector_embeddings` or an `embedding`
  model entry load without error; the keys are simply unused. The JSON
  schema no longer advertises them.
- One fewer model type, one fewer agent tool, and a smaller system
  prompt; the tool count drops by one.
- ADR 0014 remains the historical record of why the dual design was
  chosen and why it was later dropped.