package query

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/stubbies/litos-mcp/internal/index"
	"github.com/stubbies/litos-mcp/internal/index/treesitter"
	"github.com/stubbies/litos-mcp/internal/read"
	"github.com/stubbies/litos-mcp/internal/store"
)

// SearchOpts configures a symbol index search.
type SearchOpts struct {
	Query        string
	Limit        int
	MatchMode    string
	NameMatch    string
	IncludeTests bool
	Dir          string
}

func prepareQuery(ctx context.Context, coord *index.SyncCoordinator) error {
	if coord == nil {
		return nil
	}
	return coord.PrepareQuery(ctx)
}

// Search runs an FTS or name-match search against the symbol index.
func Search(ctx context.Context, st *store.Store, coord *index.SyncCoordinator, opts SearchOpts) ([]store.SearchHit, error) {
	if opts.Query == "" {
		return []store.SearchHit{}, nil
	}

	if err := prepareQuery(ctx, coord); err != nil {
		return nil, err
	}

	limit := opts.Limit
	if limit <= 0 {
		limit = 10
	}

	run := func() ([]store.SearchHit, error) {
		hits, err := st.SearchWithOptions(opts.Query, limit, store.SearchOptions{
			MatchMode:    opts.MatchMode,
			NameMatch:    opts.NameMatch,
			IncludeTests: opts.IncludeTests,
			Dir:          opts.Dir,
		})
		if err != nil {
			return nil, fmt.Errorf("search index: %w", err)
		}
		if hits == nil {
			hits = []store.SearchHit{}
		}
		return hits, nil
	}

	hits, err := run()
	if err != nil {
		return nil, err
	}
	if coord == nil {
		return hits, nil
	}

	paths := make([]string, 0, len(hits))
	for _, h := range hits {
		paths = append(paths, h.FilePath)
	}
	refreshed, err := coord.EnsureCandidatesFresh(ctx, paths)
	if err != nil {
		return nil, err
	}
	if refreshed {
		hits, err = run()
		if err != nil {
			return nil, err
		}
	}
	return hits, nil
}

// Outline returns indexed symbols for a single file.
func Outline(ctx context.Context, st *store.Store, coord *index.SyncCoordinator, filePath string) ([]store.OutlineEntry, error) {
	if filePath == "" {
		return nil, fmt.Errorf("file_path is required")
	}

	if err := prepareQuery(ctx, coord); err != nil {
		return nil, err
	}
	if coord != nil {
		if err := coord.EnsureFileFresh(ctx, filePath); err != nil {
			if errors.Is(err, index.ErrIndexedFileMissing) {
				return []store.OutlineEntry{}, nil
			}
			return nil, err
		}
	}

	symbols, err := st.ListSymbolsByFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("outline file: %w", err)
	}

	entries := make([]store.OutlineEntry, 0, len(symbols))
	for _, sym := range symbols {
		entries = append(entries, store.OutlineEntryFromRecord(sym))
	}
	return entries, nil
}

// OutlineMany outlines multiple files, preserving request order.
func OutlineMany(ctx context.Context, st *store.Store, coord *index.SyncCoordinator, filePaths []string) ([][]store.OutlineEntry, error) {
	if len(filePaths) == 0 {
		return nil, fmt.Errorf("file_path or file_paths is required")
	}
	out := make([][]store.OutlineEntry, 0, len(filePaths))
	for _, fp := range filePaths {
		fp = strings.TrimSpace(fp)
		if fp == "" {
			continue
		}
		entries, err := Outline(ctx, st, coord, fp)
		if err != nil {
			return nil, err
		}
		out = append(out, entries)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("file_path or file_paths is required")
	}
	return out, nil
}

// splitReceiverMethod splits "Upstream.Available" into scope/name for call_sites lookup.
func splitReceiverMethod(part string) (scope, name string) {
	dot := strings.LastIndex(part, ".")
	if dot <= 0 || dot == len(part)-1 {
		return "", part
	}
	return part[:dot], part[dot+1:]
}

// MaxReadSymbols is the maximum number of symbols accepted by ReadSymbols.
const MaxReadSymbols = 20

// ReadSymbolsOpts configures a batch symbol read with optional 1-hop context.
type ReadSymbolsOpts struct {
	SymbolIDs      []string
	IncludeCallers bool
	IncludeCallees bool
	CallerLimit    int
}

// SymbolSlice is one resolved symbol body plus optional caller/callee context.
type SymbolSlice struct {
	SymbolID          string                    `json:"symbol_id"`
	RequestedSymbolID string                    `json:"requested_symbol_id,omitempty"`
	Recovered         bool                      `json:"recovered,omitempty"`
	FilePath          string                    `json:"file_path,omitempty"`
	StartLine         int                       `json:"start_line,omitempty"`
	EndLine           int                       `json:"end_line,omitempty"`
	Signature         string                    `json:"signature,omitempty"`
	Source            string                    `json:"source,omitempty"`
	Callers           []store.CallerHit         `json:"callers,omitempty"`
	Callees           []store.OutgoingCallEntry `json:"callees,omitempty"`
	Error             string                    `json:"error,omitempty"`
}

// ReadSymbol returns the source text for an indexed symbol.
func ReadSymbol(ctx context.Context, st *store.Store, coord *index.SyncCoordinator, reader *read.Reader, symbolID string) (string, error) {
	slices, err := ReadSymbols(ctx, st, coord, reader, ReadSymbolsOpts{SymbolIDs: []string{symbolID}})
	if len(slices) == 1 && slices[0].Error == "" && err == nil {
		return slices[0].Source, nil
	}
	if err != nil {
		return "", err
	}
	if len(slices) == 0 {
		return "", store.ErrSymbolNotFound
	}
	if _, perr := store.ParseSymbolID(symbolID); perr != nil {
		return "", perr
	}
	return "", store.ErrSymbolNotFound
}

// ReadSymbols resolves and reads up to MaxReadSymbols symbol IDs, optionally attaching
// 1-hop callers and callees. Invalid IDs are reported per-slice without failing the batch
// when at least one ID succeeds. Total source bytes are capped at read.MaxResponseBytes.
func ReadSymbols(ctx context.Context, st *store.Store, coord *index.SyncCoordinator, reader *read.Reader, opts ReadSymbolsOpts) ([]SymbolSlice, error) {
	ids := make([]string, 0, len(opts.SymbolIDs))
	seen := make(map[string]struct{}, len(opts.SymbolIDs))
	for _, id := range opts.SymbolIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("symbol_id or symbol_ids is required")
	}
	if len(ids) > MaxReadSymbols {
		return nil, fmt.Errorf("symbol_ids exceeds maximum of %d", MaxReadSymbols)
	}

	if err := prepareQuery(ctx, coord); err != nil {
		return nil, err
	}

	callerLimit := opts.CallerLimit
	if callerLimit <= 0 {
		callerLimit = 10
	}

	out := make([]SymbolSlice, 0, len(ids))
	totalBytes := 0
	successes := 0

	for _, id := range ids {
		slice := SymbolSlice{SymbolID: id, RequestedSymbolID: id}

		key, parseErr := store.ParseSymbolID(id)
		if parseErr != nil {
			slice.Error = fmt.Sprintf("invalid symbol id: %v", parseErr)
			out = append(out, slice)
			continue
		}

		if coord != nil {
			if err := coord.EnsureFileFresh(ctx, key.FilePath); err != nil {
				if errors.Is(err, index.ErrIndexedFileMissing) {
					slice.Error = fmt.Sprintf("file not found: %s", key.FilePath)
					out = append(out, slice)
					continue
				}
				slice.Error = err.Error()
				out = append(out, slice)
				continue
			}
		}

		sym, err := st.GetSymbolByID(id)
		if err != nil {
			if errors.Is(err, store.ErrInvalidSymbolID) {
				slice.Error = fmt.Sprintf("invalid symbol id: %v", err)
			} else if errors.Is(err, store.ErrSymbolNotFound) {
				slice.Error = fmt.Sprintf("symbol not found: %s (symbol may be stale after edits; re-search to get a fresh symbol_id)", id)
			} else {
				slice.Error = err.Error()
			}
			out = append(out, slice)
			continue
		}

		text, sym, recovered, err := readSymbolWithSanity(ctx, st, coord, reader, id, sym)
		if err != nil {
			slice.Error = err.Error()
			out = append(out, slice)
			continue
		}

		canonical := store.FormatSymbolID(sym)
		slice.SymbolID = canonical
		slice.FilePath = sym.FilePath
		slice.StartLine = sym.StartLine
		slice.EndLine = sym.EndLine
		slice.Signature = sym.Signature
		slice.Recovered = recovered || canonical != id || (key.StartLine > 0 && key.StartLine != sym.StartLine)
		if totalBytes+len(text) > read.MaxResponseBytes {
			return nil, read.ErrResponseTooLarge
		}
		totalBytes += len(text)
		slice.Source = text

		if opts.IncludeCallers {
			symCopy := sym
			hits, err := st.FindCallersWithOptions(store.FindCallersOptions{
				Name:   sym.Name,
				Limit:  callerLimit,
				Target: &symCopy,
			})
			if err != nil {
				slice.Error = fmt.Sprintf("find callers: %v", err)
				out = append(out, slice)
				continue
			}
			if hits == nil {
				hits = []store.CallerHit{}
			}
			slice.Callers = hits
		}

		if opts.IncludeCallees {
			calls, err := st.ListOutgoingCallsInRange(sym.FilePath, sym.StartLine, sym.EndLine)
			if err != nil {
				slice.Error = fmt.Sprintf("list callees: %v", err)
				out = append(out, slice)
				continue
			}
			if calls == nil {
				calls = []store.OutgoingCallEntry{}
			}
			slice.Callees = calls
		}

		successes++
		out = append(out, slice)
	}

	if successes == 0 {
		// Preserve typed errors for single-ID callers.
		if len(ids) == 1 {
			if _, err := store.ParseSymbolID(ids[0]); err != nil {
				return out, err
			}
			return out, store.ErrSymbolNotFound
		}
		return out, fmt.Errorf("no symbols could be read")
	}
	return out, nil
}

func readSymbolWithSanity(ctx context.Context, st *store.Store, coord *index.SyncCoordinator, reader *read.Reader, id string, sym store.SymbolRecord) (string, store.SymbolRecord, bool, error) {
	text, err := reader.ReadSymbol(sym)
	if err != nil {
		return "", sym, false, err
	}
	if symbolSliceSane(sym, text) {
		return text, sym, false, nil
	}
	if coord == nil {
		return "", sym, false, fmt.Errorf("symbol slice mismatch for %s (index may be stale)", id)
	}
	if err := coord.SyncFile(ctx, sym.FilePath); err != nil {
		return "", sym, false, err
	}
	sym2, err := st.GetSymbolByID(id)
	if err != nil {
		return "", sym, false, err
	}
	text2, err := reader.ReadSymbol(sym2)
	if err != nil {
		return "", sym2, false, err
	}
	if !symbolSliceSane(sym2, text2) {
		return "", sym2, false, fmt.Errorf("symbol slice mismatch for %s after reindex", store.FormatSymbolID(sym2))
	}
	return text2, sym2, true, nil
}

// symbolSliceSane checks that the on-disk slice still looks like the indexed symbol.
func symbolSliceSane(sym store.SymbolRecord, text string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	first := firstNonEmptyLine(text)
	// Strip leading "N\t" line prefixes from read.Reader output.
	if tab := strings.IndexByte(first, '\t'); tab >= 0 && isAllDigits(first[:tab]) {
		first = first[tab+1:]
	}
	if sym.Signature != "" {
		sig := strings.TrimSpace(sym.Signature)
		if strings.Contains(first, sig) || strings.HasPrefix(strings.TrimSpace(first), trimSigPrefix(sig)) {
			return true
		}
		// Signature may span; accept name presence with signature fragment.
		if strings.Contains(text, sym.Name) && strings.Contains(text, trimSigPrefix(sig)) {
			return true
		}
	}
	if !strings.Contains(first, sym.Name) && !strings.Contains(text, sym.Name) {
		return false
	}
	if sym.Scope != "" && !strings.Contains(first, sym.Scope) && !strings.Contains(text, sym.Scope) {
		// Scope may be receiver type only present on the def line in Go; require name at least.
		return strings.Contains(first, sym.Name)
	}
	return strings.Contains(first, sym.Name) || strings.Contains(text, sym.Name)
}

func firstNonEmptyLine(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) != "" {
			return line
		}
	}
	return ""
}

func trimSigPrefix(sig string) string {
	sig = strings.TrimSpace(sig)
	if len(sig) > 40 {
		return sig[:40]
	}
	return sig
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// FindCallersOpts configures a callee caller lookup.
type FindCallersOpts struct {
	Name         string
	Names        []string // batch: additional bare names
	SymbolID     string
	SymbolIDs    []string // batch: additional method/function symbol_ids
	Dir          string
	Limit        int
	IncludeTests bool
}

// FindCallersResult holds caller hits for a resolved callee name.
type FindCallersResult struct {
	CalleeName string
	Hits       []store.CallerHit
}

// FindCallersBatchResult aggregates callers for multiple callees.
type FindCallersBatchResult struct {
	Results []FindCallersResult
}

// ErrNoCallers indicates FindCallers found no indexed call sites for the callee.
var ErrNoCallers = errors.New("no callers found")

// FindCallersBatch resolves one or more callees (name/names and/or symbol_id/symbol_ids).
// Method symbol_ids like file#method#Upstream.Available use the bare method name Available
// against call_sites while Target retains scope for qualifier ranking.
func FindCallersBatch(ctx context.Context, st *store.Store, coord *index.SyncCoordinator, opts FindCallersOpts) (FindCallersBatchResult, error) {
	targets := collectFindCallersTargets(opts)
	if len(targets) == 0 {
		return FindCallersBatchResult{}, fmt.Errorf("name or symbol_id is required")
	}
	out := FindCallersBatchResult{Results: make([]FindCallersResult, 0, len(targets))}
	var sawHits bool
	var lastEmpty FindCallersResult
	for _, t := range targets {
		one := opts
		one.Name = t.name
		one.SymbolID = t.symbolID
		one.Names = nil
		one.SymbolIDs = nil
		result, err := FindCallers(ctx, st, coord, one)
		if err != nil {
			if errors.Is(err, ErrNoCallers) {
				lastEmpty = result
				out.Results = append(out.Results, result)
				continue
			}
			return FindCallersBatchResult{}, err
		}
		sawHits = true
		out.Results = append(out.Results, result)
	}
	if !sawHits {
		_ = lastEmpty
		return out, ErrNoCallers
	}
	return out, nil
}

type findCallersTarget struct {
	name     string
	symbolID string
}

func collectFindCallersTargets(opts FindCallersOpts) []findCallersTarget {
	var out []findCallersTarget
	seen := map[string]int{} // bare callee name → index in out
	add := func(name, symbolID string) {
		name = strings.TrimSpace(name)
		symbolID = store.NormalizeSymbolIDInput(strings.TrimSpace(symbolID))
		if name == "" && symbolID == "" {
			return
		}
		// Resolve bare method name from symbol_id so names+symbol_ids dedupe
		// (e.g. names:["Available"] + symbol_ids:["…#Upstream.Available"]).
		if symbolID != "" {
			if parsed, err := store.ParseSymbolID(symbolID); err == nil && parsed.Name != "" {
				if name == "" || name == parsed.Name || name == parsed.Scope+"."+parsed.Name {
					name = parsed.Name
				}
			}
		}
		if strings.Contains(name, ".") {
			if _, bare := splitReceiverMethod(name); bare != "" {
				name = bare
			}
		}
		key := strings.ToLower(name)
		if key == "" {
			key = "id:" + symbolID
		}
		if idx, ok := seen[key]; ok {
			if symbolID != "" && out[idx].symbolID == "" {
				out[idx].symbolID = symbolID
			}
			if name != "" && out[idx].name == "" {
				out[idx].name = name
			}
			return
		}
		seen[key] = len(out)
		out = append(out, findCallersTarget{name: name, symbolID: symbolID})
	}
	add(opts.Name, opts.SymbolID)
	for _, n := range opts.Names {
		add(n, "")
	}
	for _, id := range opts.SymbolIDs {
		add("", id)
	}
	return out
}

// FindCallers returns indexed call sites for a callee by exact name.
// When SymbolID names a method (scope.Name), the bare method identifier is used for call_sites.
func FindCallers(ctx context.Context, st *store.Store, coord *index.SyncCoordinator, opts FindCallersOpts) (FindCallersResult, error) {
	if err := prepareQuery(ctx, coord); err != nil {
		return FindCallersResult{}, err
	}

	name := strings.TrimSpace(opts.Name)
	var target *store.SymbolRecord

	if opts.SymbolID != "" {
		if coord != nil {
			if key, err := store.ParseSymbolID(opts.SymbolID); err == nil {
				_ = coord.EnsureFileFresh(ctx, key.FilePath)
			}
		}
		rec, err := st.GetSymbolByID(opts.SymbolID)
		if err == nil {
			target = &rec
			// Always prefer the indexed bare name (methods: Upstream.Available → Available).
			name = rec.Name
		} else if name == "" {
			parsed, perr := store.ParseSymbolID(opts.SymbolID)
			if perr != nil {
				return FindCallersResult{}, perr
			}
			// ParseSymbolID already splits scope.Name → bare Name.
			name = parsed.Name
			target = &parsed
		}
	}
	if name == "" {
		return FindCallersResult{}, fmt.Errorf("name or symbol_id is required")
	}
	// If the agent passed a scoped display name as Name (e.g. "Upstream.Available"),
	// reduce to the bare identifier used in call_sites.
	if strings.Contains(name, ".") {
		if scope, bare := splitReceiverMethod(name); bare != "" {
			if target == nil {
				target = &store.SymbolRecord{Name: bare, Scope: scope}
			} else if target.Scope == "" {
				target.Scope = scope
			}
			name = bare
		}
	}

	limit := opts.Limit
	if limit <= 0 {
		limit = 20
	}

	run := func() (FindCallersResult, error) {
		t := target
		if t == nil {
			if rec, ok, err := st.LookupUniqueSymbolByName(name); err != nil {
				return FindCallersResult{}, err
			} else if ok {
				t = &rec
			}
		}
		hits, err := st.FindCallersWithOptions(store.FindCallersOptions{
			Name:         name,
			Dir:          opts.Dir,
			Limit:        limit,
			IncludeTests: opts.IncludeTests,
			Target:       t,
		})
		if err != nil {
			return FindCallersResult{}, fmt.Errorf("find callers: %w", err)
		}
		if hits == nil {
			hits = []store.CallerHit{}
		}
		return FindCallersResult{CalleeName: name, Hits: hits}, nil
	}

	result, err := run()
	if err != nil {
		return FindCallersResult{}, err
	}
	if coord != nil {
		paths := make([]string, 0, len(result.Hits)+1)
		for _, h := range result.Hits {
			paths = append(paths, h.FilePath)
		}
		if target != nil && target.FilePath != "" {
			paths = append(paths, target.FilePath)
		}
		refreshed, err := coord.EnsureCandidatesFresh(ctx, paths)
		if err != nil {
			return FindCallersResult{}, err
		}
		if refreshed {
			result, err = run()
			if err != nil {
				return FindCallersResult{}, err
			}
		}
	}
	if len(result.Hits) == 0 {
		return FindCallersResult{CalleeName: name}, ErrNoCallers
	}
	return result, nil
}

// NoCallersMessage returns the agent-facing hint when ErrNoCallers is returned.
func NoCallersMessage(calleeName string) string {
	return fmt.Sprintf(
		"no callers found for %q (exact name match); the indexed callee name may differ — try search_code_skeleton first",
		calleeName,
	)
}

// MapDirectoryOpts configures a directory architecture sketch query.
type MapDirectoryOpts struct {
	Dir          string
	DefLimit     int
	CallLimit    int
	IncludeTests bool // default false
}

// MapDirectory returns symbol definitions and outgoing calls under a repo-relative directory prefix.
func MapDirectory(ctx context.Context, st *store.Store, coord *index.SyncCoordinator, opts MapDirectoryOpts) (store.DirectoryMap, error) {
	if strings.TrimSpace(opts.Dir) == "" {
		return store.DirectoryMap{}, fmt.Errorf("dir is required")
	}

	if err := prepareQuery(ctx, coord); err != nil {
		return store.DirectoryMap{}, err
	}

	run := func() (store.DirectoryMap, error) {
		result, err := st.MapDirectoryWithOptions(store.MapDirectoryOpts{
			Dir:          opts.Dir,
			DefLimit:     opts.DefLimit,
			CallLimit:    opts.CallLimit,
			IncludeTests: opts.IncludeTests,
		})
		if err != nil {
			return store.DirectoryMap{}, fmt.Errorf("map directory: %w", err)
		}
		return result, nil
	}

	result, err := run()
	if err != nil {
		return store.DirectoryMap{}, err
	}
	if coord == nil {
		return result, nil
	}

	paths := make([]string, 0, len(result.Definitions)+len(result.OutgoingCalls))
	for _, d := range result.Definitions {
		paths = append(paths, d.FilePath)
	}
	for _, c := range result.OutgoingCalls {
		paths = append(paths, c.FilePath)
	}
	refreshed, err := coord.EnsureCandidatesFresh(ctx, paths)
	if err != nil {
		return store.DirectoryMap{}, err
	}
	if refreshed {
		result, err = run()
		if err != nil {
			return store.DirectoryMap{}, err
		}
	}
	return result, nil
}

// ErrSyntaxCheckUnavailable indicates syntax check was not compiled in.
var ErrSyntaxCheckUnavailable = errors.New("syntax check requires tree-sitter build")

// CheckFileResult holds the syntax check outcome for a single file.
type CheckFileResult struct {
	FilePath string                  `json:"file_path"`
	OK       bool                    `json:"ok"`
	Errors   []treesitter.ParseError `json:"errors"`
}

// CheckFile parses a file for tree-sitter ERROR nodes on supported extensions.
func CheckFile(_ context.Context, repoRoot, filePath string) (CheckFileResult, error) {
	if strings.TrimSpace(filePath) == "" {
		return CheckFileResult{}, fmt.Errorf("file_path is required")
	}

	if !treesitter.CheckSyntaxEnabled() {
		return CheckFileResult{}, ErrSyntaxCheckUnavailable
	}

	errs, err := treesitter.CheckSyntax(repoRoot, filePath)
	if err != nil {
		return CheckFileResult{}, err
	}
	if errs == nil {
		errs = []treesitter.ParseError{}
	}
	return CheckFileResult{
		FilePath: filePath,
		OK:       len(errs) == 0,
		Errors:   errs,
	}, nil
}
