package repo

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/stubbies/litos-mcp/internal/crawl"
)

const (
	cacheDBName         = ".lcn_cache.db"
	cacheWALName        = ".lcn_cache.db-wal"
	cacheExcludePattern = ".lcn_cache.db*"
)

// ResolveGitCommonDir returns the git common directory for repoRoot,
// supporting standard .git directories as well as worktree and submodule .git files
// (resolving gitdir and optional commondir pointers).
// Returns ("", false, nil) when repoRoot is not a git repository.
func ResolveGitCommonDir(repoRoot string) (string, bool, error) {
	gitPath := filepath.Join(repoRoot, ".git")
	info, err := os.Stat(gitPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("stat %s: %w", gitPath, err)
	}

	gitDir := gitPath
	if info.Mode().IsRegular() {
		raw, err := os.ReadFile(gitPath)
		if err != nil {
			return "", false, fmt.Errorf("read %s: %w", gitPath, err)
		}
		parsed := parseGitDirPointer(string(raw))
		if parsed == "" {
			return "", false, nil
		}
		if filepath.IsAbs(parsed) {
			gitDir = filepath.Clean(parsed)
		} else {
			gitDir = filepath.Clean(filepath.Join(repoRoot, parsed))
		}
	} else if !info.IsDir() {
		return "", false, nil
	}

	commonDir := gitDir
	commonFile := filepath.Join(gitDir, "commondir")
	if raw, err := os.ReadFile(commonFile); err == nil {
		rel := strings.TrimSpace(string(raw))
		if rel != "" {
			if filepath.IsAbs(rel) {
				commonDir = filepath.Clean(rel)
			} else {
				commonDir = filepath.Clean(filepath.Join(gitDir, rel))
			}
		}
	}

	return commonDir, true, nil
}

func parseGitDirPointer(content string) string {
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "gitdir:") {
			return strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
		}
	}
	return ""
}

// EnsureGitExclude ensures .lcn_cache.db* is ignored by git via <gitCommonDir>/info/exclude.
// It is a no-op for non-git directories and when .gitignore or info/exclude already ignores
// .lcn_cache.db and .lcn_cache.db-wal. If .git is read-only or not writable, it logs a warning
// to stderr and fails open (returning nil).
func EnsureGitExclude(repoRoot string) error {
	commonDir, ok, err := ResolveGitCommonDir(repoRoot)
	if err != nil {
		fmt.Fprintf(os.Stderr, "litos-mcp: warning: inspect git directory for exclude hygiene: %v\n", err)
		return nil
	}
	if !ok {
		return nil
	}

	infoDir := filepath.Join(commonDir, "info")
	excludePath := filepath.Join(infoDir, "exclude")

	rules, err := crawl.NewIgnoreRulesWithExclude(repoRoot, excludePath)
	if err == nil {
		_ = rules.EnterDir(repoRoot)
		if rules.IsIgnored(cacheDBName, false) && rules.IsIgnored(cacheWALName, false) {
			return nil
		}
	}

	existing, err := os.ReadFile(excludePath)
	if err != nil && !os.IsNotExist(err) {
		fmt.Fprintf(os.Stderr, "litos-mcp: warning: read %s: %v\n", excludePath, err)
		return nil
	}
	if hasExcludeLine(string(existing), cacheExcludePattern) {
		return nil
	}

	if err := os.MkdirAll(infoDir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "litos-mcp: warning: create %s: %v\n", infoDir, err)
		return nil
	}

	var entry strings.Builder
	if len(existing) > 0 && existing[len(existing)-1] != '\n' {
		entry.WriteByte('\n')
	}
	entry.WriteString(cacheExcludePattern)
	entry.WriteByte('\n')

	f, err := os.OpenFile(excludePath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		fmt.Fprintf(os.Stderr, "litos-mcp: warning: open %s: %v\n", excludePath, err)
		return nil
	}
	if _, err := f.WriteString(entry.String()); err != nil {
		_ = f.Close()
		fmt.Fprintf(os.Stderr, "litos-mcp: warning: write %s: %v\n", excludePath, err)
		return nil
	}
	if err := f.Close(); err != nil {
		fmt.Fprintf(os.Stderr, "litos-mcp: warning: close %s: %v\n", excludePath, err)
		return nil
	}
	return nil
}

func hasExcludeLine(content, pattern string) bool {
	for _, line := range strings.Split(content, "\n") {
		if strings.TrimSpace(line) == pattern {
			return true
		}
	}
	return false
}
