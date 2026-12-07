package store

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Trailing " L12-34" that LLMs often copy from compact search/outline lines.
var symbolIDLineRangeSuffix = regexp.MustCompile(`\s+L\d+(-\d+)?\s*$`)

var (
	// ErrInvalidSymbolID indicates a symbol_id string could not be parsed.
	ErrInvalidSymbolID = errors.New("invalid symbol id")
	// ErrSymbolNotFound indicates no indexed symbol matches the given symbol_id.
	ErrSymbolNotFound = errors.New("symbol not found")
)

// SymbolRecord is a structural code symbol extracted from a source file.
type SymbolRecord struct {
	Name       string
	FilePath   string
	Kind       string
	Scope      string
	StartLine  int
	EndLine    int
	StartByte  int // -1 when unset (stored as NULL)
	EndByte    int // -1 when unset (stored as NULL)
	Ordinal    int // 1-based disambiguator within (file_path, kind, scope, name)
	Signature  string
	DocComment string
	NameTokens string // space-separated sub-tokens; computed at upsert when empty
	Callees    string // space-separated distinct outgoing callee names (FTS body-aware search)
	FileClass  int    // FileClassProd / FileClassTest / FileClassGenerated
}

// FormatSymbolID returns a line-independent identifier derived from indexed symbol fields.
// Formats:
//   - {file_path}#{kind}#{name} when Scope is empty and Ordinal <= 1
//   - {file_path}#{kind}#{scope}.{name} when Scope is set
//   - append @{ordinal} only when Ordinal > 1
//
// Legacy callers may still hold {file_path}#{kind}#{name}#{start_line} IDs; ParseSymbolID
// and GetSymbolByID accept both forms.
func FormatSymbolID(rec SymbolRecord) string {
	var id string
	if rec.Scope != "" {
		id = fmt.Sprintf("%s#%s#%s.%s", rec.FilePath, rec.Kind, rec.Scope, rec.Name)
	} else {
		id = fmt.Sprintf("%s#%s#%s", rec.FilePath, rec.Kind, rec.Name)
	}
	if rec.Ordinal > 1 {
		id = fmt.Sprintf("%s@%d", id, rec.Ordinal)
	}
	return id
}

// NormalizeSymbolIDInput strips LLM copy-paste junk from compact tool output
// (brackets, "|L391-581", " | L391-581 | sig", trailing line ranges).
func NormalizeSymbolIDInput(id string) string {
	id = strings.TrimSpace(id)
	id = strings.Trim(id, "`\"'")
	if strings.HasPrefix(id, "[") {
		if end := strings.Index(id, "]"); end > 0 {
			id = id[1:end]
		}
	}
	id = strings.TrimSpace(strings.TrimPrefix(id, "id:"))
	// Pipe suffixes with or without spaces: "|L391-581", " | L391-581 | sig".
	if i := strings.Index(id, "|"); i >= 0 {
		id = strings.TrimSpace(id[:i])
	}
	if i := strings.Index(id, " (L"); i >= 0 {
		id = strings.TrimSpace(id[:i])
	}
	if loc := symbolIDLineRangeSuffix.FindStringIndex(id); loc != nil {
		id = strings.TrimSpace(id[:loc[0]])
	}
	return strings.TrimSpace(id)
}

// ParseSymbolID parses a symbol ID produced by FormatSymbolID, including legacy
// 4-part {file_path}#{kind}#{name}#{start_line} IDs. Parsing is right-anchored so
// file paths may contain '#'; symbol names must not.
func ParseSymbolID(id string) (SymbolRecord, error) {
	id = NormalizeSymbolIDInput(id)
	if id == "" {
		return SymbolRecord{}, fmt.Errorf("%w: empty id", ErrInvalidSymbolID)
	}

	ordinal := 1
	if at := strings.LastIndex(id, "@"); at >= 0 {
		suffix := id[at+1:]
		if n, err := strconv.Atoi(suffix); err == nil && n > 0 && isAllDigits(suffix) {
			ordinal = n
			id = id[:at]
		}
	}

	hashCount := strings.Count(id, "#")
	if hashCount < 2 {
		return SymbolRecord{}, fmt.Errorf("%w: %q: missing separators", ErrInvalidSymbolID, id)
	}

	last := strings.LastIndex(id, "#")
	lastPart := id[last+1:]
	rest := id[:last]

	// Legacy: trailing #<digits> after ≥3 '#' separators.
	if hashCount >= 3 && isAllDigits(lastPart) {
		startLine, err := strconv.Atoi(lastPart)
		if err != nil || startLine <= 0 {
			return SymbolRecord{}, fmt.Errorf("%w: %q: bad start_line", ErrInvalidSymbolID, id)
		}
		nameSep := strings.LastIndex(rest, "#")
		if nameSep < 0 {
			return SymbolRecord{}, fmt.Errorf("%w: %q: missing separators", ErrInvalidSymbolID, id)
		}
		name := rest[nameSep+1:]
		rest = rest[:nameSep]
		kindSep := strings.LastIndex(rest, "#")
		if kindSep < 0 {
			return SymbolRecord{}, fmt.Errorf("%w: %q: missing separators", ErrInvalidSymbolID, id)
		}
		kind := rest[kindSep+1:]
		filePath := rest[:kindSep]
		if filePath == "" || kind == "" || name == "" {
			return SymbolRecord{}, fmt.Errorf("%w: %q: empty field", ErrInvalidSymbolID, id)
		}
		return SymbolRecord{
			FilePath:  filePath,
			Kind:      kind,
			Name:      name,
			StartLine: startLine,
			Ordinal:   ordinal,
		}, nil
	}

	// Canonical: {file}#{kind}#{name} or {file}#{kind}#{scope}.{name}
	namePart := lastPart
	kindSep := strings.LastIndex(rest, "#")
	if kindSep < 0 {
		return SymbolRecord{}, fmt.Errorf("%w: %q: missing separators", ErrInvalidSymbolID, id)
	}
	kind := rest[kindSep+1:]
	filePath := rest[:kindSep]
	if filePath == "" || kind == "" || namePart == "" {
		return SymbolRecord{}, fmt.Errorf("%w: %q: empty field", ErrInvalidSymbolID, id)
	}

	scope, name := splitScopeName(namePart)
	if name == "" {
		return SymbolRecord{}, fmt.Errorf("%w: %q: empty name", ErrInvalidSymbolID, id)
	}

	return SymbolRecord{
		FilePath: filePath,
		Kind:     kind,
		Name:     name,
		Scope:    scope,
		Ordinal:  ordinal,
	}, nil
}

func splitScopeName(part string) (scope, name string) {
	dot := strings.LastIndex(part, ".")
	if dot <= 0 || dot == len(part)-1 {
		return "", part
	}
	return part[:dot], part[dot+1:]
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// AssignOrdinals sets 1-based Ordinal values within each (file_path, kind, scope, name)
// group, ordered by start_line. Mutates symbols in place and returns the same slice.
func AssignOrdinals(symbols []SymbolRecord) []SymbolRecord {
	type key struct {
		file, kind, scope, name string
	}
	groups := make(map[key][]int)
	for i, sym := range symbols {
		k := key{sym.FilePath, sym.Kind, sym.Scope, sym.Name}
		groups[k] = append(groups[k], i)
	}
	for _, indices := range groups {
		// Sort indices by start_line (stable for equal lines via original order).
		for i := 0; i < len(indices); i++ {
			for j := i + 1; j < len(indices); j++ {
				if symbols[indices[j]].StartLine < symbols[indices[i]].StartLine {
					indices[i], indices[j] = indices[j], indices[i]
				}
			}
		}
		for n, idx := range indices {
			symbols[idx].Ordinal = n + 1
		}
	}
	return symbols
}

// OutlineEntry is a symbol in a single-file outline (search hit shape without matched_in).
type OutlineEntry struct {
	SymbolID  string `json:"symbol_id"`
	FilePath  string `json:"file_path"`
	Symbol    string `json:"symbol"`
	Kind      string `json:"kind"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Scope     string `json:"scope"`
	Signature string `json:"signature,omitempty"`
}

// OutlineEntryFromRecord builds an outline entry from an indexed symbol.
func OutlineEntryFromRecord(rec SymbolRecord) OutlineEntry {
	return OutlineEntry{
		SymbolID:  FormatSymbolID(rec),
		FilePath:  rec.FilePath,
		Symbol:    rec.Name,
		Kind:      rec.Kind,
		StartLine: rec.StartLine,
		EndLine:   rec.EndLine,
		Scope:     rec.Scope,
		Signature: rec.Signature,
	}
}

// SearchHit is a single FTS search result with line-range metadata.
type SearchHit struct {
	SymbolID  string `json:"symbol_id"`
	FilePath  string `json:"file_path"`
	Symbol    string `json:"symbol"`
	Kind      string `json:"kind"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Scope     string `json:"scope"`
	Signature string `json:"signature,omitempty"`
	Callees   string `json:"callees,omitempty"`
	MatchedIn string `json:"matched_in"`
}

// SearchOptions configures search behavior.
type SearchOptions struct {
	// MatchMode is "and" (default) or "or" for multi-token FTS queries.
	// When "and" (or default) yields zero hits on a multi-term query, SearchWithOptions
	// automatically retries with OR + BM25 ranking in the same call.
	MatchMode string
	// NameMatch selects symbol name lookup instead of FTS when set to "exact" or "contains".
	// Multi-term queries (whitespace/comma/|) match ANY term (OR) and rank by term coverage.
	NameMatch string
	// IncludeTests includes test/mock/generated files (file_class != prod). Default false.
	IncludeTests bool
	// Dir, when set, restricts hits to that repo-relative path prefix (file or directory).
	// Test/mock directories also auto-enable IncludeTests.
	Dir string
}

// FileMeta tracks indexed file identity for incremental reindexing.
type FileMeta struct {
	Path    string
	MtimeNs int64
	Size    int64
}

// CallSiteRecord is a callee invocation extracted from a source file.
type CallSiteRecord struct {
	CalleeName        string
	FilePath          string
	Line              int
	Col               int
	Qualifier         string // e.g. "billing" in billing.ProcessPayment()
	EnclosingName     string
	EnclosingKind     string
	EnclosingScope    string
	EnclosingSymbolID string // computed at index time
	FileClass         int
}

// FileImport is a per-file import binding used for caller disambiguation.
type FileImport struct {
	FilePath   string
	LocalName  string // package/module alias as used in source
	ImportPath string // import path or module specifier
}

// FindCallersOptions configures FindCallersWithOptions.
type FindCallersOptions struct {
	Name         string
	Dir          string
	Limit        int
	IncludeTests bool
	// Target, when set, enables qualifier/import confidence scoring.
	Target *SymbolRecord
}

// DirectoryMap is a directory-level architecture sketch: definitions and outgoing calls.
type DirectoryMap struct {
	Dir               string              `json:"dir"`
	Definitions       []OutlineEntry      `json:"definitions"`
	OutgoingCalls     []OutgoingCallEntry `json:"outgoing_calls"`
	DefinitionCount   int                 `json:"definition_count"`
	OutgoingCallCount int                 `json:"outgoing_call_count"`
	// OmittedByFile counts definitions excluded by def_limit, keyed by file_path.
	// Present when def_limit truncates; empty/nil when every definition fits.
	OmittedByFile map[string]int `json:"omitted_by_file,omitempty"`
}

// OutgoingCallEntry is a callee invocation originating from files under a directory prefix.
// For map_directory summaries, FilePath/Line may be empty and Count holds the aggregate.
type OutgoingCallEntry struct {
	CalleeName        string `json:"callee_name"`
	FilePath          string `json:"file_path,omitempty"`
	Line              int    `json:"line,omitempty"`
	EnclosingSymbolID string `json:"enclosing_symbol_id,omitempty"`
	Count             int    `json:"count,omitempty"`
}

// CallerHit is a JSON-serializable find_callers result.
type CallerHit struct {
	CalleeName        string `json:"callee_name"`
	FilePath          string `json:"file_path"`
	Line              int    `json:"line"`
	Col               int    `json:"col"`
	Qualifier         string `json:"qualifier,omitempty"`
	EnclosingSymbol   string `json:"enclosing_symbol"`
	EnclosingKind     string `json:"enclosing_kind"`
	EnclosingScope    string `json:"enclosing_scope"`
	EnclosingSymbolID string `json:"enclosing_symbol_id,omitempty"`
	Confidence        int    `json:"confidence,omitempty"`
	FileClass         int    `json:"file_class,omitempty"`
}

// ResolveEnclosingSymbol returns the innermost indexed symbol enclosing line.
// On overlap, the symbol with the smallest line span wins.
func ResolveEnclosingSymbol(symbols []SymbolRecord, line int) (name, kind, scope string) {
	best := ResolveEnclosingSymbolRecord(symbols, line)
	if best == nil {
		return "", "", ""
	}
	return best.Name, best.Kind, best.Scope
}

// ResolveEnclosingSymbolRecord returns the innermost indexed symbol enclosing line.
func ResolveEnclosingSymbolRecord(symbols []SymbolRecord, line int) *SymbolRecord {
	var best *SymbolRecord
	bestSpan := -1
	for i := range symbols {
		sym := &symbols[i]
		if sym.StartLine <= line && line <= sym.EndLine {
			span := sym.EndLine - sym.StartLine
			if best == nil || span < bestSpan {
				best = sym
				bestSpan = span
			}
		}
	}
	return best
}
