# Code discovery with litos-mcp

When litos-mcp is connected, prefer structural discovery over grep and whole-file reads. Fire independent Litos tool calls in parallel in a single turn.

**`litos-mcp` has no `grep` tool—never call `litos-mcp-grep`; use `find_callers` or `search_code_skeleton`.**

**Batch aggressively:** Round 1 — parallel `search_code_skeleton` + `find_callers`. Round 2 — fetch up to 20 symbols in one `read_symbol(symbol_ids=[...])` (callers/callees opt-in, default off).

**Small-file rule:** if you need >4 symbols from a single `<350-line` file, read it in one `read_file_lines` (or `Read`) call rather than fetching symbols piecemeal across turns.

1. Keyword discovery — search_code_skeleton with functional keywords; pass dir when the package/subsystem is known; filter hits by signature. Tests excluded unless include_tests=true. Also matches symbols by outgoing callee names.
2. Known symbol name — search_code_skeleton with name_match "exact" (case-sensitive) or "contains" (multi-term OR).
3. Known file — outline_file(file_path) or outline_file(file_paths=[...]). Copy bracketed `[symbol_id]` only—never paste `|L…` suffixes.
4. Fetch — read_symbol(symbol_id or symbol_ids, max 20); include_callers/include_callees opt-in (default off). When include_callers=true, do NOT also call find_callers for those same symbols.
5. Find callers — find_callers(name|names|symbol_id|symbol_ids); batch multi-callee lookups.
6. Unfamiliar directory only — map_directory(dir); skip if search already found targets.
7. Validate edits — check_file(file_path) after Go/TS/JS/Python edits (tree-sitter builds).
8. Do not use grep, ripgrep, or Read on entire source files for discovery when litos tools are available.
9. Use host Grep/Read only when litos returns no hits or you need exact regex/string matches (never invent a litos grep tool).

**Stop early (aim ≤4 rounds on read-only traces):** once primary definitions, state transitions, and the core interface + 1–2 representative implementations are verified, answer immediately—do not chase tangential callers (metrics, CLI flags, license headers, or every strategy variant).

Re-search after edits if read_symbol reports a stale symbol_id. If find_callers returns no hits, try search_code_skeleton to confirm the callee name.
