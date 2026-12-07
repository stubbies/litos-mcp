package mcp

import (
	"fmt"
	"sort"
	"strings"

	"github.com/stubbies/litos-mcp/internal/query"
	"github.com/stubbies/litos-mcp/internal/store"
)

// FormatSearchHits renders search hits as file-grouped compact text.
func FormatSearchHits(hits []store.SearchHit) string {
	if len(hits) == 0 {
		return "no matches"
	}
	var b strings.Builder
	currentFile := ""
	for _, h := range hits {
		if h.FilePath != currentFile {
			if currentFile != "" {
				b.WriteByte('\n')
			}
			currentFile = h.FilePath
			fmt.Fprintf(&b, "# %s\n", h.FilePath)
		}
		writeSymbolLine(&b, h.SymbolID, h.StartLine, h.EndLine, h.Signature)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// FormatOutlineEntries renders outline entries as file-grouped compact text.
func FormatOutlineEntries(entries []store.OutlineEntry) string {
	if len(entries) == 0 {
		return "no symbols"
	}
	var b strings.Builder
	currentFile := ""
	for _, e := range entries {
		if e.FilePath != currentFile {
			if currentFile != "" {
				b.WriteByte('\n')
			}
			currentFile = e.FilePath
			fmt.Fprintf(&b, "# %s\n", e.FilePath)
		}
		writeSymbolLine(&b, e.SymbolID, e.StartLine, e.EndLine, e.Signature)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func writeSymbolLine(b *strings.Builder, symbolID string, start, end int, signature string) {
	// Bracket the copy-pasteable symbol_id so line ranges cannot visually merge into it
	// (LLMs previously copied "...Name|L391-581" from "id | L391-581" formatting).
	fmt.Fprintf(b, "[%s] L%d-%d", symbolID, start, end)
	if signature != "" {
		fmt.Fprintf(b, ": %s", signature)
	}
	b.WriteByte('\n')
}

// FormatCallers renders find_callers hits as compact text.
func FormatCallers(calleeName string, hits []store.CallerHit) string {
	var b strings.Builder
	fmt.Fprintf(&b, "callers of %s (%d):\n", calleeName, len(hits))
	for _, h := range hits {
		enclosing := h.EnclosingSymbolID
		if enclosing == "" {
			enclosing = h.EnclosingSymbol
		}
		callee := h.CalleeName
		if h.Qualifier != "" {
			callee = h.Qualifier + "." + h.CalleeName
		}
		fmt.Fprintf(&b, "%s:%d:%d <- %s [%s]\n", h.FilePath, h.Line, h.Col, enclosing, callee)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// FormatCallersBatch renders multi-callee find_callers results.
func FormatCallersBatch(results []query.FindCallersResult) string {
	var b strings.Builder
	for i, r := range results {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(FormatCallers(r.CalleeName, r.Hits))
	}
	return b.String()
}

// FormatOutlineBatches renders multi-file outline_file results.
func FormatOutlineBatches(paths []string, batches [][]store.OutlineEntry) string {
	var b strings.Builder
	for i, entries := range batches {
		if i > 0 {
			b.WriteByte('\n')
		}
		if len(entries) == 0 && i < len(paths) {
			fmt.Fprintf(&b, "# %s\nno symbols", paths[i])
			continue
		}
		b.WriteString(FormatOutlineEntries(entries))
	}
	return b.String()
}

// FormatDirectoryMap renders a directory architecture sketch as compact text.
func FormatDirectoryMap(result store.DirectoryMap) string {
	var b strings.Builder
	fmt.Fprintf(&b, "dir: %s (defs: %d, calls: %d)\n", result.Dir, result.DefinitionCount, result.OutgoingCallCount)
	if len(result.Definitions) > 0 {
		b.WriteString("defs:\n")
		for _, d := range result.Definitions {
			writeSymbolLine(&b, d.SymbolID, d.StartLine, d.EndLine, d.Signature)
		}
	}
	if len(result.OmittedByFile) > 0 {
		b.WriteString("omitted:\n")
		files := make([]string, 0, len(result.OmittedByFile))
		for fp := range result.OmittedByFile {
			files = append(files, fp)
		}
		sort.Strings(files)
		for _, fp := range files {
			fmt.Fprintf(&b, "%s %d\n", fp, result.OmittedByFile[fp])
		}
	}
	if len(result.OutgoingCalls) > 0 {
		b.WriteString("calls:\n")
		for _, c := range result.OutgoingCalls {
			if c.Count > 0 && c.FilePath == "" {
				fmt.Fprintf(&b, "%s %d\n", c.CalleeName, c.Count)
				continue
			}
			enclosing := c.EnclosingSymbolID
			if enclosing == "" {
				enclosing = "-"
			}
			fmt.Fprintf(&b, "%s:%d %s <- %s\n", c.FilePath, c.Line, c.CalleeName, enclosing)
		}
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// FormatSymbolSlices renders batch read_symbol results as compact text.
func FormatSymbolSlices(slices []query.SymbolSlice) string {
	var b strings.Builder
	for i, s := range slices {
		if i > 0 {
			b.WriteByte('\n')
		}
		if s.Error != "" {
			fmt.Fprintf(&b, "=== %s ===\nerror: %s\n", s.SymbolID, s.Error)
			continue
		}
		fmt.Fprintf(&b, "=== %s (L%d-%d) ===\n", s.SymbolID, s.StartLine, s.EndLine)
		if s.Recovered && s.RequestedSymbolID != "" && s.RequestedSymbolID != s.SymbolID {
			fmt.Fprintf(&b, "note: symbol_id updated (was %s)\n", s.RequestedSymbolID)
		} else if s.Recovered && s.RequestedSymbolID != "" {
			fmt.Fprintf(&b, "note: symbol_id resolved at L%d-%d (requested %s)\n", s.StartLine, s.EndLine, s.RequestedSymbolID)
		}
		b.WriteString(s.Source)
		if !strings.HasSuffix(s.Source, "\n") {
			b.WriteByte('\n')
		}
		if s.Callers != nil {
			callers := compactCallerHits(s.Callers, 5)
			fmt.Fprintf(&b, "callers (%d):", len(callers))
			if len(callers) == 0 {
				b.WriteByte('\n')
			} else {
				b.WriteByte(' ')
				for i, h := range callers {
					if i > 0 {
						b.WriteString("; ")
					}
					enclosing := h.EnclosingSymbolID
					if enclosing == "" {
						enclosing = h.EnclosingSymbol
					}
					fmt.Fprintf(&b, "%s:%d <- %s", h.FilePath, h.Line, enclosing)
				}
				b.WriteByte('\n')
			}
		}
		if s.Callees != nil {
			names := uniqueCalleeNames(s.Callees)
			fmt.Fprintf(&b, "callees (%d):", len(names))
			if len(names) == 0 {
				b.WriteByte('\n')
			} else {
				fmt.Fprintf(&b, " %s\n", strings.Join(names, ", "))
			}
		}
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func uniqueCalleeNames(calls []store.OutgoingCallEntry) []string {
	seen := make(map[string]struct{}, len(calls))
	names := make([]string, 0, len(calls))
	for _, c := range calls {
		if c.CalleeName == "" {
			continue
		}
		if _, ok := seen[c.CalleeName]; ok {
			continue
		}
		seen[c.CalleeName] = struct{}{}
		names = append(names, c.CalleeName)
	}
	return names
}

// compactCallerHits keeps up to max non-test caller refs for read_symbol summaries.
func compactCallerHits(hits []store.CallerHit, max int) []store.CallerHit {
	if max <= 0 {
		max = 5
	}
	out := make([]store.CallerHit, 0, max)
	for _, h := range hits {
		if h.FileClass != store.FileClassProd {
			continue
		}
		out = append(out, h)
		if len(out) >= max {
			break
		}
	}
	// If everything was tests, still surface a tiny sample so the field isn't empty.
	if len(out) == 0 {
		for _, h := range hits {
			out = append(out, h)
			if len(out) >= max {
				break
			}
		}
	}
	return out
}

// FormatCheckFile renders a syntax check result as compact text.
func FormatCheckFile(result query.CheckFileResult) string {
	if result.OK {
		return fmt.Sprintf("ok %s", result.FilePath)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "errors %s (%d):\n", result.FilePath, len(result.Errors))
	for _, e := range result.Errors {
		fmt.Fprintf(&b, "  L%d:%d %s\n", e.Line, e.Col, e.Message)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// FormatDiffImpact renders git-diff symbol impact as compact text.
func FormatDiffImpact(result query.DiffImpactResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "diff impact (base=%s, files=%d):\n", result.Base, result.ModifiedFileCount)
	fmt.Fprintf(&b, "changed symbols (%d):\n", len(result.ModifiedSymbols))
	for _, s := range result.ModifiedSymbols {
		writeSymbolLine(&b, s.SymbolID, s.StartLine, s.EndLine, s.Signature)
		if s.Callers != nil {
			fmt.Fprintf(&b, "  callers (%d):", len(s.Callers))
			if len(s.Callers) == 0 {
				b.WriteByte('\n')
			} else {
				b.WriteByte(' ')
				for i, h := range s.Callers {
					if i > 0 {
						b.WriteString("; ")
					}
					enclosing := h.EnclosingSymbolID
					if enclosing == "" {
						enclosing = h.EnclosingSymbol
					}
					fmt.Fprintf(&b, "%s:%d <- %s", h.FilePath, h.Line, enclosing)
				}
				b.WriteByte('\n')
			}
		}
	}
	if len(result.UnscopedHunks) > 0 {
		fmt.Fprintf(&b, "unscoped hunks (%d):\n", len(result.UnscopedHunks))
		for _, h := range result.UnscopedHunks {
			if h.StartLine == 0 && h.EndLine == 0 {
				fmt.Fprintf(&b, "%s (pure deletion)\n", h.FilePath)
				continue
			}
			fmt.Fprintf(&b, "%s L%d-%d\n", h.FilePath, h.StartLine, h.EndLine)
		}
	}
	if len(result.DeletedFiles) > 0 {
		fmt.Fprintf(&b, "deleted files (%d):\n", len(result.DeletedFiles))
		for _, p := range result.DeletedFiles {
			fmt.Fprintf(&b, "%s\n", p)
		}
	}
	return strings.TrimSuffix(b.String(), "\n")
}
