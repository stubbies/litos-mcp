package mcp

import (
	"context"
	"fmt"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const codeDiscoveryWorkflowText = `Explore code with litos-mcp (prefer over grep/whole-file reads):

Fire independent Litos tool calls in parallel in a single turn whenever possible.

litos-mcp has no grep tool—never call litos-mcp-grep; use find_callers or search_code_skeleton.

Batch aggressively: Round 1 — parallel search_code_skeleton + find_callers. Round 2 — fetch up to 20 symbols in one read_symbol(symbol_ids=[...]) (include_callers/include_callees opt-in, default off).

Small-file rule: if you need >4 symbols from a single <350-line file, read it in one read_file_lines (or Read) call rather than fetching symbols piecemeal across turns.

1. search_code_skeleton(query, dir?) — keyword FTS first; pass dir when the package/subsystem is known. Multi-term queries OR-match; AND with 0 hits auto-falls back to OR. Tests excluded unless include_tests=true or dir is a test path. Also matches symbols by outgoing callee names in their bodies.
2. search_code_skeleton(query, name_match="exact"|"contains", dir?) — known symbol names (multi-term OR).
3. outline_file(file_path|file_paths) — list symbol_ids in one or more known files. Copy the bracketed [symbol_id] only—never paste |L… suffixes into read_symbol.
4. read_symbol(symbol_id|symbol_ids, max 20) — batch-fetch bodies; include_callers/include_callees are opt-in (default off). Prefer one batched read_symbol. When include_callers=true, do NOT also call find_callers for those same symbols.
5. find_callers(name|names|symbol_id|symbol_ids) — who invokes symbol(s); batch multi-callee lookups; read callers via enclosing_symbol_id.
6. map_directory(dir) — only for unfamiliar directories when keyword search is not applicable. Do NOT call map_directory after search already located target files/symbols — go straight to batch read_symbol + find_callers in one turn.
7. check_file(file_path) — after Go/TS/JS/Python edits (tree-sitter builds only).
8. Host Grep/Read whole files only when litos returns no hits or you need exact regex (never invent a litos grep tool).

Stop early (aim ≤4 rounds on read-only traces): once primary definitions, state transitions, and the core interface + 1–2 representative implementations are verified, answer immediately—do not chase tangential callers (metrics, CLI flags, license headers, or every strategy variant).

Re-search after edits if a symbol_id is stale. If find_callers is empty, confirm the callee name via search.`

func registerPrompts(server *mcpsdk.Server) {
	server.AddPrompt(&mcpsdk.Prompt{
		Name:        "code_discovery_workflow",
		Title:       "Code discovery workflow",
		Description: "search → batched read_symbol → find_callers; map only if unfamiliar.",
		Arguments: []*mcpsdk.PromptArgument{
			{
				Name:        "task",
				Title:       "Discovery task",
				Description: "Optional goal (e.g. 'where JWT is validated').",
			},
		},
	}, handleCodeDiscoveryWorkflow)
}

func handleCodeDiscoveryWorkflow(_ context.Context, req *mcpsdk.GetPromptRequest) (*mcpsdk.GetPromptResult, error) {
	text := codeDiscoveryWorkflowText
	if task := req.Params.Arguments["task"]; task != "" {
		text = fmt.Sprintf("Discovery task: %s\n\n%s", task, codeDiscoveryWorkflowText)
	}
	return &mcpsdk.GetPromptResult{
		Description: "Prefer litos-mcp map, search, batched read_symbol, find_callers over grep.",
		Messages: []*mcpsdk.PromptMessage{
			{
				Role:    "user",
				Content: &mcpsdk.TextContent{Text: text},
			},
		},
	}, nil
}
