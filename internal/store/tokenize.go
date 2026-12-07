package store

import (
	"fmt"
	"strings"
	"unicode"
)

// SplitIdentifierTokens splits camelCase, PascalCase, ACRONYMCase, snake_case, and
// kebab-case identifiers into lowercased sub-tokens.
//
// Examples:
//
//	ProcessPaymentMiddleware -> process payment middleware
//	JWTVerification          -> jwt verification
//	parseURLPath             -> parse url path
//	parse_v2_url             -> parse v2 url
//	HTML5Parser              -> html5 parser
func SplitIdentifierTokens(ident string) []string {
	ident = strings.TrimSpace(ident)
	if ident == "" {
		return nil
	}

	var tokens []string
	var buf []rune

	flush := func() {
		if len(buf) == 0 {
			return
		}
		tokens = append(tokens, strings.ToLower(string(buf)))
		buf = buf[:0]
	}

	runes := []rune(ident)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r == '_' || r == '-' {
			flush()
			continue
		}
		if len(buf) == 0 {
			buf = append(buf, r)
			continue
		}

		prev := buf[len(buf)-1]

		// lower/digit → Upper starts a new token (camelCase / digit boundary).
		if unicode.IsUpper(r) && (unicode.IsLower(prev) || unicode.IsDigit(prev)) {
			flush()
			buf = append(buf, r)
			continue
		}

		// ACRONYMCase: flush the leading acronym, keep the last upper with the lower.
		// JWTVerification: buf=JWTV, r=e → flush JWT, continue with Ve...
		if unicode.IsLower(r) && unicode.IsUpper(prev) && len(buf) > 1 && isAcronymBuf(buf) {
			last := buf[len(buf)-1]
			buf = buf[:len(buf)-1]
			flush()
			buf = append(buf, last, r)
			continue
		}

		buf = append(buf, r)
	}
	flush()
	return tokens
}

func isAcronymBuf(buf []rune) bool {
	for _, r := range buf {
		if !unicode.IsUpper(r) && !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// NameTokensFor returns space-separated lowercased sub-tokens from name and scope
// for FTS5 name_tokens indexing.
func NameTokensFor(name, scope string) string {
	parts := make([]string, 0, 8)
	parts = append(parts, SplitIdentifierTokens(name)...)
	parts = append(parts, SplitIdentifierTokens(scope)...)
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, " ")
}

// StripIdentPunctuation removes punctuation LLMs often wrap around identifiers
// (leading ".", trailing "()", "[]", quotes, FTS5 metacharacters) so MATCH stays clean.
func StripIdentPunctuation(tok string) string {
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return ""
	}
	tok = strings.Trim(tok, "`\"'")
	tok = strings.TrimLeft(tok, ".")
	for {
		switch {
		case strings.HasSuffix(tok, "()"), strings.HasSuffix(tok, "[]"):
			tok = strings.TrimSpace(tok[:len(tok)-2])
		case strings.HasSuffix(tok, "(") || strings.HasSuffix(tok, ")"):
			tok = strings.TrimSpace(tok[:len(tok)-1])
		default:
			// Drop residual FTS5 operator/punctuation characters inside the token.
			var b strings.Builder
			b.Grow(len(tok))
			for _, r := range tok {
				switch r {
				case '"', '*', '^', '(', ')', '{', '}', '[', ']', ':', '~':
					continue
				default:
					b.WriteRune(r)
				}
			}
			return strings.TrimSpace(b.String())
		}
	}
}

// SplitSearchTerms splits a query on whitespace, commas, or "|" into identifier
// terms with punctuation stripped. Empty terms are dropped.
func SplitSearchTerms(query string) []string {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil
	}
	replacer := strings.NewReplacer(",", " ", "|", " ", ";", " ")
	raw := strings.Fields(replacer.Replace(query))
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, tok := range raw {
		tok = StripIdentPunctuation(tok)
		if tok == "" {
			continue
		}
		if _, ok := seen[tok]; ok {
			continue
		}
		seen[tok] = struct{}{}
		out = append(out, tok)
	}
	return out
}

// BuildFTSQuery builds an FTS5 MATCH expression with compound-identifier boost.
// A camelCase token like ProcessPayment becomes:
//
//	("ProcessPayment" OR ("process" "payment"))
//
// so exact name matches rank highest while sub-token recall still works via name_tokens.
// Tokens are punctuation-stripped (".Available()" → "Available") before matching.
func BuildFTSQuery(query string, matchMode string) string {
	tokens := SplitSearchTerms(query)
	if len(tokens) == 0 {
		return `""`
	}

	parts := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		parts = append(parts, buildFTSTokenClause(tok))
	}

	// FTS5 requires an explicit AND/OR between a parenthesized group and the next
	// term. Implicit whitespace AND fails with: syntax error near ""Token"".
	sep := " AND "
	if normalizeMatchMode(matchMode) == "or" {
		sep = " OR "
	}
	return strings.Join(parts, sep)
}

func buildFTSTokenClause(tok string) string {
	exact := quoteFTSToken(tok)
	sub := SplitIdentifierTokens(tok)
	if len(sub) <= 1 {
		return exact
	}
	// If the only sub-token equals the lowercased whole identifier, no boost needed.
	if len(sub) == 1 && strings.EqualFold(sub[0], tok) {
		return exact
	}
	subQuoted := make([]string, len(sub))
	for i, s := range sub {
		subQuoted[i] = quoteFTSToken(s)
	}
	return fmt.Sprintf("(%s OR (%s))", exact, strings.Join(subQuoted, " "))
}

func quoteFTSToken(tok string) string {
	tok = strings.ReplaceAll(tok, `"`, `""`)
	return `"` + tok + `"`
}
