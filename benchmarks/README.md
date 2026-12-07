# Multi-harness A/B benchmarks

Headless stock vs **+ Litos MCP** comparisons across Claude Code, Cursor CLI, and Google Antigravity on real [caddyserver/caddy](https://github.com/caddyserver/caddy) commits.

## Prerequisites

- Python 3.10+ (stdlib only; no pip deps)
- Go toolchain for grading (`go test`) and building litos
- Treesitter-enabled litos binary:  
  `CGO_ENABLED=1 go build -tags treesitter -o bin/litos-mcp ./cmd/litos-mcp`
- Authenticated CLIs as needed: `claude`, `agent`/`cursor-agent`, `agy`

## Safety

- **Antigravity:** `ConfigGuard` snapshots `~/.gemini/config/mcp_config.json` and restores it on success, failure, and `SIGINT`/`SIGTERM`.
- Harness files (`.cursor/`, `.agents/`, `GEMINI.md`, `AGENTS.md`, `.mcp.json`, …) are quarantined before grading.
- Traces and raw `results.json` are gitignored; never commit API keys (CLIs use existing auth).

## Mine / refresh tasks

```bash
python3 benchmarks/mine_commits.py --repo-cache /tmp/litos-bench-repos
```

Writes validated SHAs into `tasks.json` + `ground_truth/*.json`.

## Run

```bash
CGO_ENABLED=1 go build -tags treesitter -o bin/litos-mcp ./cmd/litos-mcp
python3 benchmarks/run_ab.py \
  --agents claude,cursor,agy \
  --runs 3 \
  --litos-bin ./bin/litos-mcp \
  --update-readme
```

Dry-run (validate tasks, detect CLIs, ensure Caddy cache):

```bash
python3 benchmarks/run_ab.py --dry-run --litos-bin ./bin/litos-mcp
```

## Layout

| Path | Role |
|------|------|
| `tasks.json` | Four real-commit tasks + repo pin |
| `ground_truth/` | Checklists for caller_audit / flow_trace |
| `rules/` | Canonical discovery templates (Cursor / Claude / Antigravity) |
| `lib/` | git, adapters, telemetry, grade, stats, report, ConfigGuard |
| `traces/` | Raw NDJSON (gitignored) |
| `results/` | `results.json` / `FALLBACK.md` (mostly gitignored) |
| `RESULTS.md` | Methodology + latest aggregate table |

Canonical discovery wording is mirrored from `.cursor/rules/litos-code-discovery.mdc` and `internal/mcp/prompts.go` — do not invent a fourth workflow.
