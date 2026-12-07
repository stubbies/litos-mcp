# Code discovery with litos-mcp

Prefer litos-mcp MCP tools over Grep/Glob/Read for discovery. Fire independent Litos calls in parallel in a single turn.

**`litos-mcp` has no `grep` tool—never call `litos-mcp-grep`; use `find_callers` or `search_code_skeleton`.**

**Batch aggressively:** Round 1 — parallel `search_code_skeleton` + `find_callers`. Round 2 — up to 20 symbols in one `read_symbol(symbol_ids=[...])` (callers/callees opt-in, default off).

**Small-file rule:** if you need >4 symbols from a single `<350-line` file, use one `read_file_lines`/`Read` instead of piecemeal symbol fetches.

1. search_code_skeleton — keyword / name discovery; pass dir when the package is known. Tests excluded unless include_tests=true. Also matches symbols by outgoing callee names.
2. outline_file — list symbol_ids for known files; copy bracketed `[symbol_id]` only (never `|L…` suffixes)
3. read_symbol — batch-fetch up to 20 bodies; include_callers/include_callees opt-in (default off). When include_callers=true, do NOT also call find_callers for those same symbols
4. find_callers — batch names/symbol_ids for multi-callee lookups
5. map_directory — only for unfamiliar dirs when keyword search is not applicable; skip if search already found targets
6. check_file — after Go/TS/JS/Python edits (tree-sitter builds)

**Stop early (aim ≤4 rounds on read-only traces):** once primary definitions, state transitions, and the core interface + 1–2 representative implementations are verified, answer immediately—do not chase tangential callers (metrics, CLI flags, license headers, or every strategy variant).
