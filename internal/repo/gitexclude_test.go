package repo_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stubbies/litos-mcp/internal/repo"
)

func TestEnsureGitExclude_NormalGitDir(t *testing.T) {
	root := t.TempDir()
	gitDir := filepath.Join(root, ".git")
	if err := os.MkdirAll(filepath.Join(gitDir, "info"), 0o755); err != nil {
		t.Fatal(err)
	}

	repo.EnsureGitExclude(root)

	exclude := filepath.Join(gitDir, "info", "exclude")
	content, err := os.ReadFile(exclude)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), ".lcn_cache.db*") {
		t.Fatalf("exclude missing pattern:\n%s", content)
	}
}

func TestEnsureGitExclude_Idempotent(t *testing.T) {
	root := t.TempDir()
	gitDir := filepath.Join(root, ".git")
	if err := os.MkdirAll(filepath.Join(gitDir, "info"), 0o755); err != nil {
		t.Fatal(err)
	}

	repo.EnsureGitExclude(root)
	repo.EnsureGitExclude(root)

	content, err := os.ReadFile(filepath.Join(gitDir, "info", "exclude"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(content), ".lcn_cache.db*") != 1 {
		t.Fatalf("expected pattern once, got:\n%s", content)
	}
}

func TestEnsureGitExclude_SkippedWhenGitignoreHasPattern(t *testing.T) {
	root := t.TempDir()
	gitDir := filepath.Join(root, ".git")
	if err := os.MkdirAll(filepath.Join(gitDir, "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte(".lcn_cache.db*\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	repo.EnsureGitExclude(root)

	exclude := filepath.Join(gitDir, "info", "exclude")
	if _, err := os.Stat(exclude); !os.IsNotExist(err) {
		content, _ := os.ReadFile(exclude)
		if strings.Contains(string(content), ".lcn_cache.db*") {
			t.Fatalf("exclude should not be written when .gitignore already ignores cache:\n%s", content)
		}
	}
}

func TestEnsureGitExclude_WorktreeCommonDir(t *testing.T) {
	root := t.TempDir()
	mainGit := filepath.Join(root, "main.git")
	worktreeGit := filepath.Join(root, "worktrees", "feature")
	worktreeRoot := filepath.Join(root, "feature-wt")
	if err := os.MkdirAll(filepath.Join(mainGit, "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(worktreeGit, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(worktreeRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	relCommon, err := filepath.Rel(worktreeGit, mainGit)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktreeGit, "commondir"), []byte(relCommon+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktreeRoot, ".git"), []byte("gitdir: "+worktreeGit+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	repo.EnsureGitExclude(worktreeRoot)

	exclude := filepath.Join(mainGit, "info", "exclude")
	content, err := os.ReadFile(exclude)
	if err != nil {
		t.Fatalf("expected exclude in common dir: %v", err)
	}
	if !strings.Contains(string(content), ".lcn_cache.db*") {
		t.Fatalf("common exclude missing pattern:\n%s", content)
	}

	// Worktree private git dir should not get the exclude.
	if _, err := os.Stat(filepath.Join(worktreeGit, "info", "exclude")); !os.IsNotExist(err) {
		t.Fatal("exclude written to worktree git dir instead of common dir")
	}
}

func TestEnsureGitExclude_NonGitNoOp(t *testing.T) {
	root := t.TempDir()
	repo.EnsureGitExclude(root)
	if entries, err := os.ReadDir(root); err != nil {
		t.Fatal(err)
	} else if len(entries) != 0 {
		t.Fatalf("non-git root should stay empty, got %v", entries)
	}
}

func TestResolveGitCommonDir_NormalAndMissing(t *testing.T) {
	root := t.TempDir()
	if _, ok, err := repo.ResolveGitCommonDir(root); err != nil || ok {
		t.Fatalf("missing .git: ok=%v err=%v", ok, err)
	}

	gitDir := filepath.Join(root, ".git")
	if err := os.Mkdir(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	got, ok, err := repo.ResolveGitCommonDir(root)
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	want := filepath.Clean(gitDir)
	if got != want {
		t.Fatalf("ResolveGitCommonDir = %q, want %q", got, want)
	}
}
