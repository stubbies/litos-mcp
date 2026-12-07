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
	searchToolDescription       = "Search symbols (keywords/name_match); symbol_id + signature."
	readToolDescription         = "Read file lines; prefer read_symbol."
	readSymbolToolDescription   = "Read symbol_id(s) max 10; optional callers/callees."
	outlineToolDescription      = "List symbol_ids in file_path."
	reindexToolDescription      = "Full reindex."
	findCallersToolDescription  = "Find callers by name or symbol_id."
	mapDirectoryToolDescription = "Defs + outgoing calls under dir."
	checkFileToolDescription    = "Syntax-check Go/TS/JS/Python file."
	diffImpactToolDescription   = "Git diff → changed symbols + callers; optional base."
)

type searchInput struct {
	Query        string `json:"query" jsonschema:"Query text."`
	Limit        int    `json:"limit,omitempty" jsonschema:"Max hits."`
	MatchMode    string `json:"match_mode,omitempty" jsonschema:"and|or."`
	NameMatch    string `json:"name_match,omitempty" jsonschema:"exact|contains."`
	IncludeTests bool   `json:"include_tests,omitempty" jsonschema:"Include tests."`
}

type readInput struct {
	FilePath  string `json:"file_path" jsonschema:"Path."`
	StartLine int    `json:"start_line" jsonschema:"Start."`
	EndLine   int    `json:"end_line" jsonschema:"End."`
}

type readSymbolInput struct {
	SymbolID       string   `json:"symbol_id,omitempty" jsonschema:"symbol_id."`
	SymbolIDs      []string `json:"symbol_ids,omitempty" jsonschema:"symbol_ids."`
	IncludeCallers bool     `json:"include_callers,omitempty" jsonschema:"Callers."`
	IncludeCallees bool     `json:"include_callees,omitempty" jsonschema:"Callees."`
}

type outlineInput struct {
	FilePath string `json:"file_path" jsonschema:"Path."`
}

type reindexResult struct {
	Files     int    `json:"files"`
	Symbols   int    `json:"symbols"`
	Indexer   string `json:"indexer"`
	ElapsedMs int64  `json:"elapsed_ms"`
}

type findCallersInput struct {
	Name         string `json:"name,omitempty" jsonschema:"Callee name."`
	SymbolID     string `json:"symbol_id,omitempty" jsonschema:"symbol_id."`
	Dir          string `json:"dir,omitempty" jsonschema:"Dir."`
	Limit        int    `json:"limit,omitempty" jsonschema:"Max hits."`
	IncludeTests bool   `json:"include_tests,omitempty" jsonschema:"Include tests."`
}

type mapDirectoryInput struct {
	Dir       string `json:"dir" jsonschema:"Dir."`
	DefLimit  int    `json:"def_limit,omitempty" jsonschema:"Max defs."`
	CallLimit int    `json:"call_limit,omitempty" jsonschema:"Max calls."`
}

type checkFileInput struct {
	FilePath string `json:"file_path" jsonschema:"Path."`
}

type diffImpactInput struct {
	Base           string `json:"base,omitempty" jsonschema:"Base ref."`
	IncludeCallers *bool  `json:"include_callers,omitempty" jsonschema:"Callers (default true)."`
	IncludeTests   bool   `json:"include_tests,omitempty" jsonschema:"Include tests."`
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
	}, env.handleSearch)

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "read_file_lines",
		Description: readToolDescription,
	}, env.handleRead)

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "read_symbol",
		Description: readSymbolToolDescription,
	}, env.handleReadSymbol)

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "outline_file",
		Description: outlineToolDescription,
	}, env.handleOutline)

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "reindex_index",
		Description: reindexToolDescription,
	}, env.handleReindex)

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "find_callers",
		Description: findCallersToolDescription,
	}, env.handleFindCallers)

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "map_directory",
		Description: mapDirectoryToolDescription,
	}, env.handleMapDirectory)

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "diff_impact",
		Description: diffImpactToolDescription,
	}, env.handleDiffImpact)

	registerCheckFileTool(server, env)
}

func (e *toolEnv) handleSearch(ctx context.Context, _ *mcpsdk.CallToolRequest, in searchInput) (*mcpsdk.CallToolResult, any, error) {
	hits, err := query.Search(ctx, e.store, e.coordinator, query.SearchOpts{
		Query:        in.Query,
		Limit:        in.Limit,
		MatchMode:    in.MatchMode,
		NameMatch:    in.NameMatch,
		IncludeTests: in.IncludeTests,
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
	result, err := query.FindCallers(ctx, e.store, e.coordinator, query.FindCallersOpts{
		Name:         in.Name,
		SymbolID:     in.SymbolID,
		Dir:          in.Dir,
		Limit:        in.Limit,
		IncludeTests: in.IncludeTests,
	})
	if err != nil {
		if errors.Is(err, query.ErrNoCallers) {
			return &mcpsdk.CallToolResult{
				IsError: true,
				Content: []mcpsdk.Content{&mcpsdk.TextContent{
					Text: query.NoCallersMessage(result.CalleeName),
				}},
			}, nil, nil
		}
		if errors.Is(err, store.ErrInvalidSymbolID) {
			return nil, nil, mapSymbolError(in.SymbolID, err)
		}
		return nil, nil, err
	}
	return callersResult(result.CalleeName, result.Hits)
}

func (e *toolEnv) handleMapDirectory(ctx context.Context, _ *mcpsdk.CallToolRequest, in mapDirectoryInput) (*mcpsdk.CallToolResult, any, error) {
	result, err := query.MapDirectory(ctx, e.store, e.coordinator, query.MapDirectoryOpts{
		Dir:       in.Dir,
		DefLimit:  in.DefLimit,
		CallLimit: in.CallLimit,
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
	entries, err := query.Outline(ctx, e.store, e.coordinator, in.FilePath)
	if err != nil {
		return nil, nil, err
	}
	return outlineResult(entries)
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
