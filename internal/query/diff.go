package query

import (
	"context"
	"fmt"
	"sort"

	"github.com/stubbies/litos-mcp/internal/gitdiff"
	"github.com/stubbies/litos-mcp/internal/index"
	"github.com/stubbies/litos-mcp/internal/store"
)

// DefaultDiffCallerLimit is the per-symbol caller cap for DiffImpact.
const DefaultDiffCallerLimit = 5

// DiffImpactOpts configures git-diff symbol impact analysis.
type DiffImpactOpts struct {
	Base string
	// IncludeCallers attaches top direct callers for each modified symbol.
	// Defaults to true when DiffImpact is invoked via MCP/CLI helpers that set it.
	IncludeCallers bool
	IncludeTests   bool
	CallerLimit    int
}

// ImpactedSymbol is a symbol whose line span intersects a diff hunk.
type ImpactedSymbol struct {
	SymbolID  string            `json:"symbol_id"`
	FilePath  string            `json:"file_path"`
	Symbol    string            `json:"symbol"`
	Kind      string            `json:"kind"`
	StartLine int               `json:"start_line"`
	EndLine   int               `json:"end_line"`
	Scope     string            `json:"scope,omitempty"`
	Signature string            `json:"signature,omitempty"`
	Callers   []store.CallerHit `json:"callers,omitempty"`
}

// UnscopedHunk is a changed line span that does not intersect any indexed symbol.
type UnscopedHunk struct {
	FilePath  string `json:"file_path"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
}

// DiffImpactResult summarizes symbols, unscoped hunks, and deleted files from a diff.
type DiffImpactResult struct {
	Base              string           `json:"base"`
	ModifiedSymbols   []ImpactedSymbol `json:"modified_symbols"`
	UnscopedHunks     []UnscopedHunk   `json:"unscoped_hunks"`
	DeletedFiles      []string         `json:"deleted_files"`
	ModifiedFileCount int              `json:"modified_file_count"`
}

// DiffImpact maps git diff -U0 line spans onto indexed symbols (and optional callers).
// Modified indexable files are SyncFile'd first so working-tree edits are fresh.
func DiffImpact(ctx context.Context, st *store.Store, coord *index.SyncCoordinator, repoRoot string, opts DiffImpactOpts) (DiffImpactResult, error) {
	if st == nil {
		return DiffImpactResult{}, fmt.Errorf("store is required")
	}
	if repoRoot == "" && coord == nil {
		return DiffImpactResult{}, fmt.Errorf("repo root is required")
	}

	if coord != nil {
		if err := coord.PrepareQuery(ctx); err != nil {
			return DiffImpactResult{}, err
		}
	}

	changes, err := gitdiff.ChangedSpans(ctx, repoRoot, opts.Base)
	if err != nil {
		return DiffImpactResult{}, err
	}

	callerLimit := opts.CallerLimit
	if callerLimit <= 0 {
		callerLimit = DefaultDiffCallerLimit
	}

	baseLabel := opts.Base
	if baseLabel == "" {
		baseLabel = "HEAD"
	}

	out := DiffImpactResult{
		Base:              baseLabel,
		ModifiedSymbols:   []ImpactedSymbol{},
		UnscopedHunks:     []UnscopedHunk{},
		DeletedFiles:      []string{},
		ModifiedFileCount: 0,
	}

	seen := map[string]struct{}{}

	for _, ch := range changes {
		if ch.Deleted {
			out.DeletedFiles = append(out.DeletedFiles, ch.Path)
			if coord != nil {
				_ = coord.RemoveFile(ctx, ch.Path)
			}
			continue
		}
		out.ModifiedFileCount++

		if coord != nil {
			if err := coord.SyncFile(ctx, ch.Path); err != nil {
				return DiffImpactResult{}, fmt.Errorf("sync %s: %w", ch.Path, err)
			}
		}

		symbols, err := st.ListSymbolsByFile(ch.Path)
		if err != nil {
			return DiffImpactResult{}, fmt.Errorf("list symbols %s: %w", ch.Path, err)
		}

		hunkMatched := make([]bool, len(ch.Spans))
		for _, sym := range symbols {
			if !opts.IncludeTests && sym.FileClass != store.FileClassProd {
				continue
			}
			for i, span := range ch.Spans {
				if !lineRangesOverlap(span.Start, span.End, sym.StartLine, sym.EndLine) {
					continue
				}
				hunkMatched[i] = true
				id := store.FormatSymbolID(sym)
				if _, ok := seen[id]; ok {
					continue
				}
				seen[id] = struct{}{}

				impact := ImpactedSymbol{
					SymbolID:  id,
					FilePath:  sym.FilePath,
					Symbol:    sym.Name,
					Kind:      sym.Kind,
					StartLine: sym.StartLine,
					EndLine:   sym.EndLine,
					Scope:     sym.Scope,
					Signature: sym.Signature,
				}
				if opts.IncludeCallers {
					symCopy := sym
					hits, err := st.FindCallersWithOptions(store.FindCallersOptions{
						Name:         sym.Name,
						Limit:        callerLimit,
						IncludeTests: opts.IncludeTests,
						Target:       &symCopy,
					})
					if err != nil {
						return DiffImpactResult{}, fmt.Errorf("find callers for %s: %w", id, err)
					}
					if hits == nil {
						hits = []store.CallerHit{}
					}
					impact.Callers = hits
				}
				out.ModifiedSymbols = append(out.ModifiedSymbols, impact)
			}
		}

		for i, span := range ch.Spans {
			if hunkMatched[i] {
				continue
			}
			out.UnscopedHunks = append(out.UnscopedHunks, UnscopedHunk{
				FilePath:  ch.Path,
				StartLine: span.Start,
				EndLine:   span.End,
			})
		}
		// File touched only by pure deletions (no new-side lines): surface as unscoped.
		if len(ch.Spans) == 0 {
			out.UnscopedHunks = append(out.UnscopedHunks, UnscopedHunk{
				FilePath:  ch.Path,
				StartLine: 0,
				EndLine:   0,
			})
		}
	}

	sort.Strings(out.DeletedFiles)
	sort.Slice(out.ModifiedSymbols, func(i, j int) bool {
		a, b := out.ModifiedSymbols[i], out.ModifiedSymbols[j]
		if a.FilePath != b.FilePath {
			return a.FilePath < b.FilePath
		}
		return a.StartLine < b.StartLine
	})
	sort.Slice(out.UnscopedHunks, func(i, j int) bool {
		a, b := out.UnscopedHunks[i], out.UnscopedHunks[j]
		if a.FilePath != b.FilePath {
			return a.FilePath < b.FilePath
		}
		return a.StartLine < b.StartLine
	})

	return out, nil
}

func lineRangesOverlap(aStart, aEnd, bStart, bEnd int) bool {
	return aStart <= bEnd && aEnd >= bStart
}
