package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"

	"github.com/stubbies/litos-mcp/internal/bench"
)

func main() {
	var (
		manifest = flag.String("manifest", "bench/tasks.json", "Path to A/B task manifest")
		agent    = flag.String("agent", "claude", "Agent harness (currently: claude)")
		outDir   = flag.String("out", "bench/results", "Directory for latest.json + SUMMARY.md")
		cacheDir = flag.String("cache", "bench/.cache", "Git mirror / worktree cache directory")
		litosBin = flag.String("litos-bin", "", "Path to litos-mcp binary (default: PATH or ./bin/litos-mcp)")
		claude   = flag.String("claude-bin", "claude", "Claude Code CLI binary")
		model    = flag.String("model", "", "Optional Claude model override")
		dryRun   = flag.Bool("dry-run", false, "Validate manifest and write empty results without invoking the agent")
	)
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, `litos-bench — headless Claude Code stream-json A/B runner

Runs each task twice:
  baseline   stock Grep/Glob/Read/Edit only (--strict-mcp-config with empty MCP)
  treatment  same prompt + litos-mcp serve via project .mcp.json + CLAUDE.md

Usage:
  go run ./cmd/litos-bench --manifest bench/tasks.json --agent claude --out bench/results

`)
		flag.PrintDefaults()
	}
	flag.Parse()

	if *agent != "claude" {
		fmt.Fprintf(os.Stderr, "litos-bench: unsupported --agent %q (want claude)\n", *agent)
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	suite, err := bench.RunSuite(ctx, bench.Options{
		ManifestPath: *manifest,
		OutDir:       *outDir,
		CacheDir:     *cacheDir,
		Agent:        *agent,
		LitosBin:     *litosBin,
		ClaudeBin:    *claude,
		Model:        *model,
		DryRun:       *dryRun,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "litos-bench: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("wrote %s (%d arm results)\n", *outDir, len(suite.Results))
	fmt.Printf("summary:\n%s", bench.RenderSummaryMarkdown(suite))
}
