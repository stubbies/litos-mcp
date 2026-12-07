// Package gitdiff parses unified git diffs (-U0) into per-file line spans.
package gitdiff

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// LineSpan is an inclusive 1-indexed line interval on the new-file side of a diff.
type LineSpan struct {
	Start int
	End   int
}

// FileChange is one path touched by a diff, with new-side line spans (empty when deleted
// or when the only hunks are pure deletions with +count 0).
type FileChange struct {
	Path    string
	Deleted bool
	Spans   []LineSpan
}

var hunkHeaderRe = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// ValidateBaseRef rejects empty-unsafe or option-like git refs that could inject flags.
func ValidateBaseRef(ref string) error {
	if ref == "" {
		return nil
	}
	if strings.HasPrefix(ref, "-") {
		return fmt.Errorf("invalid base ref %q: must not start with '-'", ref)
	}
	for _, r := range ref {
		if unicode.IsSpace(r) || r == 0 {
			return fmt.Errorf("invalid base ref %q: contains whitespace", ref)
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			continue
		}
		switch r {
		case '/', '_', '.', '-', '~', '^', '@', '{', '}', ':':
			continue
		default:
			return fmt.Errorf("invalid base ref %q: disallowed character %q", ref, string(r))
		}
	}
	return nil
}

// ChangedSpans runs git diff -U0 in repoRoot and returns per-file new-side line spans.
// When baseRef is empty, diffs the working tree (staged + unstaged) against HEAD, falling
// back to unstaged-only diff when HEAD is unborn.
func ChangedSpans(ctx context.Context, repoRoot, baseRef string) ([]FileChange, error) {
	if err := ValidateBaseRef(baseRef); err != nil {
		return nil, err
	}
	if strings.TrimSpace(repoRoot) == "" {
		return nil, fmt.Errorf("repo root is required")
	}

	if baseRef == "" {
		out, err := runGitDiff(ctx, repoRoot, "HEAD")
		if err != nil {
			if isUnbornHEAD(err) {
				out, err = runGitDiff(ctx, repoRoot /* no base */)
			}
			if err != nil {
				return nil, err
			}
		}
		return ParseUnifiedDiff(bytes.NewReader(out))
	}

	out, err := runGitDiff(ctx, repoRoot, baseRef)
	if err != nil {
		return nil, err
	}
	return ParseUnifiedDiff(bytes.NewReader(out))
}

func runGitDiff(ctx context.Context, repoRoot string, base ...string) ([]byte, error) {
	args := []string{"-C", repoRoot, "diff", "--no-color", "--no-ext-diff", "-U0"}
	args = append(args, base...)
	cmd := exec.CommandContext(ctx, "git", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, &diffError{err: err, stderr: msg, unborn: looksLikeUnbornHEAD(msg)}
	}
	return stdout.Bytes(), nil
}

type diffError struct {
	err    error
	stderr string
	unborn bool
}

func (e *diffError) Error() string {
	if e.stderr != "" {
		return fmt.Sprintf("git diff: %s", e.stderr)
	}
	return fmt.Sprintf("git diff: %v", e.err)
}

func (e *diffError) Unwrap() error { return e.err }

func isUnbornHEAD(err error) bool {
	var de *diffError
	if errors.As(err, &de) {
		return de.unborn
	}
	return looksLikeUnbornHEAD(err.Error())
}

func looksLikeUnbornHEAD(msg string) bool {
	lower := strings.ToLower(msg)
	return strings.Contains(lower, "unknown revision") ||
		strings.Contains(lower, "bad revision") ||
		strings.Contains(lower, "ambiguous argument 'head'") ||
		strings.Contains(lower, "does not have any commits") ||
		strings.Contains(lower, "needed a single revision")
}

// ParseUnifiedDiff parses a unified diff (-U0 friendly) into per-file changes.
func ParseUnifiedDiff(r io.Reader) ([]FileChange, error) {
	scanner := bufio.NewScanner(r)
	buf := make([]byte, 0, 64*1024)
	scanner.Buffer(buf, 1024*1024)

	var (
		changes    []FileChange
		index      = map[string]int{} // path -> index in changes
		oldPath    string
		currentIdx = -1
		inHeader   bool
	)

	flushDeleted := func(path string) {
		path = strings.TrimSpace(path)
		if path == "" || path == "/dev/null" {
			return
		}
		if i, ok := index[path]; ok {
			changes[i].Deleted = true
			changes[i].Spans = nil
			return
		}
		index[path] = len(changes)
		changes = append(changes, FileChange{Path: path, Deleted: true})
	}

	ensureFile := func(path string) int {
		if i, ok := index[path]; ok {
			return i
		}
		index[path] = len(changes)
		changes = append(changes, FileChange{Path: path})
		return len(changes) - 1
	}

	for scanner.Scan() {
		line := scanner.Text()

		switch {
		case strings.HasPrefix(line, "diff --git "):
			currentIdx = -1
			oldPath = ""
			inHeader = true

		case strings.HasPrefix(line, "--- "):
			oldPath = parseDiffPath(line[4:])
			inHeader = true

		case strings.HasPrefix(line, "+++ "):
			newPath := parseDiffPath(line[4:])
			inHeader = true
			if newPath == "/dev/null" {
				flushDeleted(oldPath)
				currentIdx = -1
				continue
			}
			currentIdx = ensureFile(newPath)
			changes[currentIdx].Deleted = false

		case strings.HasPrefix(line, "@@ "):
			inHeader = false
			_, _, newStart, newCount, err := parseHunkHeader(line)
			if err != nil {
				return nil, err
			}
			if currentIdx < 0 {
				continue
			}
			if newCount <= 0 {
				// Pure deletion on the new side: no intersecting new-file lines.
				continue
			}
			span := LineSpan{Start: newStart, End: newStart + newCount - 1}
			changes[currentIdx].Spans = append(changes[currentIdx].Spans, span)

		default:
			if inHeader {
				continue
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read diff: %w", err)
	}
	return changes, nil
}

func parseDiffPath(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\t'); i >= 0 {
		s = s[:i]
	}
	if s == "/dev/null" {
		return s
	}
	if len(s) >= 2 && (s[0] == 'a' || s[0] == 'b') && s[1] == '/' {
		return s[2:]
	}
	return s
}

func parseHunkHeader(line string) (oldStart, oldCount, newStart, newCount int, err error) {
	m := hunkHeaderRe.FindStringSubmatch(line)
	if m == nil {
		return 0, 0, 0, 0, fmt.Errorf("invalid hunk header: %q", line)
	}
	oldStart, err = strconv.Atoi(m[1])
	if err != nil {
		return 0, 0, 0, 0, fmt.Errorf("invalid hunk header: %q", line)
	}
	oldCount = 1
	if m[2] != "" {
		oldCount, err = strconv.Atoi(m[2])
		if err != nil {
			return 0, 0, 0, 0, fmt.Errorf("invalid hunk header: %q", line)
		}
	}
	newStart, err = strconv.Atoi(m[3])
	if err != nil {
		return 0, 0, 0, 0, fmt.Errorf("invalid hunk header: %q", line)
	}
	newCount = 1
	if m[4] != "" {
		newCount, err = strconv.Atoi(m[4])
		if err != nil {
			return 0, 0, 0, 0, fmt.Errorf("invalid hunk header: %q", line)
		}
	}
	return oldStart, oldCount, newStart, newCount, nil
}
