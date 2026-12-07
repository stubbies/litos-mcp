# Architecture

Deep internals for contributors. Product usage lives in [README.md](../README.md).

## Index pipeline

1. **Crawl** — discover indexable source under the repo root (respects `.gitignore`, `.git/info/exclude`, and built-in skip dirs).
2. **Extract** — primary extractor is Universal Ctags when JSON output is available; otherwise the pure-Go regex extractor (Go / TS/JS / Python).
3. **Refine (optional)** — with `-tags treesitter`, AST refinement fills `start_byte` / `end_byte`, receiver/class `scope`, and 1-line `signature` slices.
4. **Upsert** — per-file replace into SQLite: `symbols`, `call_sites`, `file_imports`, plus FTS5 external-content sync via triggers.
5. **Serve** — `litos-mcp serve` hydrates on boot, watches with `fsnotify`, and runs **synchronous** freshness gates on every query (`PrepareQuery`) so agents observe read-your-own-writes consistency even with 0ms delay after edits.

## Index freshness (zero-stale)

Query paths never proceed on a debounce-stale snapshot. Layers:

| Layer | Mechanism | Hot-path cost (clean) |
|-------|-----------|------------------------|
| 1 | `FlushPending` drains the fsnotify dirty set before any MCP/CLI query (Rename is Stat-reconciled, not blind-deleted) | empty drain ≪1ms |
| 2 | `EnsureFileFresh` (`os.Stat` + optional single-file reindex) on `outline_file` / `read_symbol`; slice sanity guard forces one reindex retry | ~2µs Stat; ~1–5ms if dirty |
| 3 | Post-query candidate `os.Stat` on search/callers/map hits; one SQLite re-query if any path refreshed | ≤30 Stats |
| 4 | Git fingerprint (`HEAD` / resolved ref / `index` / `packed-refs`, no git subprocess); delta reconcile on change; 30s crawl probe for new untracked files | ~0.1ms fingerprint |
| 5 | Legacy `#start_line` nearest-line recovery + MCP `note:` when `symbol_id`/lines update; SQLite `WAL` + `busy_timeout=5000` + write retries |

`reindex_index` remains an emergency full reconcile override, not a normal post-`git pull` step.

## Indexers

| Layer | Pure Go | `-tags treesitter` |
|-------|---------|-------------------|
| Symbol extract | ctags or regex | same + AST refine |
| Boundaries | line ranges (`end_line` from next symbol) | byte-precise spans |
| Call sites | regex (decl/control-flow filtered) | AST call expressions |
| Imports / qualifiers | regex import scan | AST import + selector operand |
| Syntax check | unavailable (`check_file` omitted from MCP) | `check_file` registered |

Signatures are capped at 160 runes: tree-sitter slices from definition start to body start; pure-Go joins up to 3 continuation lines while `(` depth > 0.

## `symbol_id`

Canonical forms (line-independent):

- `{file}#{kind}#{name}` when scope is empty and ordinal ≤ 1
- `{file}#{kind}#{scope}.{name}` when scope is set
- append `@{ordinal}` only for duplicates in `(file, kind, scope, name)`

`GetSymbolByID` resolves:

1. Legacy `{file}#{kind}#{name}#{start_line}` nearest-line match when a line hint is present (recovers after edits that shift lines)
2. Exact structural match on `(file_path, kind, scope, name, ordinal)`
3. Scope-agnostic unique match in the file

`scope` is structural (receiver / class). Preceding `//` / `#` comments live in `doc_comment`, not `scope`.

## Schema lifecycle (`PRAGMA user_version`)

`SchemaVersion` (currently **4**) is written on `initSchema`. On `store.Open`:

- Missing / corrupt DB → create fresh schema
- Existing tables with `user_version != SchemaVersion` → delete cache (+ WAL/SHM), rebuild, set `Store.Rebuilt()`
- Capability drift (`boundary_indexer` / `callers_indexer` meta vs binary) → automatic full reindex

`serve` auto-init never writes non-JSON bytes to stdout (MCP framing). Cache files are appended to `.git/info/exclude` when not already ignored.

## FTS5 sub-tokenization & ranking

`name_tokens` stores space-separated lowercased pieces from `SplitIdentifierTokens(name)` + `SplitIdentifierTokens(scope)`:

- `camelCase` / `PascalCase` / `ACRONYMCase` (`JWTVerification` → `jwt verification`)
- `snake_case` / `kebab-case`

Query builder boosts compounds, e.g. `ProcessPayment` → `("ProcessPayment" OR ("process" "payment"))`.

Rank:

```text
ORDER BY (bm25(symbols_fts, 10.0, 5.0, 2.5, 1.5, 1.0, 1.5, 0.5) + (file_class * 2.5)) ASC
```

Column weights: name, name_tokens, scope, signature, doc_comment, file_path, kind.

`file_class`: `0` prod, `1` test/mock, `2` generated. Search / callers default to prod-only with zero-hit auto-retry including tests.

## Caller confidence

`call_sites` stores `qualifier`, `enclosing_symbol_id`, and `file_class` at index time (no N+1 on read). Scoring when target metadata is known:

| Score | Heuristic |
|------:|-----------|
| 3 | Same dir + unqualified, or qualifier resolves via `file_imports`, or `this`/`self` in-file |
| 2 | Qualifier matches package base / receiver type |
| 1 | Mismatched / unresolved homonym |

Order: `confidence DESC`, `file_class ASC`, path, line.

## MCP wire vs CLI JSON

CLI `--json` remains structured `json.Marshal`. MCP tools emit file-grouped compact text with full copy-pasteable `symbol_id`s (typically ≤60% of JSON tokens). Turn-1 `tools/list` stays under ~800 `EstimateTokens` (`ceil(len/4)`); `check_file` is build-tag gated.

## Diff impact

`git diff -U0` (staged+unstaged when base empty) → line intervals → intersect indexed symbols after syncing touched files → optional top callers per symbol. Rejects `base` values that look like git option injection.

## Benchmark methodology

Deterministic CI (`go test ./internal/eval/...`) stays offline and fast: fixture locate/trace/map, sub-token FTS, stale `symbol_id` recovery, batch `read_symbol`, compact-wire ratio, Turn-1 schema ceiling.

Real A/B runs use `cmd/litos-bench`:

1. Pin repos by URL + SHA into mirrored worktrees (`bench/tasks.json`)
2. Run each task as **baseline** (empty MCP via `--strict-mcp-config`) and **treatment** (project `.mcp.json` → `litos-mcp serve` + `CLAUDE.md`)
3. Parse Claude Code `--output-format stream-json` (prefer terminal `result.usage`; unit-tested against `internal/bench/testdata/*.jsonl`)
4. Emit `bench/results/latest.json` + `SUMMARY.md`

Seeded-bug tasks apply a deterministic patch and grade with a repo test command.
