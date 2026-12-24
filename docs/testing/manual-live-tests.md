# Manual live tests — concord against real agents

These are hands-on tests to run in a **separate Claude Code session** with real subagents,
to see concord behave (and fail) under genuine agent traffic. The automated harness
(`go test -tags stress ./test/`) covers the store-level races; this file covers what only
real agents exercise. Findings A, B, D and H in `stress-findings.md` are fixed, so the tests
that found them now check that they stay fixed.

## 0. Setup (once)

```sh
# Dragonfly + daemon
docker run -d -p 6379:6379 docker.dragonflydb.io/dragonflydb/dragonfly:latest
go build -o bin/concord ./cmd/concord && go build -o bin/concord-hook ./cmd/concord-hook
CONCORD_DRAGONFLY_ADDR=127.0.0.1:6379 ./bin/concord      # leave running in a terminal
```

Put `bin/` on `PATH` (so `concord-hook` resolves) and merge
`docs/hooks/settings.sample.json` into the Claude Code settings of a **scratch repo** you
don't mind editing. Open that repo in a new Claude Code session for the tests below.

### Observability (keep these open)

- **Daemon log** — the terminal running `./bin/concord`.
- **Live keys:** `docker exec <container> redis-cli --scan` and
  `... redis-cli monitor` to watch every command as agents work.
- **Query the registry any time:**
  ```sh
  curl -sS -H 'Content-Type: application/json' \
    -d '{"intent_text":"x","paths":["src/auth/login.go"]}' \
    http://127.0.0.1:8973/concord.v1.CoordinationService/QueryIntent | jq
  ```

## 1. Stale-edit block (correctness, single agent)

1. Ask the agent to **Read** `foo.go`.
2. In a terminal, change `foo.go` yourself (`echo x >> foo.go`).
3. Ask the agent to **Edit** `foo.go`.

**Expect:** the edit is blocked (exit 2) with "changed since you last read it; re-read and
retry"; the agent re-reads and proceeds. On Windows and macOS, repeat with the agent reading
and editing under different casing. The message must stay the same: "no recorded read" would
mean one file has two keys again (finding **D**, fixed).

## 2. Concurrent subagents on the same file (the core scenario)

Ask the orchestrator to spawn **two subagents in parallel**, both told to edit the *same*
function in the *same* file (e.g. "add a doc comment to `Handler.Serve`").

**Expect:** whichever writes second is blocked on a stale hash and re-reads. **Watch for:**
the check-to-write **TOCTOU** window — if both `CheckEdit`s pass before either writes, the
second write can still land on top. Run it several times; concord narrows this race but does
not close it. Note how often (if ever) you see a silent overwrite.

## 3. Pre-delegation dedup (advisory)

1. Spawn subagent A with a delegation prompt naming files: "refactor `src/auth/login.go`".
2. Before spawning B, have the orchestrator call `QueryIntent` (curl above) with the paths it
   is about to give B.

**Expect:** the query reports A with `pathOverlap: true`, and A's `intentText` is its delegation
prompt. Repeat with an **absolute** path in A's prompt: the hook client makes it repo-relative,
so the overlap is still reported (finding **B**, fixed). The query itself must use
repo-relative paths, in lower case on Windows and macOS; the daemon does not convert them, so
an absolute query path misses (see `docs/hooks/orchestrator-query.md`).

**Wiring note:** this requires the `PreToolUse` `Agent` hook, which keeps the prompt for
`SubagentStart` (ADR-0005). Without it no predicted footprint is registered.

## 4. Predicted-vs-actual divergence

Give a subagent a prompt scoped to `src/auth/**`, then have it actually edit
`src/db/schema.go`. Query the registry.

**Expect:** `divergentPaths` lists `src/db/schema.go`, and does not list a file the subagent
edited directly in `src/auth/`. Overlap means the same file or the same directory, so a file
deeper down, such as `src/auth/oauth/token.go`, does count as divergent.

## 5. Shell reconcile (Bash hole)

In a **git** scratch repo: have the agent Read `x.go`, then run `gofmt -w x.go` via **Bash**,
then Edit `x.go`.

**Expect:** the edit is allowed — the `PreToolUse` Bash snapshot + `PostToolUse` content-delta
sweep reconciled the agent's own shell write. Now repeat in a **non-git** directory: the sweep
finds nothing, so the agent is falsely blocked and must re-read (accepted efficiency gap).

**Wiring note:** this requires the `PreToolUse` `Bash|PowerShell` snapshot hook to be wired
(see `settings.sample.json`, ADR-0008). Without it the sweep finds no snapshot and reconciles
nothing — the agent's own shell write then causes a false block (safe, but less convenient).

## 5b. Foreign edit + agent shell command must NOT clobber (US3, ADR-0008)

In a **git** scratch repo: have the agent Read `foo.go`. Then **you** edit `foo.go` in your own
editor (leave it uncommitted). Then have the agent run any unrelated **Bash** command (e.g.
`echo hi`) that writes a *different* file. Then ask the agent to Edit `foo.go`.

**Expect:** the edit of `foo.go` is **blocked** (exit 2, "changed since you last read it") — the
content-delta sweep saw `foo.go`'s hash unchanged by the command and did not reconcile it, so
your uncommitted change is protected. Before ADR-0008 the whole-tree sweep reconciled `foo.go`
and the edit was wrongly allowed. Confirm the agent's edit of the file *its own* command wrote
is still allowed.

Repeat with a command that **rewrites `foo.go` itself** (`gofmt -w foo.go`) after your edit. The
agent was stale before the command, so its edit of `foo.go` must still be **blocked**.

## 6. Fail-open (availability)

Stop the daemon (Ctrl+C). Ask the agent to edit a file.

**Expect:** the edit proceeds (exit 0) and the session shows the warning "concord: version check
unavailable, edit UNPROTECTED: ..." — concord never bricks editing. Restart the daemon and
confirm protection resumes. A daemon that accepts the connection but never answers must give
the same result after about two seconds.

## 7. Long-step TTL (finding G)

Set a short window: restart the daemon with `CONCORD_INTENT_TTL=15s`. Have a subagent
register intent, then sit idle > 15s (or run one long tool call), then query.

**Expect:** the record is gone — an active-but-slow agent stops deduplicating. Decide whether
to raise the default or refresh the record on every tool call.

## 8. Footprint under load (finding A, fixed)

Have one subagent touch many files quickly (e.g. "add a trailing newline to every file under
`pkg/`"). Query its footprint.

**Expect:** every file touched is in the footprint. Appends are atomic, so none are lost. The
automated harness checks the same thing (`go test -tags stress ./test/ -v -run TestStress/A`).

---

## How to test "accurately" against live agents — method

1. **One scratch repo, real subagents.** Use the Agent tool to spawn 2–4 subagents with
   overlapping file scopes; that is the only way to exercise concurrency, TOCTOU, and dedup.
2. **Three observers, always on:** daemon log (decisions), `redis-cli monitor` (every store
   op), `QueryIntent` via curl (registry state). A finding you can't see in one of these
   isn't confirmed.
3. **Vary the axis you're probing:** same file vs same dir vs different dir; relative vs
   absolute paths; matching vs mismatched casing; fast vs slow steps; daemon up vs down.
4. **Repeat racy tests** (2 and the TOCTOU note) 10+ times — races are probabilistic.
5. **Record outcomes against `stress-findings.md`** so a fix can be checked against the same
   scenario.

## Results

### 2026-12-24 — Claude Code 2.1.358, Haiku, Windows 11

Each row is a real multi-turn `claude -p` session in its own scratch git repo, using the hooks
from `settings.sample.json`, a real daemon and Dragonfly. The human edit was made between two
turns. "Before" is `main` at `f564157`; "after" is that commit with the fixes for #21 to #37.
One run per cell, except that most "after" rows also passed on an earlier build.

| Scenario | Before | After |
|---|---|---|
| Human edits a file the agent read; agent edits it (§1) | blocked, re-read, succeeded | same |
| Same, but the agent first runs `gofmt -w` on the file (#21) | **edit allowed** | blocked as stale |
| Same, but the agent uses `Write` instead of `Edit` | refused by Claude Code itself, before the hook | same |
| Agent rewrites a file with a command that exits non-zero, then edits it (#22) | **blocked on its own change** | allowed |
| Subagent is given a prompt that names its file (#23, §3) | **no intent text; own file divergent** | intent and predicted path registered |
| Two parallel subagents of different types (#23) | not run | each has its own intent |
| Daemon stopped (#24, §6) | edit proceeds, **warning only in stderr** | edit proceeds, warning shown in the session |
| Daemon accepts the connection but never answers (#25) | not run live | edit proceeds after about 2s, with the warning |

Not covered by this run: two agents editing one file at the same moment (§2, the check-to-write
window), the TTL and load scenarios (§7, §8), macOS and Linux, and hosted mode.
