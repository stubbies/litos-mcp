# Multi-harness A/B results

Local overwrite from `python3 benchmarks/run_ab.py`. Do not invent metrics for the committed template.

Generated: `2026-12-07T14:04:43Z`

## Methodology

Headless **stock** vs **+ Litos MCP** on real [caddyserver/caddy](https://github.com/caddyserver/caddy) commits (Claude Code · Cursor CLI · Google Antigravity). Medians over `--runs`; see [benchmarks/README.md](README.md).

Offline CI: `go test ./internal/eval/...`. Legacy Claude fixtures: `go test ./internal/bench/...` / `cmd/litos-bench`.

## Reproduce

```bash
CGO_ENABLED=1 go build -tags treesitter -o bin/litos-mcp ./cmd/litos-mcp
python3 benchmarks/run_ab.py --agents claude,cursor,agy --runs 3 \
  --litos-bin ./bin/litos-mcp --update-readme
```

## Repo / versions

- Repo: `https://github.com/caddyserver/caddy.git` (~122475 LOC)
- Release pin (caller/flow): `v2.11.9` (`0d98caea58f794f88e709b1bef2880996a471bca`)
- Litos: `litos-mcp 1.0.0` (`/Users/vili/dev/apps/litos-mcp/bin/litos-mcp`)
- Models: `{"claude": "", "cursor": "composer-2.5", "agy": ""}`
- CLI versions: `{"agy": "1.5.25"}`
- Runs per cell: `1` (medians reported)

## Aggregates

| Task | Agent | Mode | Pass rate | Median tools | Median peak ctx | Median wall ms | % saved | Speedup |
|---|---|---|---:|---:|---:|---:|---:|---:|
| caddy-refactor-1 | agy | stock | 0.0 | 0 | 0 | 3398 | — | — |

## README showcase (cross-agent)

| Agent Harness | Mode | Tool Calls | Peak Context Tokens | Wall Time | Verified Pass Rate |
|---|---|---:|---:|---:|---:|
| Claude Code | Stock | TBD | TBD | TBD | TBD |
| Claude Code | + Litos MCP | TBD | TBD | TBD | TBD |
| Cursor CLI | Stock | TBD | TBD | TBD | TBD |
| Cursor CLI | + Litos MCP | TBD | TBD | TBD | TBD |
| Google Antigravity | Stock | 0 | 0 | 3.4s | 0% |
| Google Antigravity | + Litos MCP | TBD | TBD | TBD | TBD |

