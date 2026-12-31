# <img src="docs/assets/gitjeera-avatar.png" alt="GitJeera mascot" width="44" align="absmiddle"> kanban *(codename: GitJeera)*

**GitJeera** (`git-jeera` — a subtle kaiju nod to Git-native project orchestration) is a lightweight, **Git-first, forge-agnostic** Kanban board, multi-organization web hub (`kanband`), and issue dependency-graph suite (`CLI`, `TUI`, and `WUI`).

### Why GitJeera?
Git is the underlying SCM powerhouse — not any single proprietary forge. GitJeera is built around standard Git repositories and pluggable forge providers (**Gitea**, **GitHub**, and **GitHub Enterprise**) so your boards, critical-path dependency graphs, and agent dispatch workflows stay portable and vendor-independent.

Its core stays intentionally small:

- detect the active `git` repo from `pwd` (or manage dozens of repos across orgs/forges in `kanband`)
- map issue dependencies (`Blocked by #N`, `Depends on #N`, `Blocks #N`) into a graphical DAG across **CLI**, **TUI**, and **WUI**
- render Kanban lanes and dependency graphs with zero external runtime dependencies
- stay generic and portable across Gitea, GitHub, and any future Git forge

## Why this exists

Your original shell script in [gh-kanban.sh](/data/src/tacitsoft/core/lcm/gh-kanban.sh) proved the core value: a quick board view over GitHub issues grouped by milestone. This project turns that into a reusable CLI with a cleaner UX, JSON output, and a small local UI.

## Why not fork `cline/kanban`

`cline/kanban` is a serious and interesting reference, but it is a different product category.

- It is a full local orchestration platform, not just a GitHub board tool.
- It brings a Node/TypeScript runtime server, a Vite web UI, worktree lifecycle, task sessions, and Cline-specific agent integration.
- It is optimized for agent execution flows first, and GitHub/project board concerns second.

That makes it a good design reference for future agentic features, but a poor base for a small generic public CLI.

The right move here is:

1. build a small Go core around `git` + `gh`
2. keep the board model generic and portable
3. leave clean extension points for future tsctl or agent backends

The detailed comparison lives in [docs/specs/0001-mvp.md](docs/specs/0001-mvp.md).

## Requirements

- `git`
- `gh`
- authenticated GitHub CLI session for the target repository

## Commands

```bash
# Print a milestone-grouped board for the current repo
kanban

# Explicit commands
kanban init
kanban tui
kanban print
kanban deps                  # Graphical Unicode dependency DAG + critical path
kanban graph --ascii         # Plain ASCII dependency graph
kanban deps --blocked-only   # List only blocked open issues and their blockers
kanban deps --json           # Machine-readable dependency DAG JSON
kanban json
kanban serve
kanban open
kanban move 123 review
kanban config show
kanban config runners
kanban config set-repo-key --repo-key solarops.us
kanban config set-runner --runner tsctl --mode implement

# Override repo autodetection
kanban print --repo jmh-devel/solarops.us
kanban serve --path /data/src/tacitsoft/core/solarops.us

# Scaffold repo publish (dry-run by default)
kanban init --owner your-org

# Create lane labels when missing
kanban init --setup-labels

# Execute publish
kanban init --owner your-org --apply

# If origin already points at GitHub, owner can be auto-detected
kanban init --apply

# Launch standalone local UI:
# - picks a free localhost port
# - opens your default browser
# - exits when browser window/tab closes
kanban open
```

## Multi-Org Hub (`kanband`) — Portable Setup (Any GitHub Org, GitHub Enterprise, or Gitea)

`kanband` is a standalone, zero-dependency Go daemon (`cmd/kanband`) that serves an embedded dark-mode multi-organization Kanban web hub (`http://127.0.0.1:3584/`) with an ETag-backed disk cache (`HTTP 304` = zero API quota on unchanged boards).

It has **no hardcoded organizations or paths**, so you can fork/clone `jmh-devel/kanban` on any personal or corporate laptop (GitHub.com, **GitHub Enterprise Server / GHES**, or self-hosted **Gitea**) and organize repositories by **Organization/Account → Custom Repo Grouping → Kanban Board**.

### Quick Start (60 Seconds)

```bash
# 1. Build both binaries (requires Go 1.22+ and git)
git clone https://github.com/jmh-devel/kanban.git
cd kanban
make build
install -Dm755 bin/kanban  ~/.local/bin/kanban
install -Dm755 bin/kanband ~/.local/bin/kanband

# 2. Authenticate with gh CLI (GitHub.com OR corporate GitHub Enterprise Server)
gh auth login                                   # for github.com
# OR for GitHub Enterprise Server (GHES):
gh auth login --hostname github.yourcorp.com

# 3. Start kanband — optionally auto-discovering all git clones under ~/src
kanband --scan-root ~/src
# Open http://127.0.0.1:3584/
```

### Using with Corporate Orgs, GitHub Enterprise (GHES), & Custom Repo Groupings

`kanband` persists its catalog at `~/.config/kanban/server.json` (override with `--config` or `KANBAND_CONFIG`). Tokens are **never** written to `server.json`; each account resolves auth automatically via `gh auth token [--hostname <host>]` or an env var name (`token_env`).

You can add organizations, GitHub Enterprise hosts, Gitea instances, and custom repo groupings from the web UI (`+ Org / Acct` and `+ Repo`), or edit `~/.config/kanban/server.json` directly:

```json
{
  "schema_version": 1,
  "listen_addr": "127.0.0.1:3584",
  "cache_dir": "/home/you/.cache/kanban",
  "cache_ttl_seconds": 300,
  "local_scan_roots": ["/home/you/src/work"],
  "accounts": [
    {
      "id": "my-corp-org",
      "name": "my-corp-org",
      "kind": "org",
      "provider": "github",
      "base_url": "https://github.yourcorp.com/api/v3",
      "token_env": "GH_ENTERPRISE_TOKEN"
    },
    {
      "id": "personal-gh",
      "name": "your-username",
      "kind": "user",
      "provider": "github",
      "base_url": "https://api.github.com"
    }
  ],
  "repos": [
    {
      "slug": "my-corp-org/platform-api",
      "account_id": "my-corp-org",
      "name": "platform-api",
      "group": "Core Platform",
      "provider": "github",
      "base_url": "https://github.yourcorp.com/api/v3",
      "local_path": "/home/you/src/work/platform-api",
      "enabled": true
    },
    {
      "slug": "my-corp-org/ci-pipelines",
      "account_id": "my-corp-org",
      "name": "ci-pipelines",
      "group": "DevOps & CI",
      "provider": "github",
      "base_url": "https://github.yourcorp.com/api/v3",
      "enabled": true
    }
  ]
}
```

- **Custom Repo Groupings:** Set `"group": "Core Platform"` (or pick a group in the `+ Repo` modal) to automatically sub-group repos inside any large organization in the sidebar and filter by group name.
- **Multi-Host Side-by-Side:** `kanband` caches tokens per `(token_env, hostname)`, so you can browse corporate GHES orgs, GitHub.com orgs, and self-hosted Gitea orgs in the same sidebar simultaneously.
- **Background Service (Linux `systemd --user`):**
  ```bash
  install -Dm644 packaging/systemd/kanband.service ~/.config/systemd/user/kanband.service
  systemctl --user daemon-reload
  systemctl --user enable --now kanband.service
  ```
- **Environment Overrides:** `KANBAND_CONFIG`, `KANBAND_LISTEN_ADDR`, `KANBAND_SCAN_ROOTS` (comma-separated), `KANBAND_REPOS_YAML`, `KANBAND_TSCTL_URL` (optional — the `tsctl` status pill stays hidden when unset).

## Local server (single-repo CLI)

```bash
kanban serve --addr 127.0.0.1:3584
```

Then open `http://127.0.0.1:3584`.

## TUI & Dependency Graph

`kanban tui` opens an interactive board. Use `j/k` to move between cards,
`h/l` or `Tab` to change lanes, `Enter` to expand a card (including its
`Dependencies` section), `p` to open the scrollable dependency graph overlay,
`d` to dispatch an issue to an agent, `m` to move lanes, `o` to open the issue
in a browser, and `r` to refresh. Blocked cards are marked `[BLOCKED]`.

In the CLI, `kanban deps` (alias `kanban graph`) renders a graphical terminal
DAG with critical-path and cycle diagnostics. In `kanband`, toggle **Board | Graph**
in the top bar for an interactive SVG dependency graph with critical-path
highlighting and click-to-inspect issue modals.

In narrow terminals, `Enter` opens a plain detail view so the expand action is
still visible even when the full board layout falls back to text rendering.

## Agent dispatch

Both the web UI and TUI dispatch through the same backend path. The dispatch
picker uses configured runners from `kanban config runners` plus `manual`, and
uses per-repo defaults from:

```bash
kanban config set-repo-key --repo-key solarops.us
kanban config set-runner --runner tsctl --mode implement
```

For `tsctl` runners, dispatch executes commands like:

```bash
tsctl agent dispatch solarops.us --runner tsctl --issue 318 --mode implement
```

Manual dispatch records the generated command without executing it. If an issue
already has an active dispatch, the TUI and web UI require a second confirmation
before recording a replacement dispatch.

If Enter in the TUI dispatch modal appears to do nothing:

- ensure you are running the latest installed binary (`make install`)
- configure a repo catalog path when required by your tsctl setup:

```bash
kanban config set-repo-key --repo-key kanban --repos-file /data/src/tacitsoft/infrastructure/tsctl/repos.yaml
```

You can also export `KANBAN_REPOS_FILE` as a fallback.

## Development

```bash
make fmt
make check
make build
```

## Security and quality gates

- `gofmt`
- `go vet`
- `go test`
- `govulncheck` in CI
- `gitleaks` in pre-commit and CI

## Systemd

An example service unit is included at [packaging/systemd/kanban.service](packaging/systemd/kanban.service).

The Debian package also installs [packaging/systemd/kanban.default](packaging/systemd/kanban.default) as `/etc/default/kanban`.

Configure these variables:

- `KANBAN_PATH`: repository path to serve
- `KANBAN_REPO`: optional explicit `owner/repo`
- `KANBAN_ADDR`: bind address (default `127.0.0.1:3584`)

Use systemd drop-ins for per-host overrides:

```bash
sudo systemctl edit kanban
```
