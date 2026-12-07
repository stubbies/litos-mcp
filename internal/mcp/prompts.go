package mcp

import (
	"context"
	"fmt"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const codeDiscoveryWorkflowText = `Explore code with litos-mcp (prefer over grep/whole-file reads):

1. map_directory(dir) — sketch defs/calls for a package before reading bodies.
2. search_code_skeleton(query) — keyword FTS; use match_mode "or" for alternatives. Filter by signature on hits.
3. search_code_skeleton(query, name_match="exact"|"contains") — known symbol names.
4. outline_file(file_path) — list symbol_ids in a known file.
5. read_symbol(symbol_id|symbol_ids, include_callers?) — batch-fetch bodies (+ optional 1-hop callers); prefer over read_file_lines.
6. find_callers(name|symbol_id) — who invokes a symbol; read callers via enclosing_symbol_id.
7. check_file(file_path) — after Go/TS/JS/Python edits (tree-sitter builds only).
8. Grep/Read whole files only when litos returns no hits or you need exact regex.

Re-search after edits if a symbol_id is stale. If find_callers is empty, confirm the callee name via search.`

func registerPrompts(server *mcpsdk.Server) {
	server.AddPrompt(&mcpsdk.Prompt{
		Name:        "code_discovery_workflow",
		Title:       "Code discovery workflow",
		Description: "map → search → batched read_symbol(+callers) → find_callers → check_file.",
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
