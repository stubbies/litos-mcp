package index

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ComputeGitFingerprintForTest exposes computeGitFingerprint for unit tests.
func ComputeGitFingerprintForTest(repoRoot string) (string, error) {
	return computeGitFingerprint(repoRoot)
}

// computeGitFingerprint returns a compact fingerprint of git HEAD/index state.
// Empty string means the directory is not a git repository. No git subprocess is used.
func computeGitFingerprint(repoRoot string) (string, error) {
	gitDir, err := resolveGitDir(repoRoot)
	if err != nil {
		return "", err
	}
	if gitDir == "" {
		return "", nil
	}

	parts := make([]string, 0, 4)
	for _, name := range []string{"HEAD", "index", "packed-refs"} {
		part, err := statFingerprint(filepath.Join(gitDir, name))
		if err != nil {
			return "", err
		}
		if part != "" {
			parts = append(parts, name+"="+part)
		}
	}

	// When HEAD is a symbolic ref, include the resolved ref file fingerprint.
	headPath := filepath.Join(gitDir, "HEAD")
	data, err := os.ReadFile(headPath)
	if err == nil {
		line := strings.TrimSpace(string(data))
		if strings.HasPrefix(line, "ref: ") {
			ref := strings.TrimSpace(strings.TrimPrefix(line, "ref: "))
			if ref != "" {
				part, err := statFingerprint(filepath.Join(gitDir, filepath.FromSlash(ref)))
				if err != nil {
					return "", err
				}
				if part != "" {
					parts = append(parts, "ref="+part)
				}
			}
		}
	}

	if len(parts) == 0 {
		return "", nil
	}
	return strings.Join(parts, "|"), nil
}

func resolveGitDir(repoRoot string) (string, error) {
	dotGit := filepath.Join(repoRoot, ".git")
	info, err := os.Stat(dotGit)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", fmt.Errorf("stat .git: %w", err)
	}
	if info.IsDir() {
		return dotGit, nil
	}

	// Worktree: .git is a file containing "gitdir: <path>".
	data, err := os.ReadFile(dotGit)
	if err != nil {
		return "", fmt.Errorf("read .git file: %w", err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "gitdir:") {
			continue
		}
		dir := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
		if dir == "" {
			return "", fmt.Errorf("empty gitdir in %s", dotGit)
		}
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(repoRoot, dir)
		}
		return filepath.Clean(dir), nil
	}
	return "", fmt.Errorf("no gitdir in %s", dotGit)
}

func statFingerprint(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", fmt.Errorf("stat %s: %w", path, err)
	}
	return fmt.Sprintf("%d:%d", info.ModTime().UnixNano(), info.Size()), nil
}
