package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stubbies/litos-mcp/internal/index"
	"github.com/stubbies/litos-mcp/internal/query"
	"github.com/stubbies/litos-mcp/internal/read"
	"github.com/stubbies/litos-mcp/internal/store"
)

const (
	searchToolDescription       = "Search symbols (keywords/name_match/dir); symbol_id + signature."
	readToolDescription         = "Read file lines; prefer read_symbol."
	readSymbolToolDescription   = "Read symbol_id(s) max 20; optional callers/callees."
	outlineToolDescription      = "List symbol_ids in file_path or file_paths."
	reindexToolDescription      = "Full reindex."
	findCallersToolDescription  = "Find callers by name/names or symbol_id/symbol_ids."
	mapDirectoryToolDescription = "Defs + top callees under dir (tests excluded by default)."
	checkFileToolDescription    = "Syntax-check Go/TS/JS/Python file."
	diffImpactToolDescription   = "Git diff → changed symbols + callers; optional base."
)

type searchInput struct {
	// Query accepts a string or array of strings (LLMs often pass term lists).
	Query        any    `json:"query" jsonschema:"Query text or list of terms."`
	Limit        int    `json:"limit,omitempty" jsonschema:"Max hits."`
	MatchMode    string `json:"match_mode,omitempty" jsonschema:"and|or."`
	NameMatch    string `json:"name_match,omitempty" jsonschema:"exact|contains."`
	IncludeTests bool   `json:"include_tests,omitempty" jsonschema:"Include tests."`
	Dir          string `json:"dir,omitempty" jsonschema:"Repo-relative dir prefix."`
}

func (in *searchInput) UnmarshalJSON(data []byte) error {
	type alias searchInput
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*in = searchInput(a)
	if strings.TrimSpace(in.Dir) == "" {
		in.Dir = stringField(data, "path_prefix", "dir_path")
	}
	return nil
}

func (in searchInput) queryText() string {
	return coerceQueryText(in.Query)
}

func coerceQueryText(v any) string {
	switch q := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(q)
	case []any:
		parts := make([]string, 0, len(q))
		for _, item := range q {
			s := strings.TrimSpace(fmt.Sprint(item))
			if s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, " ")
	case []string:
		parts := make([]string, 0, len(q))
		for _, item := range q {
			item = strings.TrimSpace(item)
			if item != "" {
				parts = append(parts, item)
			}
		}
		return strings.Join(parts, " ")
	default:
		return strings.TrimSpace(fmt.Sprint(q))
	}
}

type readInput struct {
	FilePath  string `json:"file_path,omitempty" jsonschema:"Path."`
	StartLine int    `json:"start_line" jsonschema:"Start."`
	EndLine   int    `json:"end_line" jsonschema:"End."`
}

func (in *readInput) UnmarshalJSON(data []byte) error {
	type alias readInput
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*in = readInput(a)
	if strings.TrimSpace(in.FilePath) == "" {
		in.FilePath = stringField(data, "path")
	}
	return nil
}

type readSymbolInput struct {
	SymbolID       string   `json:"symbol_id,omitempty" jsonschema:"symbol_id."`
	SymbolIDs      []string `json:"symbol_ids,omitempty" jsonschema:"symbol_ids."`
	IncludeCallers bool     `json:"include_callers,omitempty" jsonschema:"Callers (opt-in)."`
	IncludeCallees bool     `json:"include_callees,omitempty" jsonschema:"Callees (opt-in)."`
}

type outlineInput struct {
	FilePath  string   `json:"file_path,omitempty" jsonschema:"Path."`
	FilePaths []string `json:"file_paths,omitempty" jsonschema:"Batch paths."`
}

func (in *outlineInput) UnmarshalJSON(data []byte) error {
	type alias outlineInput
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*in = outlineInput(a)
	if strings.TrimSpace(in.FilePath) == "" {
		in.FilePath = stringField(data, "path")
	}
	return nil
}

func (in outlineInput) resolvedPaths() []string {
	var out []string
	seen := map[string]struct{}{}
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		if _, ok := seen[p]; ok {
			return
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	add(in.FilePath)
	for _, p := range in.FilePaths {
		add(p)
	}
	return out
}

type reindexResult struct {
	Files     int    `json:"files"`
	Symbols   int    `json:"symbols"`
	Indexer   string `json:"indexer"`
	ElapsedMs int64  `json:"elapsed_ms"`
}

type findCallersInput struct {
	Name         string   `json:"name,omitempty" jsonschema:"Callee name."`
	Names        []string `json:"names,omitempty" jsonschema:"Batch callee names."`
	SymbolID     string   `json:"symbol_id,omitempty" jsonschema:"symbol_id."`
	SymbolIDs    []string `json:"symbol_ids,omitempty" jsonschema:"Batch symbol_ids."`
	Dir          string   `json:"dir,omitempty" jsonschema:"Dir."`
	Limit        int      `json:"limit,omitempty" jsonschema:"Max hits."`
	IncludeTests bool     `json:"include_tests,omitempty" jsonschema:"Include tests."`
}

func (in *findCallersInput) UnmarshalJSON(data []byte) error {
	type alias findCallersInput
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*in = findCallersInput(a)
	if strings.TrimSpace(in.Dir) == "" {
		in.Dir = stringField(data, "path_prefix", "dir_path")
	}
	return nil
}

type mapDirectoryInput struct {
	Dir          string `json:"dir,omitempty" jsonschema:"Dir."`
	DefLimit     int    `json:"def_limit,omitempty" jsonschema:"Max defs."`
	CallLimit    int    `json:"call_limit,omitempty" jsonschema:"Max call summary rows."`
	IncludeTests bool   `json:"include_tests,omitempty" jsonschema:"Include tests (default false)."`
}

func (in *mapDirectoryInput) UnmarshalJSON(data []byte) error {
	type alias mapDirectoryInput
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*in = mapDirectoryInput(a)
	if strings.TrimSpace(in.Dir) == "" {
		in.Dir = stringField(data, "dir_path", "path_prefix")
	}
	return nil
}

type checkFileInput struct {
	FilePath string `json:"file_path,omitempty" jsonschema:"Path."`
}

func (in *checkFileInput) UnmarshalJSON(data []byte) error {
	type alias checkFileInput
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*in = checkFileInput(a)
	if strings.TrimSpace(in.FilePath) == "" {
		in.FilePath = stringField(data, "path")
	}
	return nil
}

type diffImpactInput struct {
	Base           string `json:"base,omitempty" jsonschema:"Base ref."`
	IncludeCallers *bool  `json:"include_callers,omitempty" jsonschema:"Callers (default true)."`
	IncludeTests   bool   `json:"include_tests,omitempty" jsonschema:"Include tests."`
}

func stringField(data []byte, keys ...string) string {
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return ""
	}
	for _, k := range keys {
		if v, ok := raw[k]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

type toolEnv struct {
	store       *store.Store
	reader      *read.Reader
	coordinator *index.SyncCoordinator
}

func registerTools(server *mcpsdk.Server, env *toolEnv) {
	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "search_code_skeleton",
		Description: searchToolDescription,
		InputSchema: inputSchemaFor[searchInput](),
	}, env.handleSearch)

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "read_file_lines",
		Description: readToolDescription,
		InputSchema: inputSchemaFor[readInput](),
	}, env.handleRead)

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "read_symbol",
		Description: readSymbolToolDescription,
		InputSchema: inputSchemaFor[readSymbolInput](),
	}, env.handleReadSymbol)

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "outline_file",
		Description: outlineToolDescription,
		InputSchema: inputSchemaFor[outlineInput](),
	}, env.handleOutline)

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "reindex_index",
		Description: reindexToolDescription,
	}, env.handleReindex)

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "find_callers",
		Description: findCallersToolDescription,
		InputSchema: inputSchemaFor[findCallersInput](),
	}, env.handleFindCallers)

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "map_directory",
		Description: mapDirectoryToolDescription,
		InputSchema: inputSchemaFor[mapDirectoryInput](),
	}, env.handleMapDirectory)

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "diff_impact",
		Description: diffImpactToolDescription,
		InputSchema: inputSchemaFor[diffImpactInput](),
	}, env.handleDiffImpact)

	registerCheckFileTool(server, env)
}

func (e *toolEnv) handleSearch(ctx context.Context, _ *mcpsdk.CallToolRequest, in searchInput) (*mcpsdk.CallToolResult, any, error) {
	hits, err := query.Search(ctx, e.store, e.coordinator, query.SearchOpts{
		Query:        in.queryText(),
		Limit:        in.Limit,
		MatchMode:    in.MatchMode,
		NameMatch:    in.NameMatch,
		IncludeTests: in.IncludeTests,
		Dir:          in.Dir,
	})
	if err != nil {
		return nil, nil, err
	}
	return searchResult(hits)
}

func searchResult(hits []store.SearchHit) (*mcpsdk.CallToolResult, any, error) {
	if hits == nil {
		hits = []store.SearchHit{}
	}
	return textResult(FormatSearchHits(hits)), nil, nil
}

func (e *toolEnv) handleReindex(ctx context.Context, _ *mcpsdk.CallToolRequest, _ struct{}) (*mcpsdk.CallToolResult, any, error) {
	if e.coordinator == nil {
		return nil, nil, fmt.Errorf("index sync coordinator not configured")
	}

	result, err := e.coordinator.ReconcileFull(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("reindex: %w", err)
	}

	out := reindexResult{
		Files:     result.FilesIndexed,
		Symbols:   result.SymbolsIndexed,
		Indexer:   result.Indexer,
		ElapsedMs: result.Elapsed.Milliseconds(),
	}
	data, err := json.Marshal(out)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal reindex result: %w", err)
	}
	return &mcpsdk.CallToolResult{
		Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: string(data)}},
	}, nil, nil
}

func (e *toolEnv) handleRead(ctx context.Context, _ *mcpsdk.CallToolRequest, in readInput) (*mcpsdk.CallToolResult, any, error) {
	if e.coordinator != nil {
		if err := e.coordinator.PrepareQuery(ctx); err != nil {
			return nil, nil, err
		}
	}
	text, err := e.reader.ReadLines(in.FilePath, in.StartLine, in.EndLine)
	if err != nil {
		return nil, nil, mapReadError(err)
	}
	return textResult(text), nil, nil
}

func (e *toolEnv) handleFindCallers(ctx context.Context, _ *mcpsdk.CallToolRequest, in findCallersInput) (*mcpsdk.CallToolResult, any, error) {
	batch, err := query.FindCallersBatch(ctx, e.store, e.coordinator, query.FindCallersOpts{
		Name:         in.Name,
		Names:        in.Names,
		SymbolID:     in.SymbolID,
		SymbolIDs:    in.SymbolIDs,
		Dir:          in.Dir,
		Limit:        in.Limit,
		IncludeTests: in.IncludeTests,
	})
	if err != nil {
		if errors.Is(err, query.ErrNoCallers) {
			names := make([]string, 0, len(batch.Results))
			for _, r := range batch.Results {
				names = append(names, r.CalleeName)
			}
			label := strings.Join(names, ", ")
			if label == "" {
				label = firstNonEmpty(in.Name, in.SymbolID)
			}
			return &mcpsdk.CallToolResult{
				IsError: true,
				Content: []mcpsdk.Content{&mcpsdk.TextContent{
					Text: query.NoCallersMessage(label),
				}},
			}, nil, nil
		}
		if errors.Is(err, store.ErrInvalidSymbolID) {
			id := in.SymbolID
			if id == "" && len(in.SymbolIDs) > 0 {
				id = in.SymbolIDs[0]
			}
			return nil, nil, mapSymbolError(id, err)
		}
		return nil, nil, err
	}
	if len(batch.Results) == 1 {
		return callersResult(batch.Results[0].CalleeName, batch.Results[0].Hits)
	}
	return textResult(FormatCallersBatch(batch.Results)), nil, nil
}

func (e *toolEnv) handleMapDirectory(ctx context.Context, _ *mcpsdk.CallToolRequest, in mapDirectoryInput) (*mcpsdk.CallToolResult, any, error) {
	result, err := query.MapDirectory(ctx, e.store, e.coordinator, query.MapDirectoryOpts{
		Dir:          in.Dir,
		DefLimit:     in.DefLimit,
		CallLimit:    in.CallLimit,
		IncludeTests: in.IncludeTests,
	})
	if err != nil {
		return nil, nil, err
	}
	return mapDirectoryResult(result)
}

func (e *toolEnv) handleCheckFile(ctx context.Context, _ *mcpsdk.CallToolRequest, in checkFileInput) (*mcpsdk.CallToolResult, any, error) {
	result, err := query.CheckFile(ctx, e.reader.Root(), in.FilePath)
	if err != nil {
		if errors.Is(err, query.ErrSyntaxCheckUnavailable) {
			return nil, nil, err
		}
		return nil, nil, mapCheckFileError(err)
	}
	return checkFileResult(result)
}

func (e *toolEnv) handleDiffImpact(ctx context.Context, _ *mcpsdk.CallToolRequest, in diffImpactInput) (*mcpsdk.CallToolResult, any, error) {
	includeCallers := true
	if in.IncludeCallers != nil {
		includeCallers = *in.IncludeCallers
	}
	result, err := query.DiffImpact(ctx, e.store, e.coordinator, e.reader.Root(), query.DiffImpactOpts{
		Base:           in.Base,
		IncludeCallers: includeCallers,
		IncludeTests:   in.IncludeTests,
	})
	if err != nil {
		return nil, nil, err
	}
	return textResult(FormatDiffImpact(result)), nil, nil
}

func mapCheckFileError(err error) error {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "file not found"):
		return fmt.Errorf("file not found")
	case strings.Contains(msg, "unsupported file extension"):
		return fmt.Errorf("unsupported file extension for syntax check")
	default:
		return err
	}
}

func checkFileResult(result query.CheckFileResult) (*mcpsdk.CallToolResult, any, error) {
	return textResult(FormatCheckFile(result)), nil, nil
}

func mapDirectoryResult(result store.DirectoryMap) (*mcpsdk.CallToolResult, any, error) {
	if result.Definitions == nil {
		result.Definitions = []store.OutlineEntry{}
	}
	if result.OutgoingCalls == nil {
		result.OutgoingCalls = []store.OutgoingCallEntry{}
	}
	return textResult(FormatDirectoryMap(result)), nil, nil
}

func callersResult(name string, hits []store.CallerHit) (*mcpsdk.CallToolResult, any, error) {
	if hits == nil {
		hits = []store.CallerHit{}
	}
	if len(hits) == 0 {
		return &mcpsdk.CallToolResult{
			IsError: true,
			Content: []mcpsdk.Content{&mcpsdk.TextContent{
				Text: fmt.Sprintf("no callers found for %q (exact name match); the indexed callee name may differ — try search_code_skeleton first", name),
			}},
		}, nil, nil
	}
	return textResult(FormatCallers(name, hits)), nil, nil
}

func (e *toolEnv) handleOutline(ctx context.Context, _ *mcpsdk.CallToolRequest, in outlineInput) (*mcpsdk.CallToolResult, any, error) {
	paths := in.resolvedPaths()
	if len(paths) == 0 {
		return nil, nil, fmt.Errorf("file_path or file_paths is required")
	}
	if len(paths) == 1 {
		entries, err := query.Outline(ctx, e.store, e.coordinator, paths[0])
		if err != nil {
			return nil, nil, err
		}
		return outlineResult(entries)
	}
	batches, err := query.OutlineMany(ctx, e.store, e.coordinator, paths)
	if err != nil {
		return nil, nil, err
	}
	return textResult(FormatOutlineBatches(paths, batches)), nil, nil
}

func outlineResult(entries []store.OutlineEntry) (*mcpsdk.CallToolResult, any, error) {
	if entries == nil {
		entries = []store.OutlineEntry{}
	}
	return textResult(FormatOutlineEntries(entries)), nil, nil
}

func (e *toolEnv) handleReadSymbol(ctx context.Context, _ *mcpsdk.CallToolRequest, in readSymbolInput) (*mcpsdk.CallToolResult, any, error) {
	ids := append([]string{}, in.SymbolIDs...)
	if strings.TrimSpace(in.SymbolID) != "" {
		ids = append([]string{in.SymbolID}, ids...)
	}

	slices, err := query.ReadSymbols(ctx, e.store, e.coordinator, e.reader, query.ReadSymbolsOpts{
		SymbolIDs:      ids,
		IncludeCallers: in.IncludeCallers,
		IncludeCallees: in.IncludeCallees,
	})
	if err != nil {
		if errors.Is(err, store.ErrInvalidSymbolID) || errors.Is(err, store.ErrSymbolNotFound) {
			id := in.SymbolID
			if id == "" && len(in.SymbolIDs) > 0 {
				id = in.SymbolIDs[0]
			}
			return nil, nil, mapSymbolError(id, err)
		}
		if errors.Is(err, read.ErrResponseTooLarge) || errors.Is(err, read.ErrSpanTooLarge) {
			return nil, nil, mapReadError(err)
		}
		if len(slices) == 0 {
			return nil, nil, err
		}
		// Batch partial-total failure: surface formatted errors when present.
		return textResult(FormatSymbolSlices(slices)), nil, nil
	}
	return textResult(FormatSymbolSlices(slices)), nil, nil
}

func textResult(text string) *mcpsdk.CallToolResult {
	return &mcpsdk.CallToolResult{
		Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: text}},
	}
}

func mapSymbolError(id string, err error) error {
	if errors.Is(err, store.ErrInvalidSymbolID) {
		return fmt.Errorf("invalid symbol id: %w", err)
	}
	if errors.Is(err, store.ErrSymbolNotFound) {
		return fmt.Errorf("symbol not found: %s (symbol may be stale after edits; re-search to get a fresh symbol_id)", id)
	}
	return err
}

func mapReadError(err error) error {
	switch {
	case errors.Is(err, read.ErrFileNotFound):
		return fmt.Errorf("file not found")
	case errors.Is(err, read.ErrPathOutsideRoot):
		return fmt.Errorf("path outside repository root")
	case errors.Is(err, read.ErrInvalidRange):
		return fmt.Errorf("invalid line range")
	case errors.Is(err, read.ErrSpanTooLarge):
		return read.ErrSpanTooLarge
	case errors.Is(err, read.ErrResponseTooLarge):
		return read.ErrResponseTooLarge
	case errors.Is(err, read.ErrNotAFile):
		return fmt.Errorf("path is not a regular file")
	default:
		return err
	}
}
