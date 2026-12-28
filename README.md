# concord

concord stops AI coding agents from editing a file they have an outdated view of,
and shows which agent is working on what.

It is a small Go service that runs next to [Claude Code](https://code.claude.com/docs).
Claude Code tells it about every read and edit through
[hooks](https://code.claude.com/docs/en/hooks), and it blocks an edit when the file
has changed since that agent last read it.

**Contents:**
[Should you use it?](#should-you-use-it) ·
[How it works](#how-it-works) ·
[Quickstart](#quickstart) ·
[Everyday use](#everyday-use) ·
[Troubleshooting](#troubleshooting) ·
[Configuration](#configuration) ·
[What it guarantees](#what-it-guarantees) ·
[Dashboard](#dashboard-and-event-feed) ·
[Kubernetes](#kubernetes) ·
[Development](#development) ·
[Project docs](#project-docs) ·
[License](#license)

## Should you use it?

**Status: it works, and no further development is planned.** Claude Code now does
most of what concord was built for. Since version 2.1.208 its own Edit tool
[handles files that changed after the last read](https://code.claude.com/docs/en/tools-reference#edit-tool-behavior).
This is what 2.1.358 did with and without concord, in two runs per case without it:

| Someone else changed the file, then the agent... | Claude Code alone | With concord |
|---|---|---|
| edits the same lines | refused, must re-read | same |
| overwrites the whole file | refused, must re-read | same |
| edits different lines | applied; the other change is kept and the agent is told about it | blocked until it re-reads |

- **Use concord** if several agents must share one checkout and you want a re-read
  before *every* edit to a changed file, or a record of who is working on what.
- **Otherwise, use Claude Code alone.** For parallel agents, start with a
  [worktree per agent](https://code.claude.com/docs/en/worktrees).

concord compares one file at a time. A change that breaks code in *another* file is
for your compiler and tests to catch.

## How it works

Say an agent reads `main.go`. You then change that file in your editor, and the
agent tries to edit it from memory:

```mermaid
sequenceDiagram
    participant You as You (any editor)
    participant Agent as Claude Code
    participant Concord as concord
    Agent->>Concord: I read main.go (hash A)
    You->>You: change main.go (now hash B)
    Agent->>Concord: may I edit main.go?
    Concord-->>Agent: No: it changed since you last read it
    Agent->>Concord: I read main.go again (hash B)
    Agent->>Concord: may I edit main.go?
    Concord-->>Agent: Yes
```

Your editor never talks to concord. Changing the file changes its hash, and that is
enough. There is nothing to reserve or release, so a crashed agent leaves nothing
to clean up.

concord does two separate jobs:

- **The version check** blocks stale edits, as above.
- **The intent registry** records what each agent was asked to do and which files it
  touched. You or a coordinating agent can query it before handing out work. It only
  informs and never blocks anything.

### The parts

| Part | What it is |
|---|---|
| `concord` | The daemon: one background process per machine that answers "is this edit stale?" |
| `concord-hook` | A small program that Claude Code runs on each read, edit and shell command. It asks the daemon. |
| [Dragonfly](https://www.dragonflydb.io/) | A Redis-compatible in-memory database that holds concord's short-lived state. |

<details>
<summary>What each hook does</summary>

| Hook | Tool | What it does |
|---|---|---|
| `PreToolUse` | Edit/Write/MultiEdit/NotebookEdit | `CheckEdit`: blocks a stale edit (exit 2) |
| `PreToolUse` | Bash/PowerShell | no RPC; snapshots HEAD and the dirty files' hashes, so the sweep can tell what the command wrote |
| `PreToolUse` | Agent/Task | no RPC; keeps the delegation prompt for `SubagentStart`, whose own input has none |
| `PostToolUse` | Read | `RecordRead`: records the read-hash (plus `AppendActual` with `CONCORD_RECORD_READS`) |
| `PostToolUse` | edit tools | `RecordRead` (advance own hash) + `AppendActual` |
| `PostToolUse`, `PostToolUseFailure` | Bash/PowerShell | `git status` sweep → `ReconcileFileChange` + `AppendActual` for files the command created, changed or deleted; the read-hash advances only if the actor was current on the file just before (ADR-0008) |
| `SubagentStart` | — | `RegisterPredicted`: the predicted footprint, from the kept delegation prompt |

</details>

## Quickstart

This takes about five minutes on Linux, macOS or Windows. You need:

- [Go](https://go.dev/dl/) 1.26.12 or newer
- [Docker](https://docs.docker.com/get-docker/), running
- [Git](https://git-scm.com/)
- [Claude Code](https://code.claude.com/docs)

Commands work in any shell unless a PowerShell version is shown.

### 1. Install concord

```sh
git clone https://github.com/Kminhas21/concord.git
cd concord
go install ./cmd/concord ./cmd/concord-hook
```

This puts both programs in Go's `bin` folder, which must be on your `PATH`. Check:

```sh
concord-hook
```

You should see `usage: concord-hook <pre-tool-use|post-tool-use|subagent-start>`. If
the command is not found, add the folder to your `PATH` and open a new terminal. It is
`bin` inside the path that `go env GOPATH` prints.

### 2. Start Dragonfly

```sh
docker run -d --name concord-dragonfly --ulimit memlock=-1 -p 127.0.0.1:6379:6379 docker.dragonflydb.io/dragonflydb/dragonfly:latest --proactor_threads=2 --maxmemory=512mb
```

The last two options keep it small. Without them it uses every CPU core and can need
gigabytes of memory. `127.0.0.1` keeps it private to your machine, because it has no
password.

### 3. Start the daemon

```sh
concord
```

Leave it running in its own terminal. You should see:

```
concord: team-token auth OFF (CONCORD_TOKEN unset)
concord listening on 127.0.0.1:8973 (dragonfly=127.0.0.1:6379, intent_ttl=10m0s)
```

Auth being off is fine here, since only your machine can reach it. To check that it can
also reach Dragonfly, open <http://127.0.0.1:8973/readyz>. It should say `ok`.

### 4. Connect Claude Code

Claude Code reads hooks from a settings file:

- **One project:** `.claude/settings.json` in that project
- **All your projects:** `~/.claude/settings.json`

If the project has no such file yet, copy the sample. Run this from the concord folder,
with your own project path:

```sh
mkdir -p /path/to/your-project/.claude
cp docs/hooks/settings.sample.json /path/to/your-project/.claude/settings.json
```

```powershell
# PowerShell
New-Item -ItemType Directory -Force C:\path\to\your-project\.claude
Copy-Item docs\hooks\settings.sample.json C:\path\to\your-project\.claude\settings.json
```

**If the file already exists, do not overwrite it.** Copy the entries under `"hooks"`
from [the sample](docs/hooks/settings.sample.json) into it. Then start a new Claude Code
session. The project should be a Git repository, because concord uses Git to see what
shell commands changed.

### 5. See it work

1. Ask Claude Code: `Read main.go` (any file will do).
2. In your own editor, add a comment at the end of that file and save.
3. Ask Claude Code to change a different line, `without re-reading the file`.

The edit is blocked, and Claude re-reads the file and tries again:

```
concord: main.go changed since you last read it; re-read and retry
```

Your comment is still there afterwards. If Claude re-reads the file by itself first,
nothing is blocked. That is also correct.

## Everyday use

**Start and stop.** Press Ctrl+C to stop the daemon. Dragonfly keeps running until you
stop it. Next time:

```sh
docker start concord-dragonfly
concord
```

**See who is working on a file.** Use paths relative to the project root:

```sh
curl -sS -H 'Content-Type: application/json' -d '{"paths":["src/main.go"]}' http://127.0.0.1:8973/concord.v1.CoordinationService/QueryIntent
```

```powershell
# PowerShell
Invoke-RestMethod -Method Post -ContentType 'application/json' -Body '{"paths":["src/main.go"]}' http://127.0.0.1:8973/concord.v1.CoordinationService/QueryIntent | ConvertTo-Json -Depth 5
```

Each match is one agent. `pathOverlap` means it works on a file you asked about, and
`divergentPaths` are files it touched beyond what its task named. A normal session has no
such task, so all its files are listed there. Records expire after 10 minutes without
activity. To have a coordinating agent run this before it delegates work, see
[the orchestrator guide](docs/hooks/orchestrator-query.md).

**Update.** Run `git pull` and `go install ./cmd/concord ./cmd/concord-hook`, restart the
daemon, and copy the hook settings again. Always update both programs together. This
matters most when coming from v0.1.0, which had a bug that could hide someone else's
change (ADR-0008).

**Remove.** Delete concord's entries from your Claude Code settings, stop the daemon, and
run `docker rm -f -v concord-dragonfly`.

## Troubleshooting

| What you see | What to do |
|---|---|
| `concord-hook: command not found` | Go's `bin` folder is not on the `PATH` that Claude Code sees. Fix step 1, then restart Claude Code from a new terminal. |
| `version check unavailable, edit UNPROTECTED` | The hook cannot reach the daemon, so the edit went through unchecked. Start `concord`, and check that `/readyz` says `ok`. |
| `/readyz` does not say `ok` | The daemon cannot reach Dragonfly. Run `docker start concord-dragonfly`. |
| `port is already allocated` in step 2 | Something else uses port 6379. Use `-p 127.0.0.1:6380:6379`, and set `CONCORD_DRAGONFLY_ADDR=127.0.0.1:6380` for the daemon. |
| Edits are never blocked | Run `/hooks` in Claude Code to check that the hooks are loaded, and start a new session after changing settings. |
| Claude is blocked on a file that only its own shell command changed | Is the project a Git repository? Without Git, concord cannot tell who made the change. Re-reading the file always clears the block. |

## Configuration

Everything has a working default. Set these as environment variables, for the daemon in
the terminal that runs it and for the hook in the terminal that runs Claude Code.

| Variable | Read by | Default | Meaning |
|---|---|---|---|
| `CONCORD_ADDR` | daemon, hook | `127.0.0.1:8973` | Daemon: listen address. Hook: daemon address, as `host:port` or a full URL. Set `CONCORD_TOKEN` before you listen beyond your own machine. |
| `CONCORD_TOKEN` | daemon, hook | unset | Team token (ADR-0011). The daemon requires it on every call; the hook sends it. Empty means no authentication. |
| `CONCORD_DRAGONFLY_ADDR` | daemon | `127.0.0.1:6379` | Dragonfly address. |
| `CONCORD_INTENT_TTL` | daemon | `600s` | How long an intent record lives without activity. |
| `CONCORD_RECORD_READS` | hook | unset | Set to `1`, `true`, `yes` or `on` to also record which files an agent *read*. |
| `CONCORD_METRICS_ADDR` | daemon | unset | Address for Prometheus `/metrics` (e.g. `:9464`). Empty turns metrics off. |
| `CONCORD_NATS_URL` | daemon, event-web | unset | NATS JetStream URL for the event feed. Empty turns events off in the daemon; `event-web` requires it. |
| `CONCORD_EVENTWEB_ADDR` | event-web | `:8081` | Listen address of the event feed. |
| `CONCORD_EVENTWEB_BUFFER` | event-web | `200` | How many recent events a newly opened page shows. |

`concord-operator` takes command-line flags instead (`concord-operator --help`).

## What it guarantees

> **No edit-tool call proceeds when the target file's current content hash
> differs from the hash the acting holder recorded at its last read of it.**
> Out-of-band writes — shell commands and the human's editor — are reconciled
> best-effort so a subsequent edit-tool call sees the true current hash; a write
> that no concord hook ever observes is outside the guarantee.

A *holder* is an agent that has read the file. The limits:

- **If concord is down, edits go through.** When the daemon is unreachable or takes
  longer than two seconds, its store fails, the file cannot be read, or the team token is
  rejected, concord lets the edit proceed and shows an `UNPROTECTED` warning in the
  session. A broken helper should not stop your work (ADR-0011).
- **Two edits at the same instant can both pass.** There is a short gap between the check
  and the write. concord makes it small but does not close it.
- **Only edit tools are checked.** An agent can still overwrite a file with a shell command.
- **Shell changes outside a Git repository are not tracked.**

Out of scope by design: reserving files, blocking because two agents have similar goals,
and long-term memory.

## Dashboard and event feed

Optional. This starts a complete demo in Docker, with metrics and a live list of every
decision concord makes. It needs `make`, and ports 3000, 4222, 6379, 8080, 8081, 9090 and
9464 must be free, so stop the quickstart's Dragonfly first
(`docker stop concord-dragonfly`). Grafana can take a minute to start.

```sh
make obs-up      # start
make obs-down    # stop, and delete its data
```

| Address | What you get |
|---|---|
| <http://localhost:3000> | Grafana (`admin` / `admin`): blocked and allowed edits, overlaps, response times |
| <http://localhost:8081> | Live event feed, filterable by agent, event type or path |
| <http://localhost:9090> | Prometheus |

This stack has its own daemon, on port 8080. To watch your real sessions, start Claude
Code with `CONCORD_ADDR=127.0.0.1:8080`. Metrics and events never slow down or block an
edit. Details: [docs/specs/observability.md](docs/specs/observability.md).

## Kubernetes

Optional, for giving a team a shared concord. There is a Helm chart for one team, and an
operator that creates a separate unit for each team. See
**[docs/kubernetes.md](docs/kubernetes.md)**.

The container images are first published with v0.2.0. Until that release exists, build
them yourself as that page shows.

## Development

You need Go, Docker and `make` (on Windows, use Git Bash). The tests start a real
Dragonfly in Docker.

```sh
make setup    # once: install the code generators
make gate     # generate, format check, vet, build and test; run before every commit
```

| Folder | Contents |
|---|---|
| `cmd/` | The programs: `concord`, `concord-hook`, `event-web`, `concord-operator` |
| `internal/` | The logic: `coordination` (both layers), `store` (Dragonfly), `hook` (Claude Code input) and others |
| `proto/`, `gen/` | The API definition, and the Go code generated from it |
| `api/`, `deploy/` | The Kubernetes resource type, Docker files, Helm charts and the dashboard stack |
| `test/` | End-to-end tests against the real service |

Slower checks that are not part of CI: `make obs-smoke` (dashboard stack),
`make chart-test` and `make operator-test` (both on a temporary Kubernetes cluster).

**Dependencies.** Dependabot opens update pull requests every week, and CI fails when the
code can reach a known vulnerability. The Go version is set in both `go.mod` and
`deploy/docker/Dockerfile`; change them together.

**Releases.** `git tag v0.2.0 && git push origin v0.2.0` publishes binaries for Linux, macOS
and Windows, and the container images. Nothing is published unless CI passes on that commit
and the tag matches the `appVersion` of both charts.

## Project docs

| Read | For |
|---|---|
| [CONTEXT.md](CONTEXT.md) | What the terms mean (*actor*, *holder*, *footprint*...) |
| [SPEC.md](SPEC.md) | The full specification |
| [docs/adr/](docs/adr/) | The main design decisions and their reasons |
| [DECISIONS.md](DECISIONS.md) | The running log of smaller decisions |
| [docs/testing/manual-live-tests.md](docs/testing/manual-live-tests.md) | Tests against real Claude Code sessions, with results |
| [docs/budgets.md](docs/budgets.md) | Measured performance budgets |
| [docs/PLATFORM-ROADMAP.md](docs/PLATFORM-ROADMAP.md) | What was built for Kubernetes, and what is not planned |

**Why Dragonfly?** It is chosen for **access shape, not scale**. The state is short-lived,
written often, and needs atomic set appends and fast expiry. It is also tiny: about 12KB
with six agents at once.

## License

[MIT](LICENSE)
