package index

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/stubbies/litos-mcp/internal/store"
)

// MaxSignatureLen is the maximum rune length of a stored declaration signature.
const MaxSignatureLen = 160

// FillSignatures populates empty Signature (and DocComment) fields from source
// using a single-pass line reader per file. Existing non-empty values are kept.
func FillSignatures(repoRoot string, symbols []store.SymbolRecord) ([]store.SymbolRecord, error) {
	if len(symbols) == 0 {
		return symbols, nil
	}

	root, err := filepath.Abs(repoRoot)
	if err != nil {
		return nil, fmt.Errorf("signature: abs root: %w", err)
	}

	byFile := make(map[string][]int)
	for i, sym := range symbols {
		if sym.Signature != "" && sym.DocComment != "" {
			continue
		}
		byFile[sym.FilePath] = append(byFile[sym.FilePath], i)
	}
	if len(byFile) == 0 {
		return symbols, nil
	}

	out := make([]store.SymbolRecord, len(symbols))
	copy(out, symbols)

	for relPath, indices := range byFile {
		absPath := filepath.Join(root, filepath.FromSlash(relPath))
		lines, err := readFileLines(absPath)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("signature: read %s: %w", relPath, err)
		}
		for _, idx := range indices {
			sym := &out[idx]
			if sym.Signature == "" && sym.StartLine > 0 && sym.StartLine <= len(lines) {
				sym.Signature = ExtractSignatureFromLines(lines, sym.StartLine)
			}
			if sym.DocComment == "" && sym.StartLine > 1 {
				sym.DocComment = PrecedingDocComment(lines, sym.StartLine)
			}
		}
	}
	return out, nil
}

// ExtractSignatureFromLines builds a bounded 1-line declaration signature starting
// at startLine (1-indexed). Joins up to 3 continuation lines while '(' depth > 0
// before '{' or ':', strips bodies past '{', '=>', or trailing ':', and caps length.
func ExtractSignatureFromLines(lines []string, startLine int) string {
	if startLine <= 0 || startLine > len(lines) {
		return ""
	}

	var b strings.Builder
	parenDepth := 0
	joined := 0
	for i := startLine - 1; i < len(lines) && joined < 3; i++ {
		line := lines[i]
		if joined > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(strings.TrimSpace(line))
		joined++

		frag := b.String()
		parenDepth = parenBalance(frag)
		if stopSignatureFragment(frag, parenDepth) {
			break
		}
		if parenDepth <= 0 && joined >= 1 && !strings.Contains(frag, "(") {
			break
		}
	}

	return NormalizeSignature(b.String())
}

// PrecedingDocComment returns the nearest preceding // or # comment line text
// (without the comment marker), skipping blank lines.
func PrecedingDocComment(lines []string, startLine int) string {
	for i := startLine - 2; i >= 0; i-- {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" {
			continue
		}
		switch {
		case strings.HasPrefix(trimmed, "//"):
			return strings.TrimSpace(strings.TrimPrefix(trimmed, "//"))
		case strings.HasPrefix(trimmed, "#") && !strings.HasPrefix(trimmed, "#!"):
			return strings.TrimSpace(strings.TrimPrefix(trimmed, "#"))
		default:
			return ""
		}
	}
	return ""
}

// NormalizeSignature collapses whitespace, trims body delimiters, and caps length.
func NormalizeSignature(sig string) string {
	sig = stripLineComments(sig)
	sig = collapseWhitespace(sig)
	sig = trimSignatureBody(sig)
	sig = strings.TrimSpace(sig)
	return truncateRunes(sig, MaxSignatureLen)
}

func stopSignatureFragment(frag string, parenDepth int) bool {
	if strings.Contains(frag, "{") || strings.Contains(frag, "=>") {
		return true
	}
	if parenDepth <= 0 && strings.HasSuffix(strings.TrimSpace(frag), ":") {
		return true
	}
	if parenDepth <= 0 && strings.Contains(frag, "(") && strings.Contains(frag, ")") {
		return true
	}
	return false
}

func parenBalance(s string) int {
	depth := 0
	inStr := rune(0)
	escaped := false
	for _, r := range s {
		if inStr != 0 {
			if escaped {
				escaped = false
				continue
			}
			if r == '\\' {
				escaped = true
				continue
			}
			if r == inStr {
				inStr = 0
			}
			continue
		}
		switch r {
		case '\'', '"', '`':
			inStr = r
		case '(':
			depth++
		case ')':
			depth--
		}
	}
	return depth
}

func stripLineComments(s string) string {
	// Strip trailing // comments outside strings (best-effort).
	inStr := rune(0)
	escaped := false
	for i := 0; i < len(s); i++ {
		r, size := utf8.DecodeRuneInString(s[i:])
		if inStr != 0 {
			if escaped {
				escaped = false
				i += size - 1
				continue
			}
			if r == '\\' {
				escaped = true
				i += size - 1
				continue
			}
			if r == inStr {
				inStr = 0
			}
			i += size - 1
			continue
		}
		switch r {
		case '\'', '"', '`':
			inStr = r
			i += size - 1
		case '/':
			if i+1 < len(s) && s[i+1] == '/' {
				return strings.TrimSpace(s[:i])
			}
			i += size - 1
		default:
			i += size - 1
		}
	}
	return s
}

func trimSignatureBody(s string) string {
	if idx := strings.Index(s, "{"); idx >= 0 {
		s = s[:idx]
	}
	if idx := strings.Index(s, "=>"); idx >= 0 {
		s = s[:idx]
	}
	s = strings.TrimRightFunc(s, func(r rune) bool {
		return r == ':' || unicode.IsSpace(r)
	})
	return strings.TrimSpace(s)
}

func collapseWhitespace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	prevSpace := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			if !prevSpace && b.Len() > 0 {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		prevSpace = false
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func truncateRunes(s string, max int) string {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	return string(runes[:max])
}

func readFileLines(absPath string) ([]string, error) {
	f, err := os.Open(absPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var lines []string
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return lines, nil
}
