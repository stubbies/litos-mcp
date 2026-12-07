package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Arm identifies a benchmark treatment.
type Arm string

const (
	ArmBaseline  Arm = "baseline"
	ArmTreatment Arm = "treatment"
)

// Manifest is the bench/tasks.json root document.
type Manifest struct {
	Repos  []RepoSpec `json:"repos"`
	Tasks []TaskSpec `json:"tasks"`
}

// RepoSpec pins an open-source repo by URL + commit SHA.
type RepoSpec struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	Commit string `json:"commit"`
	Local  string `json:"local,omitempty"` // optional local path override (e.g. this repo)
}

// TaskSpec describes one A/B workload.
type TaskSpec struct {
	ID        string   `json:"id"`
	Repo      string   `json:"repo"`
	Type      string   `json:"type"` // caller_impact | subsystem_onboarding | seeded_bugfix
	Prompt    string   `json:"prompt"`
	Patch     string   `json:"patch,omitempty"`      // inline unified diff
	PatchFile string   `json:"patch_file,omitempty"` // path relative to process cwd / manifest dir
	Grade     []string `json:"grade,omitempty"`      // argv for Pass/Fail (e.g. go test ./...)
	Timeout   string   `json:"timeout,omitempty"`
}

// Options configures a headless A/B run.
type Options struct {
	ManifestPath string
	OutDir       string
	CacheDir     string
	Agent        string // "claude"
	LitosBin     string
	ClaudeBin    string
	Model        string
	DryRun       bool // parse-only / skip live agent invocation
}

// ArmResult is one task × arm outcome.
type ArmResult struct {
	TaskID  string     `json:"task_id"`
	Repo    string     `json:"repo"`
	Type    string     `json:"type"`
	Arm     Arm        `json:"arm"`
	Metrics RunMetrics `json:"metrics"`
	Error   string     `json:"error,omitempty"`
}

// SuiteResult is the aggregate written to latest.json.
type SuiteResult struct {
	GeneratedAt time.Time   `json:"generated_at"`
	Agent       string      `json:"agent"`
	Model       string      `json:"model,omitempty"`
	Results     []ArmResult `json:"results"`
}

// LoadManifest reads and validates a tasks manifest.
func LoadManifest(path string) (Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Manifest{}, err
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return Manifest{}, fmt.Errorf("parse manifest: %w", err)
	}
	if len(m.Tasks) == 0 {
		return Manifest{}, fmt.Errorf("manifest has no tasks")
	}
	repos := make(map[string]RepoSpec, len(m.Repos))
	for _, r := range m.Repos {
		repos[r.Name] = r
	}
	for _, t := range m.Tasks {
		if _, ok := repos[t.Repo]; !ok {
			return Manifest{}, fmt.Errorf("task %q references unknown repo %q", t.ID, t.Repo)
		}
		if strings.TrimSpace(t.Prompt) == "" {
			return Manifest{}, fmt.Errorf("task %q missing prompt", t.ID)
		}
	}
	return m, nil
}

// RunSuite executes every task in baseline and treatment arms.
func RunSuite(ctx context.Context, opts Options) (SuiteResult, error) {
	manifest, err := LoadManifest(opts.ManifestPath)
	if err != nil {
		return SuiteResult{}, err
	}
	if opts.OutDir == "" {
		opts.OutDir = "bench/results"
	}
	if opts.CacheDir == "" {
		opts.CacheDir = filepath.Join(opts.OutDir, "..", ".cache")
	}
	if opts.Agent == "" {
		opts.Agent = "claude"
	}
	if opts.ClaudeBin == "" {
		opts.ClaudeBin = "claude"
	}
	if opts.LitosBin == "" {
		if p, err := exec.LookPath("litos-mcp"); err == nil {
			opts.LitosBin = p
		} else {
			opts.LitosBin = "./bin/litos-mcp"
		}
	}

	if err := os.MkdirAll(opts.OutDir, 0o755); err != nil {
		return SuiteResult{}, err
	}
	if err := os.MkdirAll(opts.CacheDir, 0o755); err != nil {
		return SuiteResult{}, err
	}

	repoIndex := make(map[string]RepoSpec, len(manifest.Repos))
	for _, r := range manifest.Repos {
		repoIndex[r.Name] = r
	}

	out := SuiteResult{
		GeneratedAt: time.Now().UTC(),
		Agent:       opts.Agent,
		Model:       opts.Model,
	}

	for _, task := range manifest.Tasks {
		repo := repoIndex[task.Repo]
		for _, arm := range []Arm{ArmBaseline, ArmTreatment} {
			res := ArmResult{TaskID: task.ID, Repo: task.Repo, Type: task.Type, Arm: arm}
			if opts.DryRun {
				res.Metrics = RunMetrics{TaskPassed: false}
				res.Error = "dry-run: skipped live agent"
				out.Results = append(out.Results, res)
				continue
			}
			metrics, runErr := runArm(ctx, opts, repo, task, arm)
			res.Metrics = metrics
			if runErr != nil {
				res.Error = runErr.Error()
			}
			out.Results = append(out.Results, res)
		}
	}

	if err := writeOutputs(opts.OutDir, out); err != nil {
		return out, err
	}
	return out, nil
}

func runArm(ctx context.Context, opts Options, repo RepoSpec, task TaskSpec, arm Arm) (RunMetrics, error) {
	workDir, cleanup, err := prepareWorktree(ctx, opts.CacheDir, repo, task, arm)
	if err != nil {
		return RunMetrics{}, err
	}
	defer cleanup()

	patchText := task.Patch
	if patchText == "" && task.PatchFile != "" {
		data, err := readPatchFile(opts.ManifestPath, task.PatchFile)
		if err != nil {
			return RunMetrics{}, err
		}
		patchText = string(data)
	}
	if patchText != "" {
		if err := applyPatch(workDir, patchText); err != nil {
			return RunMetrics{}, err
		}
	}

	mcpConfigPath := filepath.Join(workDir, ".litos-bench-mcp.json")
	switch arm {
	case ArmBaseline:
		if err := os.WriteFile(mcpConfigPath, []byte(`{"mcpServers":{}}`), 0o644); err != nil {
			return RunMetrics{}, err
		}
	case ArmTreatment:
		if err := writeTreatmentConfig(workDir, opts.LitosBin); err != nil {
			return RunMetrics{}, err
		}
		mcpConfigPath = filepath.Join(workDir, ".mcp.json")
	}

	timeout := 15 * time.Minute
	if task.Timeout != "" {
		if d, err := time.ParseDuration(task.Timeout); err == nil {
			timeout = d
		}
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	args := []string{
		"-p", task.Prompt,
		"--output-format", "stream-json",
		"--verbose",
		"--strict-mcp-config",
		"--mcp-config", mcpConfigPath,
		"--dangerously-skip-permissions",
		"--permission-prompts", "none",
	}
	if opts.Model != "" {
		args = append(args, "--model", opts.Model)
	}

	cmd := exec.CommandContext(runCtx, opts.ClaudeBin, args...)
	cmd.Dir = workDir
	cmd.Env = append(os.Environ(), "CLAUDE_PROJECT_DIR="+workDir)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	start := time.Now()
	runErr := cmd.Run()
	elapsed := time.Since(start)

	streamPath := filepath.Join(opts.CacheDir, fmt.Sprintf("%s-%s.jsonl", task.ID, arm))
	_ = os.WriteFile(streamPath, stdout.Bytes(), 0o644)

	metrics, parseErr := ParseStreamJSON(bytes.NewReader(stdout.Bytes()))
	if metrics.WallClockMs == 0 {
		metrics.WallClockMs = elapsed.Milliseconds()
	}
	if parseErr != nil && runErr == nil {
		return metrics, parseErr
	}

	passed := false
	if len(task.Grade) > 0 {
		gradeCtx, gradeCancel := context.WithTimeout(ctx, 10*time.Minute)
		defer gradeCancel()
		grade := exec.CommandContext(gradeCtx, task.Grade[0], task.Grade[1:]...)
		grade.Dir = workDir
		if err := grade.Run(); err == nil {
			passed = true
		}
	} else if runErr == nil && !metrics.IsError && metrics.Subtype == "success" {
		passed = true
	}
	metrics.TaskPassed = passed

	if runErr != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = runErr.Error()
		}
		return metrics, fmt.Errorf("claude: %s", msg)
	}
	return metrics, nil
}

func writeTreatmentConfig(workDir, litosBin string) error {
	absBin := litosBin
	if !filepath.IsAbs(absBin) {
		if p, err := filepath.Abs(absBin); err == nil {
			absBin = p
		}
	}
	mcp := fmt.Sprintf(`{
  "mcpServers": {
    "litos-mcp": {
      "type": "stdio",
      "command": %q,
      "args": ["serve"]
    }
  }
}
`, absBin)
	if err := os.WriteFile(filepath.Join(workDir, ".mcp.json"), []byte(mcp), 0o644); err != nil {
		return err
	}
	claudeMD := `# Code discovery with litos-mcp

Prefer litos-mcp MCP tools over Grep/Glob/Read for discovery.
litos-mcp has no grep tool—never call litos-mcp-grep; use find_callers or search_code_skeleton.
Batch aggressively: Round 1 search+find_callers; Round 2 read_symbol(symbol_ids) up to 20 (callers opt-in).
Stop early (≤4 rounds): answer once primary defs + core interface + 1–2 implementations are verified.

1. map_directory for subsystem sketches
2. search_code_skeleton for keyword / name discovery (filter by signature)
3. outline_file for known files
4. read_symbol with up to 20 symbol_ids (optional include_callers)
5. find_callers / diff_impact for blast radius
6. check_file after edits (tree-sitter builds)

Fall back to Grep only for literal/regex matches the index does not cover.
`
	return os.WriteFile(filepath.Join(workDir, "CLAUDE.md"), []byte(claudeMD), 0o644)
}

func prepareWorktree(ctx context.Context, cacheDir string, repo RepoSpec, task TaskSpec, arm Arm) (string, func(), error) {
	workRoot := filepath.Join(cacheDir, "worktrees", fmt.Sprintf("%s-%s", task.ID, arm))
	_ = os.RemoveAll(workRoot)
	if err := os.MkdirAll(filepath.Dir(workRoot), 0o755); err != nil {
		return "", nil, err
	}

	if repo.Local != "" {
		src := repo.Local
		if !filepath.IsAbs(src) {
			abs, err := filepath.Abs(src)
			if err != nil {
				return "", nil, err
			}
			src = abs
		}
		if err := copyDir(src, workRoot); err != nil {
			return "", nil, err
		}
		return workRoot, func() { _ = os.RemoveAll(workRoot) }, nil
	}

	mirror := filepath.Join(cacheDir, "repos", repo.Name+".git")
	if err := ensureMirror(ctx, mirror, repo.URL); err != nil {
		return "", nil, err
	}
	cmd := exec.CommandContext(ctx, "git", "worktree", "add", "--detach", workRoot, repo.Commit)
	cmd.Dir = mirror
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", nil, fmt.Errorf("git worktree add: %w\n%s", err, out)
	}
	cleanup := func() {
		_ = exec.Command("git", "-C", mirror, "worktree", "remove", "--force", workRoot).Run()
		_ = os.RemoveAll(workRoot)
	}
	return workRoot, cleanup, nil
}

func ensureMirror(ctx context.Context, mirror, url string) error {
	if _, err := os.Stat(filepath.Join(mirror, "HEAD")); err == nil {
		cmd := exec.CommandContext(ctx, "git", "-C", mirror, "fetch", "--tags", "origin")
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("git fetch %s: %w\n%s", url, err, out)
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(mirror), 0o755); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "git", "clone", "--mirror", url, mirror)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git clone --mirror %s: %w\n%s", url, err, out)
	}
	return nil
}

func readPatchFile(manifestPath, patchFile string) ([]byte, error) {
	candidates := []string{
		patchFile,
		filepath.Join(filepath.Dir(manifestPath), patchFile),
	}
	var lastErr error
	for _, p := range candidates {
		data, err := os.ReadFile(p)
		if err == nil {
			return data, nil
		}
		lastErr = err
	}
	return nil, fmt.Errorf("read patch_file %q: %w", patchFile, lastErr)
}

func applyPatch(workDir, patch string) error {
	// Prefer POSIX patch so local copies without .git still work.
	cmd := exec.Command("patch", "-p1", "--forward", "--batch", "--silent")
	cmd.Dir = workDir
	cmd.Stdin = strings.NewReader(patch)
	if out, err := cmd.CombinedOutput(); err == nil {
		return nil
	} else {
		patchErr, patchOut := err, bytes.TrimSpace(out)
		git := exec.Command("git", "apply", "--whitespace=nowarn", "-")
		git.Dir = workDir
		git.Stdin = strings.NewReader(patch)
		if out2, err2 := git.CombinedOutput(); err2 != nil {
			return fmt.Errorf("apply patch: patch: %v (%s); git apply: %v (%s)", patchErr, patchOut, err2, bytes.TrimSpace(out2))
		}
	}
	return nil
}

func writeOutputs(outDir string, suite SuiteResult) error {
	data, err := json.MarshalIndent(suite, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(outDir, "latest.json"), data, 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(outDir, "SUMMARY.md"), []byte(RenderSummaryMarkdown(suite)), 0o644)
}

// RenderSummaryMarkdown builds a copy-pasteable A/B comparison table.
func RenderSummaryMarkdown(suite SuiteResult) string {
	var b strings.Builder
	b.WriteString("# litos-bench summary\n\n")
	fmt.Fprintf(&b, "Generated: %s  \nAgent: `%s`", suite.GeneratedAt.Format(time.RFC3339), suite.Agent)
	if suite.Model != "" {
		fmt.Fprintf(&b, "  \nModel: `%s`", suite.Model)
	}
	b.WriteString("\n\n")
	b.WriteString("| Task | Arm | Turns | Tool calls | Input tok | Cache read | Output tok | Cost USD | Latency ms | Grep rate | Passed |\n")
	b.WriteString("|------|-----|------:|-----------:|----------:|-----------:|-----------:|---------:|-----------:|----------:|:------:|\n")

	byTask := map[string][]ArmResult{}
	order := []string{}
	for _, r := range suite.Results {
		if _, ok := byTask[r.TaskID]; !ok {
			order = append(order, r.TaskID)
		}
		byTask[r.TaskID] = append(byTask[r.TaskID], r)
	}
	for _, id := range order {
		for _, r := range byTask[id] {
			passed := "no"
			if r.Metrics.TaskPassed {
				passed = "yes"
			}
			if r.Error != "" {
				passed = "err"
				if strings.Contains(r.Error, "dry-run") {
					passed = "skip"
				}
			}
			fmt.Fprintf(&b, "| %s | %s | %d | %d | %d | %d | %d | %.4f | %d | %.2f | %s |\n",
				r.TaskID, r.Arm, r.Metrics.NumTurns, r.Metrics.ToolCalls,
				r.Metrics.InputTokens, r.Metrics.CacheReadInputTokens, r.Metrics.OutputTokens,
				r.Metrics.TotalCostUSD, r.Metrics.WallClockMs, r.Metrics.FallbackToGrepRate, passed)
		}
	}
	b.WriteString("\n## Notes\n\n")
	b.WriteString("- **baseline**: stock Claude Code tools only (`Grep`/`Glob`/`Read`/`Edit`).\n")
	b.WriteString("- **treatment**: same prompt with project `.mcp.json` pointing at `litos-mcp serve` + `CLAUDE.md` workflow hints.\n")
	b.WriteString("- Token totals come from the terminal `result.usage` event (not summed per assistant chunk).\n")
	return b.String()
}

func copyDir(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		// Skip bulky / local-only paths.
		if d.IsDir() {
			base := d.Name()
			switch base {
			case ".git", "bench", "bin", "dist", "node_modules", ".cache":
				if rel == base || strings.HasPrefix(rel, base+string(os.PathSeparator)) {
					return filepath.SkipDir
				}
			}
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		if strings.HasPrefix(d.Name(), ".lcn_cache.db") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
}
