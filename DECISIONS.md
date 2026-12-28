# Decisions

Running log of implementation decisions. Small, reversible choices live here; hard-to-reverse architectural ones get an ADR under `docs/adr/` and are linked from here. Append-only, newest at the bottom.

Format per entry:

```
## YYYY-MM-DD — <decision>
**Decision:** what was chosen.
**Why:** the reason.
**Alternatives:** what was rejected and why.
**Links:** ADRs, tickets, spec sections.
```

---

## 2026-09-06 — RPC transport is Connect-Go over protobuf
**Decision:** One `.proto` service contract, generated with buf into `gen/`, shared by the daemon, the `concord-hook` client, and the tests.
**Why:** A single typed contract is the one test seam; Connect handlers test as plain HTTP; the compiled hook client imports the generated client. Matches the "RPC for better experience" goal.
**Alternatives:** A hand-written Go interface + JSON/HTTP (no codegen, faster start) and `net/rpc`/gob (stdlib, but opaque wire) — rejected for weaker typing/DX at the shared contract.
**Links:** ADR-0007; TICKETS T01.

## 2026-09-06 — Tests run against real Dragonfly via testcontainers
**Decision:** Every test boots an ephemeral real Dragonfly container; no in-memory fake.
**Why:** User chose fidelity over inner-loop speed — the store's real behaviour (TTL, SINTER) is exercised directly.
**Alternatives:** miniredis (pure-Go, no Docker, fast) — rejected; it would test a fake, not Dragonfly.
**Consequence:** The Docker daemon must be running for any test to pass. The harness prints a clear "start Docker" message when it is not.
**Links:** SPEC "Testing Decisions"; TICKETS T01.

## 2026-09-06 — "Verification pass" is a runtime term only; the dev gate is the "green gate"
**Decision:** Reserve "verification pass" for the concord runtime concept (the orchestrator runs the target repo's compiler+tests on merged work). Call our own pre-commit dev gate the "green gate": buf-generate-clean, gofmt/vet/lint clean, build, `go test ./...`, plus the ticket's acceptance tests.
**Why:** The two senses collided and the glossary must stay precise (domain-modeling).
**Alternatives:** Reusing "verification pass" for both — rejected as ambiguous.
**Links:** CONTEXT.md (Verification pass); SPEC "Testing Decisions".

## 2026-09-06 — Content hashing is SHA-256, hex-encoded, over raw file bytes
**Decision:** A single shared helper in `internal/hashing` computes the read-hash and the pre-edit re-hash identically.
**Why:** The version check is only correct if both sides hash the exact same way; one function removes drift.
**Alternatives:** xxhash/BLAKE3 (faster) — rejected as premature; hashing is not on the measured hot path (spawn dominates).
**Links:** ADR-0002; TICKETS T03.

## 2026-09-06 — Actor id is `agent_id ?? session_id`
**Decision:** The hook client resolves the actor id from the hook payload: `agent_id` for a subagent, else `session_id` for a top-level session.
**Why:** `agent_id` is the confirmed unique per-subagent identifier; top-level sessions have only `session_id`. Human editors and shell processes have neither and record nothing.
**Links:** ADR-0005; CONTEXT.md (Actor id); TICKETS T09.

## 2026-09-06 — T01: daemon listens on loopback `127.0.0.1:8973` by default
**Decision:** `CONCORD_ADDR` defaults to `127.0.0.1:8973`; the daemon binds loopback only.
**Why:** concord is one daemon per machine, never networked (ADR-0007); loopback avoids exposing it and sidesteps firewall prompts.
**Alternatives:** `0.0.0.0` (rejected — needless exposure); a Unix socket (rejected — cross-platform friction on Windows).
**Links:** TICKETS T01; ADR-0007.

## 2026-09-06 — T01: Connect served over HTTP/1.1, no h2c
**Decision:** The daemon serves the Connect handler on a plain `net/http` server; no h2c/HTTP-2 wiring.
**Why:** Connect unary RPC works over HTTP/1.1, which is enough for a localhost daemon + a thin unary client. Avoids an extra dependency (`golang.org/x/net/http2/h2c`).
**Alternatives:** h2c to also accept gRPC clients — deferred; no gRPC client is planned.
**Links:** TICKETS T01; ADR-0007.

## 2026-09-06 — T01: tests get Dragonfly from testcontainers, image pinned by tag
**Decision:** The `test.StartDragonfly` harness boots `docker.dragonflydb.io/dragonflydb/dragonfly:latest` via testcontainers-go; CI relies on the same harness (the ubuntu runner's Docker), not a `services:` container.
**Why:** One code path produces Dragonfly for both local and CI runs; no divergence between "what tests spin up" and "what CI provides."
**Alternatives:** A GitHub Actions `services:` Dragonfly (rejected — would bypass the harness and drift from local behaviour). Digest-pinning the image is deferred; `:latest` is acceptable pre-1.0.
**Links:** TICKETS T01; DECISIONS "tests run against real Dragonfly".

## 2026-09-06 — T01: repo normalizes line endings to LF via `.gitattributes`
**Decision:** `* text=auto eol=lf` plus explicit `*.go/*.proto/*.md eol=lf`.
**Why:** Generated code is committed; the CI gate runs `buf generate` then `git diff --exit-code`. Without normalization, a Windows CRLF checkout would diff against Linux LF codegen and fail the gate spuriously.
**Links:** TICKETS T01; the green gate.

## 2026-09-06 — T02 spike: do not build correctness on `FileChanged`
**Decision:** Reject `FileChanged` as the Bash-hole mechanism. Reconcile out-of-band writes two ways instead: (a) `CheckEdit` compares against the file's live on-disk hash, and (b) a synchronous `PostToolUse` `Bash|PowerShell` hook runs `git status --porcelain` and calls `ReconcileFileChange` for the writing actor.
**Why:** `FileChanged` fires on Bash/external writes (good) but is filename-scoped (not "any file"), its input schema for the changed path is unconfirmed, and — decisively — its timing is unstated and async hooks exist, so it can race the next `CheckEdit`. An unbounded race is disqualifying for a correctness layer. The git-status sweep is synchronous (PostToolUse completes before the next tool call) and needs no watch list.
**Alternatives:** `FileChanged`-driven reconciliation (rejected: async race, filename scope); parsing shell commands for paths (rejected in SPEC: fragile).
**Residual (accepted):** non-git dirs get no sweep → an actor's own shell writes there may cause a false block (efficiency, not correctness). Anything neither hook sees stays outside the guarantee, as SPEC states.
**Links:** docs/spikes/filechanged.md; TICKETS T05/T09; SPEC "The guarantee".

## 2026-09-06 — T03 design: `CheckEdit` compares against the live on-disk hash
**Decision:** The `concord-hook` client computes the target file's current SHA-256 from disk immediately before calling `CheckEdit(actor_id, path, current_hash)`; the daemon only compares `current_hash` to the actor's stored read-hash. The daemon never reads files.
**Why:** Live-hashing makes every out-of-band write visible to all *other* holders for free (their stored read-hash won't match live disk), so no separate "canonical hash" store or reconciliation is needed for the victim case. Keeping file I/O in the client keeps the daemon a pure state comparator and testable purely through the RPC seam.
**Consequence:** `ReconcileFileChange(actor_id, path, new_hash)` exists only to advance the *writing* actor's own read-hash after its out-of-band write (case b above), preventing a false self-block.
**Links:** TICKETS T03/T05; ADR-0002; docs/spikes/filechanged.md.

## 2026-09-06 — T03: CheckEdit rules for the "no recorded read" case
**Decision:** When an actor has no recorded read of a path, `CheckEdit` allows the edit if `current_hash` is empty (the file does not exist → new-file creation) and blocks it otherwise (an existing file the actor never read has no freshness basis). Found read-hash: allow on exact match, block on mismatch.
**Why:** Blocking every unrecorded edit would break legitimate file creation via the Write tool; allowing every unrecorded edit would let an actor clobber an existing file it never read. Splitting on `current_hash == ""` distinguishes the two using only what the client already sends — no file I/O in the daemon.
**Alternatives:** Always block on no-read (rejected — breaks creation); always allow on no-read (rejected — misses the never-read-existing-file case); pass an explicit `file_exists` flag (deferred — empty hash already encodes it).
**Links:** TICKETS T03; DECISIONS "CheckEdit compares against the live on-disk hash".

## 2026-09-06 — T03: read-hash key layout and no expiry
**Decision:** Read-hashes live at `readhash:{actor_id}\x1f{path}` (unit-separator between the two fields) with no TTL. The store is exposed as a narrow `ReadHashStore` interface; `RedisStore` is the go-redis implementation.
**Why:** The unit separator makes actor/path keys collision-proof regardless of contents. No TTL matches ADR-0002 (the version check holds nothing on a timer); a leftover read-hash for a dead actor is harmless. A narrow interface keeps the service depending on behaviour, not on go-redis, and keeps tests at the RPC seam.
**Links:** TICKETS T03; ADR-0002.

## 2026-09-06 — T05: ReconcileFileChange is a distinct RPC, actor-scoped
**Decision:** `ReconcileFileChange(actor_id, path, new_hash)` is its own RPC even though it currently just advances the calling actor's read-hash (same store write as `RecordRead`). It touches only that actor's record.
**Why:** Its meaning and driver differ from a tool Read — it is fired by the `PostToolUse` git-status sweep after a shell write (T09), not by a Read tool. Keeping it separate keeps the contract self-documenting and leaves room for reconcile-only behaviour later (e.g. only-if-record-exists) without overloading RecordRead.
**Alternatives:** Merge into RecordRead (rejected — conflates two callers/meanings).
**Links:** TICKETS T05/T09; docs/spikes/filechanged.md.

## 2026-09-06 — T06: path overlap = same file or same directory
**Decision:** A path expands to tokens `{normalized full path, parent dir}`; two footprints overlap when their token sets intersect. A bare top-level file contributes only its full path (the "." dir is dropped), so unrelated root files don't collide.
**Why:** Exact-file-only overlap misses agents working different files in the same directory — the common "are we in the same area?" case. Full segment tokenization is the opposite failure: everything under `src/` would collide. `{file, parent-dir}` is the useful middle. Over-reporting is safe anyway — the layer never denies.
**Alternatives:** Exact full-path match only (too tight); per-segment tokens (too loose — top dirs collide); Redis SINTER with a reverse index (deferred — keyspace is ~6 actors, a Go scan is trivial).
**Links:** TICKETS T06; ADR-0006; internal/coordination/overlap.go.

## 2026-09-06 — T06: QueryIntent returns all active intents as candidates
**Decision:** `QueryIntent` returns every active intent record, each with a `path_overlap` flag; it does not filter to overlapping ones, and it ignores the caller's `intent_text` server-side.
**Why:** Semantic overlap is the caller's (the model's) judgement (ADR-0006), so the server must hand back candidate `intent_text`s even when paths don't overlap. The literal `path_overlap` flag is the only matching the server does. The tiny keyspace makes returning all records cheap.
**Consequence:** If the keyspace ever grows large, add server-side candidate filtering; not needed at measured scale.
**Links:** TICKETS T06; ADR-0006; docs/budgets.md.

## 2026-09-06 — T06: intent records stored as JSON + an `intents` set
**Decision:** Each record is a JSON blob at `intent:{actor_id}`; an `intents` Redis set enumerates active actors. `RedisStore` implements both `ReadHashStore` and `IntentStore`.
**Why:** A JSON blob keeps the whole footprint (predicted + actual) in one value, simple to read and rewrite; the set gives O(1) enumeration without SCAN. One store type over one Dragonfly connection keeps wiring trivial while the service still depends on two segregated interfaces.
**Links:** TICKETS T06/T07.

## 2026-09-06 — T07: intent TTL is a store-level policy, refreshed on every write
**Decision:** `NewRedisStore(addr, intentTTL)` holds the silence window; every `PutPredicted` and `AppendActual` writes the record with `SET ... EX=intentTTL`, so any touch refreshes expiry atomically. Read-hashes remain TTL-less. Default 600s, overridable via `CONCORD_INTENT_TTL` (a Go duration string).
**Why:** Refresh-on-touch, expire-on-silence is the agreed lifetime (measured p99.9 active gap = 567s → 600s window). Setting the TTL on the value write makes refresh a side effect of the write with no extra round trip. Tests inject sub-second TTLs to exercise expiry quickly.
**Alternatives:** A separate reaper/sweeper (rejected — the version-check philosophy is to hold nothing that needs reaping; Redis expiry does it); per-call TTL parameters (rejected — TTL is a store policy, not a per-call concern).
**Links:** TICKETS T07; docs/budgets.md; ADR-0002.

## 2026-09-06 — T07: AppendActual dedups and self-creates; the actor set may hold dead ids
**Decision:** `AppendActual` appends a path only if absent, and creates a bare record if the actor has none yet; either way it refreshes TTL. When a record key expires, its id can linger in the `intents` set — `ListIntents` skips ids whose key is gone (MGet miss).
**Why:** Dedup keeps a repeatedly-touched file from bloating the footprint. Self-creation tolerates AppendActual arriving before RegisterPredicted. Leaving dead ids in the set is harmless (they're filtered on read) and avoids needing expiry notifications; the set is tiny.
**Consequence:** If the set ever grows unbounded across long uptimes, prune it opportunistically during ListIntents. Not needed at measured scale.
**Links:** TICKETS T07; docs/budgets.md.

## 2026-09-06 — T08: divergence is per-path, surfaced on every QueryIntent match
**Decision:** Each `IntentMatch` carries `divergent_paths`: the actor's actual paths that share no token with any predicted path (same overlap rule). It is computed on every query, not stored. With no predicted scope, all actual paths are divergent.
**Why:** Divergence is the primary coupling signal (SPEC §2); surfacing the specific paths tells the caller *what* left scope, not just that something did. Computing it at query time keeps records simple and always-consistent with the current footprint.
**Alternatives:** A single `diverged` bool (rejected — loses which paths); precomputing/storing divergence (rejected — must recompute on every predicted/actual change anyway).
**Links:** TICKETS T08; ADR-0006; internal/coordination/overlap.go.

## 2026-09-06 — T09a: client logic lives in pure packages, tested off the seam
**Decision:** The hook client's real logic — file hashing (`internal/hashing`), hook-JSON parsing, actor-id resolution, tool classification, and `git status --porcelain` parsing (`internal/hook`) — lives in pure packages with plain unit tests. `cmd/concord-hook` (T09b) stays thin glue over them plus the generated Connect client.
**Why:** The RPC seam is for the service; the hook client also carries non-trivial logic that would otherwise be untested "glue." Isolating it as pure functions makes it testable without a daemon or Docker, keeping the CLI itself dumb enough to not need its own tests.
**Detail:** git-status rename lines (`R old -> new`) resolve to the new path.
**Links:** TICKETS T09; ADR-0005 (actor id).

## 2026-09-06 — T09b: correctness hooks fail open when the daemon is unreachable
**Decision:** `concord-hook pre-tool-use` exits 0 (allowing the edit) with a stderr warning if it cannot reach the daemon or errors internally; it exits 2 only on an actual stale-edit verdict. Advisory subcommands always exit 0.
**Why:** concord is an assist, not a gatekeeper. A crashed daemon or a hashing error must not brick the user's ability to edit. The guarantee is already scoped to "when concord observes"; unavailability is one of the cases it does not cover.
**Alternatives:** Fail closed (rejected — a down daemon would halt all edits).
**Links:** TICKETS T09; SPEC "The guarantee"; cmd/concord-hook.

## 2026-09-06 — T09b: the hook client normalizes all paths to absolute (bug caught in live test)
**Decision:** `concord-hook` resolves every path to an absolute, cleaned, forward-slash form before sending it to the daemon — for edit-tool `file_path` and for the repo-relative paths from `git status --porcelain`.
**Why:** A live end-to-end test showed edit tools pass absolute paths while the git-status sweep yields repo-relative ones; without normalization the two produced different keys and reconcile silently missed. `filepath.Abs` (resolved against the hook's working directory = repo root) makes the keys agree.
**Links:** TICKETS T05/T09; cmd/concord-hook normalize().

## 2026-09-06 — T09b: predicted-path extraction is best-effort and prompt-shaped
**Decision:** `ExtractPredictedPaths` pulls slash-containing tokens from the delegation prompt. It targets repo-relative paths (`src/auth/login.go`); a Windows drive-letter absolute path (`C:/...`) is mangled because `:` is not a path char. Left as-is.
**Why:** The predicted footprint is advisory — a missed or malformed predicted path only weakens dedup, never correctness — and real delegation prompts use repo-relative paths. Handling drive letters isn't worth the regex complexity.
**Links:** TICKETS T09; internal/hook.ExtractPredictedPaths.

## 2026-09-06 — T10: serving is a testable run(ctx, listener, cfg); signals only in main
**Decision:** The daemon's serve-and-shutdown lifecycle lives in `run(ctx, ln, cfg)`, which serves on a caller-supplied listener until the context is cancelled, then calls `srv.Shutdown` and closes the store. `main` builds the config, opens the listener, and derives ctx from `signal.NotifyContext(os.Interrupt, SIGTERM)`.
**Why:** A test cancels the context and asserts `run` returns, deterministically verifying graceful shutdown with no OS-signal delivery — which is unreliable on Windows (Git Bash `kill -TERM` hard-terminates rather than delivering a catchable signal). Passing the listener in lets the test bind `127.0.0.1:0` and learn the port.
**Alternatives:** Testing via real signals (rejected — flaky/undeliverable on Windows); no shutdown test (rejected — the one ops behaviour worth proving).
**Links:** TICKETS T10; cmd/concord.

## 2026-09-06 — Review fix: NotebookEdit targets notebook_path, not file_path
**Decision:** Added `ToolInput.NotebookPath` and `Input.EditPath()` (file_path, falling back to notebook_path); the hook client uses `EditPath()` for the version check and footprint on all edit tools.
**Why:** Code review found NotebookEdit — listed as a covered edit tool (SPEC L99, `IsEditTool`) — carried an empty `file_path`, so `preToolUse` exited 0 without checking. NotebookEdit edits were silently unprotected: a real Layer-1 correctness hole.
**Links:** code review (Spec finding 2); internal/hook.EditPath; cmd/concord-hook.

## 2026-09-06 — T11: exploration read-footprint opts in via CONCORD_RECORD_READS
**Decision:** When `CONCORD_RECORD_READS` is truthy in the hook's environment, `post-tool-use` on a `Read` also calls `AppendActual`, adding reads to the actual footprint. Off by default.
**Why:** SPEC user story 16 / CONTEXT ("reads only in exploration mode") require read footprint for exploration dedup, but only for opted-in agents. The code review found this slipped (no ticket). An env var is the available opt-in surface: Claude Code hook config is global, so there is no per-actor hook flag — an orchestrator sets `CONCORD_RECORD_READS` in the environment of an exploration run. Verified live: a Read with the flag set appears in QueryIntent; without it, it does not.
**Alternatives:** A per-actor server-side mode (rejected — the actor's mode isn't known at read time without extra registration); always recording reads (rejected — the measured hot path is fine but it needlessly bloats footprint for the common refactor case).
**Links:** TICKETS T11; SPEC user story 16; internal/hook.RecordReads; cmd/concord-hook.

## 2026-09-07 — Bug A fix: actual footprint is a Redis set, so appends are atomic
**Decision:** Actual paths now live in a per-actor Redis **set** (`intent:{actor}:actual`, `SADD`), separate from the predicted JSON doc (`intent:{actor}`). `ListIntents` reads both (GET + SMEMBERS in one pipeline) and combines them; the intent TTL is refreshed on both keys on every write.
**Why (diagnosis):** the old `AppendActual` did GET-json → append-in-Go → SET-json; concurrent touches on one actor raced (last-writer-wins). The stress harness reproduced it deterministically — 100 concurrent appends kept **3 of 100** paths. `SADD` is atomic and set-valued, so concurrent appends neither race nor duplicate. Confirmed: the regression test (`TestAppendActualIsAtomicUnderConcurrency`, 50/50) and the stress probe (100/100) both pass.
**Consequence:** the stored JSON doc no longer carries actual paths. A subagent's own calls are serial, but subagents under one session interleave — the real contended case.
**Links:** docs/testing/stress-findings.md (A); internal/store/store.go; TICKETS T07.

## 2026-09-07 — Bugs B & D fix: the hook client canonicalizes every path
**Decision:** `concord-hook` maps every path to one daemon key via `canonical()`: **repo-relative** (`hook.RepoRelative`, using `git rev-parse --show-toplevel`) and **case-folded** on Windows/macOS (`hook.FoldCase`). The real filesystem path is still used for hashing; only the *key* is canonicalized. Orchestrators must query with repo-relative paths too (documented in `docs/hooks/orchestrator-query.md`).
**Why (diagnosis):**
- **B:** predicted paths come from the delegation prompt (repo-relative) while actual/query paths came from hooks (absolute via `filepath.Abs`), so they shared no tokens — pre-delegation dedup never fired and everything looked divergent. Unifying on repo-relative aligns them. Verified live: predicted + actual both `src/auth/login.go`, `overlap=true`, `divergent=none`.
- **D:** path keys were case-sensitive, so on a case-insensitive filesystem `Foo.txt` and `foo.txt` became two keys (false blocks, missed overlap). Folding case on those platforms collapses them to one key.
**Fix seam:** the bugs are client-side (the service is correct given consistent input), so the regressions are pure unit tests (`TestRepoRelative`, `TestFoldCase`) plus the stress probes B/D, updated to apply the same canonicalization and now reporting OK. `git status --porcelain` is now run with `-C <root>` so its paths are root-relative and reconcile keys match.
**Consequence:** in a non-git directory `repoRoot()` is "" and paths stay absolute — the same accepted gap as the shell-reconcile sweep.
**Links:** docs/testing/stress-findings.md (B, D); internal/hook.RepoRelative/FoldCase; cmd/concord-hook.canonical.

## 2026-09-07 — Review fix (US3 hole): shell reconcile attributes writes by content delta
**Decision:** The `PostToolUse` `Bash|PowerShell` sweep no longer reconciles every dirty file. A new `PreToolUse` `Bash|PowerShell` hook snapshots the hashes of the currently-dirty files to a per-actor temp file (`os.TempDir()/hook.SnapshotName(actor)`); the post sweep re-hashes the dirty tree and reconciles only the paths whose hash appeared or changed since the snapshot (`hook.ReconcileTargets`). With no snapshot it reconciles nothing.
**Why (diagnosis):** the review found `git status --porcelain` reports the whole dirty tree, not what the just-run command wrote, so the sweep could not distinguish an actor's own shell write from a file a **human's editor** dirtied out of band. It reconciled both, advancing the actor's read-hash onto a change it never made — so the actor's next edit of that file flipped from BLOCK to ALLOW and clobbered the human's uncommitted work. This defeated User Story 3 whenever any shell command ran between the human's edit and the agent's edit — the exact case the T02 spike wrongly called "covered, not a gap." Reproduced by stress probe H (BLOCK→ALLOW), and the content-delta snapshot fixes it (probe H now OK).
**Fix seam:** attribution is a pure function (`hook.ReconcileTargets`), unit-tested (`TestReconcileTargets`), plus `hook.SnapshotName` (`TestSnapshotName`); only the git call and temp-file I/O sit in the thin client. Verified end-to-end with the real binaries + a git scratch repo + a live daemon: after a human out-of-band edit and an unrelated agent shell command, the agent's edit of the human-dirtied file is **blocked (exit 2)**, while its edit of the file its own command wrote is **allowed (exit 0)** — T05 preserved.
**Alternatives:** a read-hash guard (reconcile only files the actor never read) — rejected: it reintroduces a false self-block for shell rewrites of previously-read files (weakens T05); scoping the guarantee to accept the hole — rejected by the user in favour of the proper fix.
**Consequence:** the thin client is now stateful across a command's two hook spawns (one temp file per actor). Residual gap shrinks to a human editing *during* the command's execution window. Two `git status` runs + hashing the dirty set per shell call — negligible vs. spawn (budgets).
**Links:** ADR-0008; code review (Spec finding); docs/testing/stress-findings.md (H); internal/hook.ReconcileTargets/SnapshotName; cmd/concord-hook.reconcileShellWrites/snapshotDirtyState.

## 2026-09-07 — Review fix (intents-set leak): ListIntents self-heals the active-id set
**Decision:** `ListIntents` now `SREM`s from the `intents` active-id set every id whose predicted and actual keys have both expired (the branch that previously only `continue`d). Cleanup happens opportunistically on the read path.
**Why (diagnosis):** the review found the `intents` set is never trimmed and has no TTL of its own, while `PutPredicted`/`AppendActual` only ever `SADD` to it. Records expire (Redis TTL) but their ids linger in the set forever, so on a long-lived daemon the set grows without bound and every `QueryIntent` pipelines a `GET`+`SMEMBERS` per dead id — O(all actors ever seen). No correctness impact (dead ids are already skipped), purely memory + latency.
**Fix seam (exception, agreed with user):** the fix has **no observable effect at the RPC seam** — `QueryIntent` already returns correct results for expired actors, so the only regressable signal is the internal set membership, which the "never test key layout" rule normally forbids. By agreement this one fix gets a white-box store test (`internal/store/store_test.go`, `TestListIntentsEvictsExpiredIDFromActiveSet`) asserting the id leaves the set after expiry; it is marked as the deliberate exception it is. Red before the fix (id lingered), green after.
**Consequence:** a touch racing the eviction simply re-adds the id (every write `SADD`s), so the self-heal is safe under the advisory layer's "a stale intent record is permitted" invariant. Consistent with the no-reaper philosophy (ADR-0002): Redis expiry clears the records, the read path clears the index.
**Links:** ADR-0002; code review (bug 2); internal/store/store.go ListIntents.

## 2026-09-07 — Review fix (bug 4): the git-status parser decodes C-quoted paths
**Decision:** `ParseGitStatusPorcelain` now decodes git's C-style path quoting (`unquoteGitPath`: standard escapes + `\NNN` octal), and the hook client runs `git status` with `-c core.quotepath=false`.
**Why (diagnosis):** git quotes any path with unusual bytes — a non-ASCII byte is octal-escaped (`"caf\303\251.go"`) under the default `core.quotepath`, and a space forces quoting (`"with space.go"`) regardless. The old parser stripped the surrounding quotes but left the escapes, so the reconcile key (`caf\303\251.go`) never matched what the edit tool sent (`café.go`) — a silently missed reconcile for any file with a non-ASCII or spaced name. Confirmed against real `git status` output.
**Fix seam:** `ParseGitStatusPorcelain` is a pure client helper already unit-tested; the regression is `TestParseGitStatusPorcelainUnquotes` (octal UTF-8, spaced, quoted-rename, plain), red before / green after. `quotepath=false` is belt-and-suspenders (unquoted common case + readable logs); the decoder handles whatever git still quotes.
**Links:** code review (bug 4); internal/hook.ParseGitStatusPorcelain/unquoteGitPath; cmd/concord-hook.dirtyHashes.

## 2026-09-07 — Review clarification (bug 3): the version check fails open, documented
**Decision:** No behaviour change; the guarantee wording now states plainly that the `PreToolUse` version check fails **open** — it exits 0 (allows the edit, with a stderr warning) when the daemon is unreachable or the target cannot be hashed. Documented in README ("Availability") and SPEC ("What concord permits to break").
**Why:** the review noted "mandatory, blocking" over-promised: the fail-open path (already in the client since T09, so a crashed daemon never bricks editing) means enforcement is only as available as the daemon, which the guarantee never disclosed. This is a deliberate availability-over-guarantee trade, kept; only the honesty gap is fixed. No test — it is a documentation change, and the fail-open behaviour itself is unchanged and exercised manually (manual-live-tests §6).
**Links:** code review (bug 3); README "Availability"; SPEC "What concord permits to break"; cmd/concord-hook.preToolUse.

## 2026-09-08 — Pre-merge review follow-ups on fix/code-review-findings
**Decision:** Two cheap fixes before merging the branch, from the second two-axis review:
1. **Finish bug 3:** `CLAUDE.md`'s line-1 "mandatory blocking version check" was the one place still over-promising after SPEC/README were softened. Now qualified: enforced whenever the daemon is reachable, fails open otherwise.
2. **Cover the load-bearing disk mechanism:** added `TestShellReconcileAttributesByContentDelta` (`cmd/concord-hook/main_test.go`) — an integration test that drives `snapshotDirtyState` → temp file → `reconcileShellWrites` against a real git tree + Dragonfly, asserting the human-dirtied file stays BLOCK and the command's own write is ALLOWED. Previously only the pure `ReconcileTargets` was unit-tested; the review flagged the cross-process/temp-file/actor-keying path as manual-only. It memoizes `repoRoot()` per process, so it is the sole `repoRoot` caller in that test binary (a single integration test, by design).
**Deferred (post-merge, lower risk for a single-user dev tool):** harden the snapshot temp file (per-user dir or `O_EXCL` — predictable name in a world-shared temp dir, symlink-follow) and record the per-actor-vs-per-command and stale-snapshot-if-Post-never-fires windows in ADR-0008.
**Links:** code review (second pass); cmd/concord-hook/main_test.go; CLAUDE.md; ADR-0008.

## 2026-09-12 — CI stages 1-2: caching/concurrency + lint and race jobs
**Decision:** Upgrade `.github/workflows/ci.yml` from one `gate` job to three parallel jobs — `gate` (codegen check, gofmt, vet, build, tests), `lint` (golangci-lint, config in `.golangci.yml`, pinned v1.64.8), `race` (`go test -race`) — plus concurrency-cancel, least-privilege `permissions: contents: read`, `workflow_dispatch`, and module caching.
**Why:** the `race` job is the on-point guard for this repo (bug A was a data race); `lint` catches a class of issues the gate misses. Verified locally: `golangci-lint run ./...` is clean and `go test ./...` passes. The `-race` job could NOT be verified locally — the race detector needs cgo + a C toolchain, and this Windows dev box has `CGO_ENABLED=0` and no gcc; it runs on the ubuntu runner (cgo on by default).
**Deferred (later stages):** OS matrix (Windows + Linux for the path/case logic), GoReleaser CD on tags, SHA-pinned actions, Dependabot. Branch protection (require `gate`) is a repo setting, not the workflow file.
**Links:** .github/workflows/ci.yml; .golangci.yml.

## 2026-09-12 — CI stage 3: OS matrix (ubuntu + windows)
**Decision:** `gate` becomes a `strategy.matrix` over `[ubuntu-latest, windows-latest]` (`fail-fast: false`). Linux runs the full suite (Dragonfly via testcontainers) plus the OS-independent codegen-currency and gofmt checks; Windows runs `go build`/`go vet` (portability) and tests only the Docker-free packages (`internal/hook`, `internal/hashing`, `cmd/concord`) — the path/case logic that bugs B and D lived in. A workflow-level `defaults.run.shell: bash` makes every OS use Git Bash, so the gofmt `$(...)` check and multi-command exit semantics behave identically (Windows runners default to PowerShell otherwise).
**Why:** Windows CI exists to catch the OS-sensitive path canonicalization (RepoRelative/FoldCase); those live in pure, Docker-free packages. testcontainers' Dragonfly is a Linux container and Windows runners can't run it reliably, so the integration tests stay Linux-only. Verified on a real Windows box (this dev machine): `go build ./...`, `go vet ./...`, and `go test ./internal/hook/... ./internal/hashing/... ./cmd/concord` all pass.
**Alternatives:** full suite on Windows (rejected — flaky/slow Linux-container support); Windows build-only (rejected — wouldn't exercise the OS-sensitive logic); a dedicated windows job instead of a matrix (rejected — user chose the matrix to learn it).
**Links:** .github/workflows/ci.yml; DECISIONS "CI stages 1-2".

## 2026-09-16 — CI lint fix: golangci-lint via goinstall (build-Go vs target-Go)
**Decision:** The `lint` job pins golangci-lint `v1.64.8` but sets `install-mode: goinstall` so the action compiles it with the runner's Go toolchain rather than downloading the prebuilt binary.
**Why:** the first PR run failed only on lint: "the Go language version (go1.24) used to build golangci-lint is lower than the targeted Go version (1.26.5)". golangci-lint refuses to run when `go.mod`'s `go` directive is newer than the Go it was *built* with. The prebuilt v1.64.8 binary is built with go1.24; this module targets 1.26.5. It passed locally only because the local binary was `go install`-ed with Go 1.26.5. `goinstall` reproduces that in CI. Go 1.26 is new enough that no prebuilt golangci-lint binary is built with it yet.
**Alternatives:** bump to a golangci-lint release built with go1.26 (none exists yet); move to golangci-lint v2 + action v7 + v2 config (larger change, deferred); lower the go.mod version (rejected — don't downgrade the project).
**Links:** .github/workflows/ci.yml (lint job); PR #1 first run.

## 2026-09-16 — CI stage 4 (CD): GoReleaser publishes binaries on tags
**Decision:** Add `.goreleaser.yaml` + `.github/workflows/release.yml`. On a `v*` tag push, GoReleaser cross-compiles `concord` and `concord-hook` (CGO off, static) for linux/darwin/windows × amd64/arm64, archives them (tar.gz; zip on Windows) with a checksums file and a GitHub-sourced changelog, and publishes a GitHub Release. The release workflow gets `contents: write` (the CI workflow stays read-only).
**Why:** concord ships as local binaries (one daemon per machine; k8s is out of scope, ADR-0007), so "CD" means reproducible, versioned binary releases, not a deploy. GoReleaser is the standard Go tool for this. Verified locally: `goreleaser check` passes and `goreleaser build --snapshot --clean` cross-compiled all 12 artifacts.
**Alternatives:** hand-rolled `go build` matrix in a workflow (rejected — GoReleaser handles archives, checksums, changelog, release upload in one step); a container image (deferred — a daemon image to GHCR could come later).
**Links:** .goreleaser.yaml; .github/workflows/release.yml.

## 2026-09-18 — Observability ticket 01: OTel metrics + `/metrics` endpoint
**Decision:** New `internal/telemetry` package exposes an OTel `MeterProvider` behind a Prometheus exporter (`/metrics`) and concord's instruments. The daemon serves `/metrics` on a **separate** listener from `CONCORD_METRICS_ADDR`; empty ⇒ observability off and coordination is byte-for-byte unchanged. Instruments: `concord_checkedit_total{decision}` (allowed|blocked_stale|blocked_no_read|allowed_new_file), `concord_rpc_duration_seconds{method}` histogram, `concord_overlaps_total`, `concord_divergences_total`, `concord_intent_expired_total`, `concord_events_dropped_total`, and a `concord_live_intents` gauge. RPC latency is recorded by a Connect **timing interceptor** (uniform across methods); decision/overlap/divergence counts are recorded inside the handlers after the verdict is computed (observe-only, ADR-0001).
**Why:** the decision label needs handler-level detail an interceptor can't see, but latency is uniform, so it belongs in one interceptor. A separate metrics port keeps telemetry off the coordination surface (a disabled-mode test asserts `/metrics` is never served on the RPC port). Metric names are chosen so the OTel Prometheus exporter's suffixing yields the exact series above (counter `concord_checkedit` → `_total`; histogram `concord_rpc_duration` with unit `s` → `_seconds`).
**Key sub-decisions:**
- **`live_intents` is an OTel *observable* gauge** whose callback reads the live intent count at scrape time. So the gauge falls when a record's TTL lapses with **no reaper** — consistent with ADR-0002. The callback is best-effort: a store error is swallowed and the scrape still succeeds (verified: the daemon serves `/metrics` with no Dragonfly).
- **`concord_events_dropped_total` and `concord_intent_expired_total` are registered now but emit a zero sample** (`Add(ctx, 0)`) so the metric surface is stable before the event plane wires their real increments (ticket 03/04). An OTel counter otherwise produces no series until first observation.
- **`NewService` stays backward-compatible** via a variadic `WithMetrics(Metrics)` option; the default is a no-op `Metrics`, so handlers call it unconditionally and the three existing `NewService(rs, rs)` call sites are untouched in behaviour.
- **`run()` takes an optional metrics `net.Listener`** (nil = disabled) instead of building it internally, so the daemon tests exercise both modes without guessing a port and stay Docker-free (they run in the Windows CI job).
- **Telemetry is tested through the existing RPC seam** (drive RPCs → scrape `/metrics` → assert series moved), so `internal/telemetry` has no direct tests by design — the metrics are asserted as external behaviour, matching the spec's testing decisions.
**Dependency bump:** OTel core `v1.44.0 → v1.46.0` to match `go.opentelemetry.io/otel/exporters/prometheus v0.68.0` + `sdk/metric v1.46.0`; adds `prometheus/client_golang v1.24.1` (transitive to the exporter).
**Verification:** `gofmt`/`vet`/`golangci-lint` clean; full suite green (`go test ./...`, real Dragonfly). Race detector could not run locally (Windows box, `CGO_ENABLED=0`, no gcc) — enforced by the CI ubuntu race job, as with prior tickets.
**Alternatives:** co-serving `/metrics` on the coordination mux (rejected — the ticket specifies a metrics *address*, and a separate port keeps telemetry off the RPC surface); incrementing `intent_expired` via a sweep/reaper (rejected — violates ADR-0002; expiry visibility comes from the gauge and, later, the `intent_expired` event).
**Links:** docs/specs/observability.md; `.scratch/observability/issues/01-*`; ADR-0002; ADR-0001; ADR-0007. ADR-0009 (observability architecture, best-effort trade) is recorded with the event plane (ticket 03).

## 2026-09-18 — Observability ticket 01: code-review follow-ups
**Decision:** Applied the ticket-01 review fixes (no critical items; "ready with fixes"):
1. **Divergence counter is query-relevant.** `QueryIntent` now increments `concord_divergences_total` only for records the query actually overlaps (nested under `PathOverlap`), matching the overlaps treatment. Both counters mean "surfaced by a query"; the true divergence/overlap **arrival-rate** signal will come from the event plane's `divergence_detected` / `overlap_reported` events (tickets 03/08). Prevents a polling orchestrator from re-counting the same standing divergent record on every poll and inflating the `rate()`.
2. **Stable metric surface.** `concord_overlaps_total` and `concord_divergences_total` are now zero-seeded at construction (like the backpressure counters), so a fresh daemon's Grafana panels read 0 rather than "no data".
3. **Bounded gauge callback.** The `live_intents` observable callback wraps its store round-trip in a 2s timeout so a hung Dragonfly stalls neither the scrape nor the collector goroutine.
4. **Test hardening.** `metricsFixtureTTL` now closes its store (`t.Cleanup`); the gauge test's TTL is 2s→5s (rise-poll headroom) with a 9s fall-poll (scrapes only read, so they never refresh TTL); `flushDragonfly` carries a loud warning that it is safe only while the package stays sequential (no `t.Parallel()`), with DB-index isolation named as the durable upgrade.
**Deferred (accepted):** ignored errors from OTel instrument constructors / `RegisterCallback` — OTel returns usable no-op instruments on error, so there is no nil-panic risk; surfacing them would require changing `NewMetrics` to return an error. Documented rather than fixed.
**Verification:** gofmt/vet/golangci-lint clean; full suite green (real Dragonfly). `-race` remains CI-enforced (no local gcc).
**Links:** DECISIONS "ticket 01"; superpowers:requesting-code-review pass; `.scratch/observability/issues/01-*`.

## 2026-09-18 — Observability ticket 02: local compose stack + Prometheus + Grafana-as-code
**Decision:** One compose topology under `deploy/observability/` — `docker compose up` starts concord (built from a minimal multi-stage distroless `Dockerfile`), Dragonfly, Prometheus, and Grafana. Prometheus scrapes the daemon's `/metrics` (`concord:9464`) from a committed scrape config; Grafana auto-provisions a Prometheus datasource (fixed uid `prometheus`) and the `concord-overview` dashboard from committed JSON — dashboards-as-code, no UI clicking. Ports: Grafana 3000, Prometheus 9090, concord RPC 8080 / metrics 9464.
**Verification gate — `make obs-smoke`:** a Go driver (`deploy/observability/smoke`) drives a stale `CheckEdit` + an overlapping intent query at the daemon, then asserts, with polling: `/metrics` exposes `concord_checkedit_total`, Prometheus reports `up{job="concord"}==1`, `concord_checkedit_total{decision="blocked_stale"}` and `concord_overlaps_total` are `>0` in Prometheus, and the `concord-overview` dashboard exists via the Grafana API. A shell wrapper (`scripts/obs-smoke.sh`) boots the stack `--build` and always `down -v` on exit. **Ran green locally** (full build + pulls + 6/6 assertions). `make obs-up`/`obs-down` added for hands-on use; documented in the README.
**Why a Go smoke driver, not bash+curl+jq:** reuses the generated Connect client to drive real coordination traffic, and avoids a `jq` dependency (parses the one Prometheus scalar inline). The stack's acceptance is thus asserted as external behaviour, same philosophy as the unit gate.
**Why a Dockerfile here (containerize is a later piece):** the local compose stack needs a runnable daemon image; this is a minimal distroless build, not the full containerize+Helm+registry platform piece — that stays separate.
**Not on the CI matrix:** compose (image build + Grafana/Prometheus/Dragonfly pulls) is too heavy for per-push; CI stays the Go gate, `obs-smoke` is the local infra gate. The compose file is the single local topology — the event plane (NATS + event-web) is **added to this same file** in tickets 04/05.
**Links:** docs/specs/observability.md; `.scratch/observability/issues/02-*`; DECISIONS "ticket 01"; README "Observability".

## 2026-09-18 — Observability ticket 02: code-review follow-ups
**Decision:** Applied the ticket-02 review fixes (no critical items; "ready with fixes"):
1. **Smoke driver retries `driveTraffic`.** `Ping` doesn't touch the store and compose `depends_on` waits for container *start*, not Dragonfly *readiness*, so the first `RecordRead` could race a not-yet-accepting Dragonfly. The traffic drive is now wrapped in the same `waitFor` poll — no spurious smoke failure.
2. **Images pinned by digest.** `dragonfly`, `prom/prometheus`, `grafana/grafana` (compose) and the distroless runtime base (Dockerfile) are pinned to the exact digests that ran green, with the human-readable tag kept in a comment; `golang:1.26` → `golang:1.26.5` to match `go.mod` and avoid a build-time GOTOOLCHAIN download. A fresh clone now reproduces the byte-identical stack — a floating Grafana major can't silently reinterpret the dashboard schema.
3. **Prometheus response parsed with stdlib.** Replaced the hand-rolled `promScalar` string-slicing + partial `urlQueryEscape` with `encoding/json` + `net/url.QueryEscape` (both stdlib, zero new deps) — correct by construction, no first-`value`-only misparse.
4. **Published ports bind loopback.** `127.0.0.1:` prefix on all four services — the coordination RPC is loopback-only by design (ADR-0007) and Dragonfly is unauthenticated, so neither is exposed to the LAN.
**Skipped (noted):** `trap EXIT`-only in `obs-smoke.sh` — bash runs the EXIT trap after a default-handled SIGINT, so teardown still fires.
**Verification:** re-ran `make obs-smoke` green (7/7 incl. the new retry stage), pinned images; `go build`/`vet`/`gofmt`/`golangci-lint` clean.
**Links:** DECISIONS "ticket 02"; superpowers:requesting-code-review pass; `.scratch/observability/issues/02-*`.

## 2026-09-18 — Observability ticket 03: Emitter seam + 9 domain events + best-effort (ADR-0009)
**Decision:** New `internal/event` package defines the domain `Event`, the `Emitter` seam (non-blocking `Emit`), a `Nop` default, and the `AsyncEmitter` (bounded buffer + background drain to a `Sink`; on full buffer or a `Publish` error it drops the event and calls an `onDrop` callback — `Emit` never blocks or fails). `coordination.Service` gains a backward-compatible `WithEmitter` option (default `event.Nop`) and emits **one event per decision after the verdict**: `read_recorded`, `edit_allowed`, `edit_blocked{reason}`, `intent_registered`, `actual_appended`, `overlap_reported`, `divergence_detected`, `reconciled`, `intent_expired`. `edit_blocked` reason (`stale`/`no-read`) mirrors the metric decision labels; edit events carry decision `latency_ms`.
**ADR-0009** records the load-bearing trade: telemetry is strictly best-effort, never on the correctness/latency path.
**Key sub-decisions:**
- **`intent_expired` via a store expiry-observer, not by returning expired ids to the service.** `store.NewRedisStore` gains a `WithExpiryObserver` option; `ListIntents` invokes it per lazily-evicted record. This surfaces expiry from **whichever** read path notices it (a query *or* the live-intents gauge scrape) — returning expired ids to the service would miss expirations the scrape path evicts first. `ListIntents`' signature is unchanged; no reaper (ADR-0002). A rare concurrent double-eviction may double-fire the observer — acceptable for an advisory-layer signal.
- **`overlap_reported` names the matched actor + shared paths only.** `QueryIntentRequest` carries no actor id, so the querier is anonymous — a limitation of the current contract, noted in ADR-0009. Overlap/divergence events are emitted only for query-relevant (overlapping) records, matching the ticket-01 counter semantics.
- **Two test doubles at the right seams:** a synchronous capture `Emitter` asserts the 9 events through the RPC seam (deterministic, no async); the `AsyncEmitter` best-effort behaviour (non-blocking, drop-on-full, drop-on-error) is tested directly in `internal/event`.
- **Best-effort is a normal-gate invariant:** `TestTelemetryFailureNeverBreaksCheckEdit` drives a stale `CheckEdit` through an erroring `Sink` and asserts the block verdict is unchanged and `concord_events_dropped_total` advances.
**Deferred to ticket 04:** the production NATS `Sink` and the daemon-level wiring (build the `AsyncEmitter`, wire the store expiry-observer to emit `intent_expired` + increment `concord_intent_expired_total`). This ticket delivers the seam, the events, and the best-effort machinery; ticket 04 gives them a real transport.
**Verification:** gofmt/vet/build/full suite (real Dragonfly) + golangci-lint clean. `-race` CI-enforced (no local gcc). CONTEXT.md gains *domain event* and *Emitter*.
**Links:** docs/specs/observability.md; ADR-0009; `.scratch/observability/issues/03-*`; DECISIONS "ticket 01".

## 2026-09-18 — Observability ticket 03: code-review follow-up (AsyncEmitter Emit/Close race)
**Decision:** Applied the ticket-03 review fix (one important item; rest doc/wording):
1. **`AsyncEmitter.Emit` can no longer race `Close`.** Previously `Close` did `close(a.ch)` while `Emit` sent on it — dormant today (only tests Close, always after all Emits), but ticket 04 wires this into the live daemon where RPC handler goroutines and the scrape-triggered expiry observer Emit concurrently with shutdown → a send-on-closed-channel **panic** and a data race. Now a mutex guards a `closed` flag and the non-blocking send: after `Close`, a late `Emit` **drops** (calls `onDrop`) instead of panicking; `Close` is idempotent. Added `TestAsyncEmitterEmitAfterCloseDropsWithoutPanic` and `TestAsyncEmitterConcurrentEmitAndClose` (the latter is the `-race` regression guard).
2. **Doc/wording:** the store expiry-observer comment now states it runs synchronously on the QueryIntent/scrape path and must not block; `NewAsyncEmitter` documents that `onDrop` must be concurrency-safe; `Event.Detail` documents string-valued-by-contract; ADR-0009 reworded so `overlap_reported` names the matched actor's *footprint* (not a query∩footprint intersection).
**Skipped (nitpick):** exposing `publishTimeout` as an option — it's read in `drain`, default 5s is fine.
**Verification:** event tests (incl. the 2 new) + full suite + gofmt/vet/golangci-lint clean; `-race` CI-enforced.
**Links:** DECISIONS "ticket 03"; superpowers:requesting-code-review pass; `.scratch/observability/issues/03-*`.

## 2026-09-18 — Observability ticket 04: NATS JetStream emitter + daemon wiring
**Decision:** New `internal/stream` package: a `Publisher` (implements `event.Sink`) that connects to NATS, ensures a durable JetStream stream (`CONCORD_EVENTS`, subject `concord.events`, `LimitsPolicy`, `MaxMsgs=10000`, file storage) idempotently via `CreateOrUpdateStream`, and publishes each event as JSON. The daemon is a producer only. `test.StartNATS` boots a JetStream-enabled `nats:2.10-alpine` testcontainer, mirroring `StartDragonfly`.
**Daemon wiring (`cmd/concord`):** new `CONCORD_NATS_URL`; when set, the daemon builds a `Publisher` + `AsyncEmitter` (buffer 1024) and wires `WithEmitter`; `onDrop` increments `concord_events_dropped_total` (when metrics are on). The store's expiry-observer (deferred from ticket 03) is now wired to emit `intent_expired` + increment `concord_intent_expired_total`. The store↔emitter↔metrics dependency cycle is broken with forward-declared vars the `onExpire` closure captures (it only fires at runtime, after wiring completes). A NATS **connect failure at startup degrades to emission-disabled** — the daemon still coordinates (best-effort, ADR-0009). Graceful shutdown flushes the emitter (drains buffered events to NATS) before closing the publisher, telemetry, then the store.
**Compose:** NATS (JetStream, `-js`) added to the single `docker-compose.yml` (pinned by digest), and `CONCORD_NATS_URL: nats://nats:4222` set on the concord service so `docker compose up` now emits events.
**Testing:** `internal/stream` integration tests (real NATS): `TestPublishRoundTrip` (JSON round-trips through the stream), `TestDurableReplayAfterProducerGone` (publish N, close the producer, a fresh consumer still replays N — the event-web-restart story), and `TestNATSDownIsDroppedNotFatal` (NATS terminated → `Publish` errors + the async emitter drops/counts, bounded so a reconnecting client can't hang). Un-tagged so the ubuntu CI `go test ./...` runs them (Docker); Windows CI's docker-free subset skips `internal/stream`. The "verdict unchanged under transport failure" half stays proven by the fast normal-gate `TestTelemetryFailureNeverBreaksCheckEdit` — together they cover the invariant against a real killed transport.
**New dep:** `github.com/nats-io/nats.go v1.54.0` (+ jetstream subpackage). Used the current `jetstream` API (context-based, `CreateOrUpdateStream`, `js.Publish`).
**Verification:** gofmt/vet/build/full suite (Dragonfly + NATS) + golangci-lint clean; `make obs-smoke` re-ran green with NATS in the stack and the daemon connecting to it. `-race` CI-enforced.
**Links:** docs/specs/observability.md; ADR-0009; `.scratch/observability/issues/04-*`; DECISIONS "ticket 03".

## 2026-09-18 — Observability ticket 04: code-review follow-ups
**Decision:** Applied the ticket-04 review fixes (two important, both in daemon wiring):
1. **Fixed a data race on `emitter`.** The metrics-server goroutine was started inside the `metricsLn` block, before `emitter` was assigned in the `natsURL` block — a `/metrics` scrape's gauge callback can reach `onExpire`, which reads `emitter`, racing the main goroutine's write. The metrics server is now started **after** all event wiring, so every write to `emitter`/`metrics` happens-before any goroutine that could read them. (Latent — no unit test sets both `metricsLn` and `natsURL`, so CI `-race` wouldn't catch it — but real UB in production/obs-smoke.)
2. **NATS startup no longer loses events on a start-order race.** `stream.Connect` now uses `RetryOnFailedConnect(true)` + `MaxReconnects(-1)` + `ReconnectWait(2s)`, so a daemon that starts before NATS is ready still wires events once NATS accepts, and survives a NATS restart at runtime. The stream-ensure is bounded by a 15s startup context (`natsConnectTimeout`) so a permanently-absent NATS degrades to emission-disabled rather than stalling startup.
3. **Doc note (minor):** `onExpire` documents that it runs synchronously on the QueryIntent/scrape paths and that recording the `IntentExpired` counter from within the gauge collect callback is a rare, low-cost case (route off the collect path if it ever shows contention).
**Verification:** build/vet/`cmd/concord`+`internal/stream` tests + golangci-lint clean; `make obs-smoke` re-ran green (daemon boots and connects with the retry wiring). `-race` CI-enforced.
**Links:** DECISIONS "ticket 04"; superpowers:requesting-code-review pass; `.scratch/observability/issues/04-*`.

## 2026-09-19 — Observability ticket 05: event-web live SSE feed (closes PR-2)
**Decision:** New `internal/eventweb` package + `cmd/event-web` service render concord's live event feed. `Hub` keeps a bounded ring of the most recent N events and fans new ones to browsers; `Subscribe` atomically snapshots the ring and registers a subscriber under one lock, so a connecting client neither misses nor duplicates across the handoff. The SSE handler replays the buffer on connect, then streams live; a slow browser's per-subscriber channel drops rather than back-pressuring the hub (the feed is a live view; durability lives in JetStream). The page is a single embedded static HTML/JS file (vanilla `EventSource`, no build toolchain): append-on-top, color-coded by event type (blocked = red, overlap/divergence amber/orange, allowed green), client-side filters by actor/type/path, DOM capped at 500 rows.
**Consumer seam (`internal/stream`):** added `Consume` (+ refactored shared `connectNATS`/`connect` out of `Connect`) — an ephemeral `AckNone` + `DeliverAll` consumer, so a freshly (re)started event-web repopulates its ring from the durable stream, then streams live. This is where "events survive an event-web restart" is realized (JetStream durability + DeliverAll replay).
**Deployment:** the one Dockerfile now builds both binaries into the distroless image; the `event-web` compose service reuses that image with `entrypoint: ["/event-web"]`. Added to the single compose file (loopback `:8081`), so `docker compose up` now brings the full stack (concord, Dragonfly, NATS, Prometheus, Grafana, event-web).
**Testing:** hub/SSE tested without NATS through the real HTTP SSE seam (`httptest` + an SSE client): ring bound, replay-then-live, late-connect gets the buffer, reconnect resumes. One NATS-testcontainer end-to-end test (`TestEndToEndPublishReachesSSE`) proves publisher → stream → consumer → hub → SSE. `make obs-smoke` extended with an `event-web SSE end-to-end` stage: it connects to the SSE feed, drives a distinctive stale edit, and asserts the `edit_blocked` event arrives — **ran green** across the full stack.
**Verification:** gofmt/vet/build/full suite (Dragonfly + NATS) + golangci-lint clean; `make obs-smoke` green (8/8 incl. SSE). `-race` CI-enforced.
**Links:** docs/specs/observability.md; `.scratch/observability/issues/05-*`; DECISIONS "ticket 04"; README "Observability".

## 2026-09-19 — Observability ticket 05: code-review follow-ups
**Decision:** Applied the ticket-05 review fixes (one important, three minor; core hub/SSE/XSS verified correct):
1. **obs-smoke waits for event-web readiness** before the SSE stage — an `event-web ready` `/healthz` poll (event-web has no compose readiness gate), so the single SSE connect can't fail spuriously against a still-starting container. Matches the driveTraffic-retry robustness pattern.
2. **event-web shutdown is now actually graceful.** `http.Server.Shutdown` does not cancel in-flight handler contexts, so a connected SSE stream made Shutdown block its full 5s. The server now uses a cancellable `BaseContext`; shutdown cancels it, so `serveSSE`'s select unblocks immediately.
3. **SSE heartbeat.** An idle stream now emits a `: ping` comment every 20s (ignored by `EventSource`) so an L7 proxy — the shared ALB in team mode — doesn't reap idle feeds.
4. **Ephemeral consumer ages out.** `stream.Consume` sets `InactiveThreshold: 5m`, so repeated event-web restarts don't accumulate abandoned consumers server-side.
**Skipped (noted):** reconnect duplicates rows (events carry no id; acceptable for a live view — a natural place for an event id later).
**Verification:** build/vet/`internal/eventweb`+`internal/stream` tests + golangci-lint clean; `make obs-smoke` re-ran green (9/9 incl. the readiness gate). `-race` CI-enforced.
**Links:** DECISIONS "ticket 05"; superpowers:requesting-code-review pass; `.scratch/observability/issues/05-*`.

## 2026-09-24 — Observability: pre-PR audit + Playwright browser testing
**Decision:** A thorough pre-PR pass on the whole observability feature (SPEC audit subagent + Playwright browser testing of the live event dashboard). Applied fixes:
1. **Env naming to spec convention (audit Finding 4).** `EVENTWEB_ADDR`/`EVENTWEB_BUFFER` → `CONCORD_EVENTWEB_ADDR`/`CONCORD_EVENTWEB_BUFFER`, matching the spec's `CONCORD_*` Configuration convention (cmd/event-web + compose).
2. **Sticky header broken on scroll (found via Playwright).** The event-feed `<thead>` used `position: sticky; top:0` but the table had `border-collapse: collapse`, which silently disables sticky table headers in Chromium — the header scrolled away instead of pinning. Switched to `border-collapse: separate; border-spacing: 0` (cell borders are `border-bottom`, unaffected). Verified in-browser: after scrolling the body, `thead.top == wrap.top` (pinned).
3. **Favicon 404 console error (found via Playwright).** Added a data-URI SVG favicon so the page issues no `/favicon.ico` request; console is now clean.
**US17 accepted as documented** (audit Finding 1): `overlap_reported` names the matched actor + footprint only; naming the querier needs an `actor_id` on `QueryIntestRequest` with an orchestrator caller to populate it — coordination-contract scope beyond observability, recorded in ADR-0009. Not changed.
**Browser test coverage (Playwright MCP against the live stack):** render + color-coding by event type; live SSE streaming; filters (actor, type, combined AND, clear); Pause (freezes + drops in-flight events) / Resume; sticky header on scroll; best-effort under NATS-down (coordination verdict unaffected, `concord_events_dropped_total` reached 7 once the 5s publish-timeouts fired, buffered events flushed on NATS recovery); SSE reconnect (status dot red→live, buffer replay); Clear + empty state. Two bugs found and fixed (above); all else conformed.
**Audit result:** build/vet/gofmt/golangci-lint + full Docker-backed suite green; 26/27 user stories covered (US17 the documented partial); coordination logic byte-identical to main (observe-only, ADR-0001); no out-of-scope creep.
**Verification:** `internal/eventweb` + `cmd/event-web` tests green; gofmt clean. Playwright artifacts gitignored.
**Links:** docs/specs/observability.md; ADR-0009; superpowers:receiving-code-review; DECISIONS "ticket 05".

## 2026-09-27 — Containerize+Helm ticket 01: canonical image + ADR-0010 + PR build
**Decision:** Promoted the container build to a canonical `deploy/docker/Dockerfile` — one multi-stage, static (`CGO_ENABLED=0`), distroless `nonroot` image carrying both binaries (`/concord` default entrypoint, `/event-web` override), digest-pinned bases. It is now the single image referenced by both the observability compose stack (repointed) and the future Helm chart. `make image` builds the local tag `ghcr.io/kminhas21/concord:dev` (used by compose and, later, `kind load` — never pulled locally). A new CI `image` job builds the image on every PR with buildx **without pushing** (GHA cache), surfacing build breaks on the PR; multi-arch GHCR publish stays tag-triggered (ticket 02). **To make it actually block merge**, add the `image (build)` context to `main`'s branch-protection required checks (a repo setting, not a workflow change) — see the code-review follow-up entry below.
**ADR-0010** records the ADR-0007 reversal, scoped to **topology only**: solo/local mode unchanged (loopback, one daemon per machine); hosted mode binds `0.0.0.0` behind a cluster-internal Service, one coordination unit (one concord Deployment + one Dragonfly) per team, all correctness properties (ADR-0001/0002/0004, fail-open) identical; no cross-machine coordination. `CLAUDE.md`'s "one long-lived local daemon" line is qualified to point at ADR-0010.
**Also:** added `docs/PLATFORM-ROADMAP.md` — the living map of the 7 flagship pieces (status, remaining-scope seeds, grounded-testing tools per piece) and the repeatable grill → to-spec → to-tickets → implement workflow, so future sessions can continue the sprint.
**Verification:** `make image` builds (34MB distroless); `/concord` starts and listens on `[::]:8080` (networked); `/event-web` runs (exits on the required-config check); `docker compose config` valid and `make obs-smoke` green (9/9) with the repointed Dockerfile; `go build ./...` clean (no Go change).
**Alternatives:** separate concord/event-web images (rejected — one multi-binary image is simpler to publish/pin, two entrypoints suffice); keep the Dockerfile under `deploy/observability/` (rejected — it is now a first-class artifact the chart also consumes).
**Links:** docs/specs/containerize-helm.md; ADR-0010; `.scratch/containerize-helm/issues/01-*`; docs/PLATFORM-ROADMAP.md.

## 2026-09-27 — Containerize+Helm ticket 01: code-review follow-up
**Decision:** From the `superpowers:requesting-code-review` pass (one should-fix; no correctness bug). The reviewer verified the Dockerfile builds, `.dockerignore` includes every build input, the CI job correctly has no `packages: write`, and ADR-0010's "N stateless concord replicas share one Dragonfly is safe" claim holds against `internal/store` (atomic SET/GET/SADD; cross-replica actor sequences stay correct).
1. **Make the `image (build)` job a merge gate (pending user action).** The job runs on PRs and goes red on a build break, but it is not in `main`'s branch-protection required checks, so a break does not block merge — the ticket's "caught before merge" intent is not enforced. Adding a required status check is a repo-settings change that the Claude Code permission layer holds for the user; the branch-protection PATCH must be run by the user:
   ```
   gh api -X PATCH repos/Kminhas21/concord/branches/main/protection/required_status_checks \
     -f strict=true \
     -f 'contexts[]=gate (ubuntu-latest)' -f 'contexts[]=gate (windows-latest)' \
     -f 'contexts[]=lint (golangci-lint)' -f 'contexts[]=race (go test -race)' \
     -f 'contexts[]=image (build)'
   ```
   (Run it once PR-1 is open so the check reports; the five contexts replace the current four.)
**Accepted as-is (nitpicks):** the builder base is version-pinned (`golang:1.26.5`) not digest-pinned — consistent with the accepted observability-piece decision; `push:false` without `load:true` is correct for pure build-validation.
**Links:** DECISIONS "ticket 01"; `.scratch/containerize-helm/issues/01-*`.

## 2026-10-01 — Containerize+Helm ticket 02: multi-arch GHCR publish via buildx (not GoReleaser)
**Decision:** Publish the multi-arch image to GHCR from the **release workflow** using `docker/build-push-action` (buildx), **not** GoReleaser's docker pipe. This reverses the grilled Q4=A ("publish via GoReleaser") to Q4=B, after implementation revealed the constraint below. GoReleaser is unchanged — it still owns the cross-compiled binaries + the GitHub Release.
**Why (the constraint that flipped the decision):** GoReleaser's `dockers_v2` requires a **copy-only** Dockerfile (`"Do not build binaries inside your Dockerfile"` — it cross-compiles the binaries itself and the Dockerfile only `COPY $TARGETPLATFORM/<bin>`s them in; the build context holds pre-built binaries, not source). Our canonical `deploy/docker/Dockerfile` is a **source build** (a `golang` stage runs `go build`). The two are incompatible, so option A would force a **second, copy-only Dockerfile** — forking the one canonical image into two definitions that build differently and can drift, defeating ticket 01's "one canonical image" goal. `docker/build-push-action` cross-builds a multi-arch image **from the source Dockerfile directly** (buildx + QEMU), so B keeps a single Dockerfile, built the same way locally, in kind, and on GHCR. It's the same action the CI PR `image` job uses — there `push: false`, here `push: true` + `platforms` + a GHCR login.
**Implementation:**
- `release.yml` gains an `image` job (per-job perms `contents: read` + `packages: write`): QEMU + buildx + GHCR login (`GITHUB_TOKEN`) + `docker/metadata-action` (semver tag `{{version}}` + auto `latest`) + `build-push-action` multi-arch (`linux/amd64,linux/arm64`, `push: true`) from `deploy/docker/Dockerfile`, with GHA layer cache. The `goreleaser` job keeps `contents: write`.
- The canonical Dockerfile is upgraded to the correct multi-arch pattern: `FROM --platform=$BUILDPLATFORM golang …` + `ARG TARGETOS TARGETARCH` + `GOOS/GOARCH` cross-compile. A plain `docker build` still builds the host arch natively (unchanged for `make image`/compose/kind); buildx `--platform` cross-compiles both fast (the distroless final stage only COPYs, so no emulation anywhere).
**Verification:** `goreleaser check` passes (config unchanged); `release.yml` parses with the `image` job + correct per-job perms; `make image` builds single-arch and the container runs (`concord listening on [::]:8080`); `docker buildx build --platform linux/amd64,linux/arm64` builds a two-platform manifest list offline (no push) — the proof the tag-triggered publish works. Actual GHCR push happens only on a real `v*` tag.
**Links:** docs/specs/containerize-helm.md; `.scratch/containerize-helm/issues/02-*`; DECISIONS "ticket 01"; GoReleaser dockers_v2 docs (the copy-only constraint).

## 2026-10-01 — Containerize+Helm ticket 03: the coordination-unit Helm chart
**Decision:** Hand-written chart at `deploy/helm/concord/` (no `helm create` scaffold) deploying one coordination unit: a stateless **concord Deployment** behind a **ClusterIP Service**, and a single-replica **Dragonfly StatefulSet** behind a **headless Service**, wired by config. The `values.yaml` surface (image / concord{replicaCount,rpcPort,intentTTL,metrics,events,resources} / dragonfly{image,tag,port,persistence,resources}) is deliberately the knob set the TeamCoordinator operator will drive.
**Key sub-decisions:**
- **Metrics as a named port** on the concord Service (not a separate Service): `metrics.enabled` (default on) sets `CONCORD_METRICS_ADDR`, a `metrics` containerPort, and a `metrics` Service port. A dedicated metrics Service + ServiceMonitor belongs with the operator (piece #4).
- **Distinct component labels fix a real selector-collision risk.** `concord.selectorLabels` is name+instance (shared); each workload appends `app.kubernetes.io/component: coordination|datastore` to BOTH its selector and Pod labels, so the concord Service and the Dragonfly Service never select each other's Pods.
- **concord env wiring:** `CONCORD_ADDR=:<rpcPort>` binds `0.0.0.0` (hosted mode, ADR-0010); `CONCORD_DRAGONFLY_ADDR=<fullname>-dragonfly:6379` is the headless-Service DNS; `CONCORD_METRICS_ADDR`/`CONCORD_NATS_URL` are conditional on their toggles.
- **TCP-socket liveness/readiness probes** on the RPC port (no app change); HTTP `/healthz`+`/readyz` deferred to piece #3. **Restricted securityContext:** Pod `runAsNonRoot` + `seccompProfile: RuntimeDefault`; container `allowPrivilegeEscalation: false`, `readOnlyRootFilesystem: true` (concord writes nothing), `capabilities.drop: [ALL]`.
- **Dragonfly ephemeral by default** (`emptyDir` at `/data`); `persistence.enabled` swaps in a `volumeClaimTemplate` (ADR-0002/0004 — coordination state is in-flight). `image.tag` defaults to `.Chart.AppVersion`; `pullPolicy: IfNotPresent` so the kind e2e's `kind load`ed image is used without pulling.
**Grounded gate — `make chart-lint` (no cluster):** `helm lint` (clean) + `helm template | kubeconform -strict` (4/4 resources schema-valid against the real K8s API). Verified `helm install --dry-run`; and the toggles render as external output — `metrics.enabled=false` drops the port/env/Service-port (0 mentions), `persistence.enabled=true` renders a `volumeClaimTemplate`, `events.natsURL` renders `CONCORD_NATS_URL`, empty `image.tag` resolves to `0.1.0` (AppVersion). The kind end-to-end test is ticket 05.
**Links:** docs/specs/containerize-helm.md; `.scratch/containerize-helm/issues/03-*`; ADR-0004/0002/0010.

## 2026-10-01 — Containerize+Helm ticket 03: code-review follow-up
**Decision:** From the review (ticket-03 gate passed; two runtime items flagged for ticket 05):
1. **Added Dragonfly readiness + liveness probes** (tcpSocket on `redis`/6379) — a genuine chart-correctness fix, not out of scope. It makes rollout-Ready mean "Dragonfly is accepting", so concord (and the ticket-05 e2e) don't drive a not-yet-listening store. This matters because the **daemon does not fail open** on a store error — `CheckEdit` returns `CodeInternal` when `GetReadHash` errors (fail-open is the hook *client's* behavior, per CLAUDE.md), so a store that isn't ready yet would surface a spurious RPC error, not a block/allow.
2. **Deferred to ticket 05 (need real kind evidence):** (a) **Dragonfly memory/memlock tuning** — the compose used `ulimits: memlock: -1`, which has no plain-Pod equivalent; on a small kind node Dragonfly may warn/over-reserve, so ticket 05 must confirm Dragonfly reaches Ready and, if needed, set `dragonfly.resources` and/or a `--maxmemory` arg. (b) **`readOnlyRootFilesystem: true` on concord** is reasoned-safe (the daemon writes nothing; temp files are in `cmd/concord-hook`, not the daemon) but was only ever run without RO — ticket 05 must confirm it runs under RO, adding an `emptyDir` at `/tmp` if anything needs it. (c) The e2e must **retry the drive** (obs-smoke pattern), since compose `depends_on`-style ordering isn't guaranteed.
3. **Noted:** default `image.tag` → AppVersion `0.1.0`, but no GHCR image exists until a `v*` tag, so a plain `helm install` ImagePullBackOffs — the kind e2e sidesteps this with `kind load` + `--set image.tag=dev` + `IfNotPresent` (documented in `values.yaml`).
**Verification:** `make chart-lint` still green (helm lint + kubeconform 4/4) with the probes added.
**Links:** DECISIONS "ticket 03"; superpowers:requesting-code-review pass; `.scratch/containerize-helm/issues/03-*`, `05-*`.

## 2026-10-01 — Containerize+Helm ticket 04: helm-unittest template-logic tests
**Decision:** A `helm-unittest` suite under `deploy/helm/concord/tests/` locks in the chart's values-toggle behaviour as repeatable tests asserting **rendered output** (never Helm's templating internals), so a template refactor can't silently break the wiring. Three suites, 20 tests: concord Deployment (replicas, image default→AppVersion + override, env wiring incl. the Dragonfly headless-svc address, metrics on/off, events set/empty, TCP probes, restricted securityContext, labels), Dragonfly StatefulSet (single replica, serviceName, ephemeral emptyDir vs `persistence.enabled`→volumeClaimTemplate, redis TCP probes, datastore label), and Services (concord ClusterIP rpc+metrics + coordination selector, metrics-off drops the metrics port, Dragonfly headless `clusterIP: None` + datastore selector). Every toggle is asserted in **both** states.
**Wiring:** `helm unittest` added to `make chart-lint` (now lint + kubeconform + unittest). A new CI `chart` job runs all three on every PR — `azure/setup-helm` (Helm 3.16.4; the chart is apiVersion v2, Helm-3-compatible, which avoids Helm 4's plugin-signature-verify requirement), a kubeconform download, and `helm plugin install …/helm-unittest`. The kind e2e stays local/opt-in (ticket 05), not on this matrix.
**One-time local setup:** `helm plugin install https://github.com/helm-unittest/helm-unittest --verify=false` (Helm 4 requires `--verify=false`; Helm 3 doesn't). Documented in the Makefile.
**Why assert rendered output, not mechanics:** these are the chart's unit tests; the kind e2e (ticket 05) is the integration layer. A refactor that preserves rendered manifests must keep these green.
**Verification:** `helm unittest` 20/20 across 3 suites; `make chart-lint` green (lint + kubeconform 4/4 + unittest); `ci.yml` parses with the `chart` job.
**Links:** docs/specs/containerize-helm.md; `.scratch/containerize-helm/issues/04-*`; DECISIONS "ticket 03".

## 2026-10-02 — Containerize+Helm ticket 05: kind end-to-end chart-test (closes the piece)
**Decision:** `make chart-test` (`scripts/chart-test.sh`) is the end-to-end acceptance gate — the kind analog of `make obs-smoke`. It boots a real `kind` cluster, builds + `kind load`s the local `:dev` image (offline, no registry), `helm install`s the chart (`--set image.tag=dev`, `--wait`), waits for the concord Deployment + Dragonfly StatefulSet rollout, port-forwards the concord Service, and drives the version-check guarantee through the **existing Connect RPC seam**: a stale `CheckEdit` must BLOCK and a matching one must ALLOW. The drive is retried (obs-smoke pattern) to absorb port-forward/store readiness; the cluster is always deleted on exit (trap). Local/opt-in, not on the CI matrix (a cluster is too heavy per-push).
**The three ticket-03 runtime risks all cleared by observation on kind — no changes needed:**
- **Dragonfly reached Ready** (1/1) on a default kind node with no memory/memlock tuning — the `ulimits: memlock: -1` the compose used turned out not to be required in a Pod; the readiness probe passes.
- **concord runs under `readOnlyRootFilesystem: true`** (1/1 Ready) — it needed no writable `/tmp`, confirming the daemon writes nothing to disk.
- **The retry-the-drive** guard is implemented in the script; combined with `--wait` + rollout-status, the stale-block/allow assertion is stable.
**Proof:** stale `CheckEdit` → `concord: x.go changed since you last read it; re-read and retry`; matching `CheckEdit` → `{"allowed":true}` — concord (Pod) → Dragonfly (StatefulSet, via headless-Service DNS) → the guarantee holds. `make chart-test` ran green end-to-end; no leaked clusters after teardown.
**Docs:** README gains a "Kubernetes (Helm chart)" section (prereqs, `make image`/`chart-lint`/`chart-test`, the one-time helm-unittest plugin install). This **completes the containerize+Helm piece** (platform #2): the image + chart are the artifacts every later platform piece (operator, EKS, GitOps) builds on.
**Links:** docs/specs/containerize-helm.md; `.scratch/containerize-helm/issues/05-*`; DECISIONS "ticket 03/04"; ADR-0010.

## 2026-11-04 — Team-mode ticket 01: daemon `/healthz` + `/readyz`
**Decision:** Real HTTP health endpoints on the RPC listener's mux, as plain `http.Handler`s outside the Connect chain (so the ticket-02 auth interceptor never gates them). `GET /healthz` → `200 ok`, never touches Dragonfly (a Dragonfly blip must not restart concord). `GET /readyz` → `RedisStore.Ping` under a 1s timeout → `200 ok`, or `503` with the error text. No caching, no new config, no new port; works with metrics disabled. NotReady → no endpoints → clients fail open, the same end state as a store error today, now explicit.
**Verification:** New `cmd/concord` tests via `run()` against testcontainers Dragonfly: `/healthz` 200; `/readyz` 200 up; Dragonfly terminated → `/readyz` 503 while `/healthz` stays 200; metrics-disabled still serves both. RED was 404 before the handlers; GREEN after. `go test ./...` green; `golangci-lint run` clean; `-race` not runnable here (no cgo/gcc on this Windows box).
**Links:** docs/specs/team-mode.md (Health endpoints); `.superpowers/sdd/plan/task-1-brief.md`.

## 2026-11-04 — Team-mode ticket 02: daemon team-token auth (ADR-0011)
**Decision:** `CONCORD_TOKEN` (new in `configFromEnv`) turns on a Connect interceptor, `internal/auth`, requiring `Authorization: Bearer <token>` on every RPC (constant-time compare; `CodeUnauthenticated` otherwise). Unset = no interceptor, solo mode unchanged. It is installed first in `handlerOpts` (outermost), so it applies with metrics off and rejected calls never reach telemetry or coordination. The streaming-handler wrap checks too, so a future streaming RPC cannot bypass it. `/healthz` and `/readyz` are plain handlers outside the chain, so they need no header. Rejections increment `concord_auth_rejected` (zero-seeded) and log at most one line per 10s; no domain event, and the presented token is never logged.
**Verification:** new `cmd/concord` tests via `run()` against testcontainers Dragonfly: missing / wrong / unprefixed / wrong-scheme token each `Unauthenticated`; right token then stale `CheckEdit` blocks and matching allows; token unset ignores any header; probes reachable with no header; rejected call shows on `/metrics`. RED: calls succeeded unauthenticated. `go test ./...` and `golangci-lint run` clean; `-race` not runnable here (no cgo), CI runs it. `internal/coordination` untouched.
**Links:** ADR-0011; docs/specs/team-mode.md; ADR-0010.

## 2026-11-04 — Team-mode ticket 03: hook client sends the token, accepts a URL, fails open loudly
**Decision:** `concord-hook` attaches `Authorization: Bearer $CONCORD_TOKEN` via a wrapping `http.RoundTripper` in `newClient` (no header when unset). `CONCORD_ADDR` containing `://` is used verbatim, else `http://`+addr as before. In `PreToolUse`, a `CodeUnauthenticated` from `CheckEdit` allows the edit and prints `concord: auth rejected — edits UNPROTECTED, check CONCORD_TOKEN` (ADR-0011: a bad credential must not block a team's edits; the warning and the server's rejected-call metric make it visible). Other errors keep the existing "version check unavailable" path; PostToolUse advisory calls stay silent. Per the ticket-02 review, `CONCORD_TOKEN` is `TrimSpace`d on both daemon (`configFromEnv`) and client, since a Kubernetes Secret value often ends in a newline. Also fixed a Windows-1252 byte in the ticket-02 heading of this file.
**Verification:** hook tests re-exec the test binary as the real `pre-tool-use` entrypoint against an httptest server mounting the real service plus `auth.Interceptor` on testcontainers Dragonfly: wrong token + stale edit exits 0 with UNPROTECTED; right token (with trailing newline) + stale edit exits 2. Plus `daemonURL` cases, header present/absent, and a daemon trailing-newline test. RED: `https://` URL became `http://https://…`, no header sent, trim test rejected; GREEN after. `go test ./...` and `golangci-lint run` clean; `-race` not runnable here (no cgo), CI runs it.
**Links:** ADR-0011; docs/specs/team-mode.md (Hook client); `.superpowers/sdd/plan/task-3-brief.md`.

## 2026-11-04 — Chart: team-token Secret reference, HTTP probes, Dragonfly NetworkPolicy
**Decision:** `concord.auth.existingSecret` (+ `secretKey`, default `token`) injects `CONCORD_TOKEN` via `secretKeyRef`; empty = auth off, with a loud NOTES.txt warning. concord probes become `httpGet` `/healthz` (liveness) and `/readyz` (readiness) on the named `rpc` port. A `NetworkPolicy` (on by default, `networkPolicy.enabled`) allows Dragonfly ingress only from this release's concord pods on the Dragonfly port.
**Why:** The daemon now authenticates and exposes real health endpoints, so the chart should use them; Dragonfly has no auth of its own, so isolating it keeps the token meaningful.
**Alternatives:** Generating the token in the chart with `lookup`/`randAlphaNum` — rejected, flaky across `helm template` and upgrades; the operator (piece #4) issues the Secret. Gating NetworkPolicy on CNI support — rejected; it is harmless where unenforced.
**Links:** ADR-0011; docs/specs/team-mode.md "Chart"; team-mode ticket 04.

## 2026-11-04 — Team-mode ticket 05: kind e2e proves auth + readiness; readiness probe timeout 2s
**Decision:** `make chart-test` now creates a random-token Secret (`cu-token`, never echoed), installs with `concord.auth.existingSecret=cu-token`, and asserts: missing and wrong token -> `unauthenticated`; right token -> stale `CheckEdit` blocks, matching allows; scaling the Dragonfly StatefulSet to 0 turns the concord pod NotReady and scaling back to 1 returns it to Ready. The concord readinessProbe gets `timeoutSeconds: 2` (the server's `/readyz` Dragonfly PING timeout is 1s, equal to the Kubernetes default probe timeout — a race). helm-unittest now also covers the NOTES.txt auth-off warning in both states. Piece #3 closes.
**Why:** The unit tests prove each part; only a real cluster proves the packaged unit rejects in-cluster and that probes follow Dragonfly.
**Alternatives:** Asserting NetworkPolicy enforcement on kind — skipped; kind's default CNI may not enforce it, so the helm-unittest shape check stands.
**Links:** ADR-0011; docs/specs/team-mode.md "kind e2e"; `.superpowers/sdd/plan/task-5-brief.md`.

## 2026-11-04 — Team-mode final-review fix wave
**Decision:** (1) README availability paragraph now says the check is enforced whenever the daemon is reachable *and the client is authorized*; a rejected team token fails open with a loud `UNPROTECTED` warning (ADR-0011). (2) README Scope qualifies "one daemon per machine" as solo/local mode; hosted mode is one networked unit per team (ADR-0010), cross-unit coordination stays out of scope. (3) `concord-hook`'s authenticated client sets `CheckRedirect` to `http.ErrUseLastResponse`, so the bearer RoundTripper cannot re-send the token to a redirect target; test added (RED: target received `Bearer s3cret`; GREEN after). (4) The daemon logs one startup line stating team-token auth on/off, distinguishing unset from set-but-blank (blank stays off; token never logged). (5) `scripts/chart-test.sh` `call()` uses `${auth[@]+"${auth[@]}"}` so bash <4.4 under `set -u` does not abort on an empty array; token `tr -d` uses `' \n'`.
**Why:** Final review of piece #3: honest guarantee wording, token hygiene, and operator visibility of a silently-off auth.
**Links:** ADR-0011; ADR-0010; `.superpowers/sdd/plan/final-fix-findings.md`.

## 2026-11-05 — Operator ticket 01: TeamCoordinator API types + CRD codegen
**Decision:** `api/v1alpha1` (`concord.kminhas21.github.io`) holds `TeamCoordinator` per docs/specs/operator.md; `make generate` now also runs controller-gen (deepcopy + CRD into `deploy/helm/concord-operator/crds/`), and the CI "generated code is current" step runs `make generate` then `git diff --exit-code`. Pins: controller-runtime v0.25.2 with k8s.io/* v0.37.0, controller-tools v0.23.0 and setup-envtest v0.25.2 via `go run ...@version` in the Makefile, envtest Kubernetes 1.37.0 (kind v0.33's default node image is v1.37.0). `dataStore.persistence`/`storage` are immutable via CEL `self == oldSelf`; `intentTTL` and `storage` are pointers so the apiserver defaults (600s, 1Gi) apply. The shared envtest harness is `internal/operator/testenv`; it skips when `KUBEBUILDER_ASSETS` is unset or `CONCORD_TEST_SKIP_ENVTEST` is set. The Linux gate and race job export `KUBEBUILDER_ASSETS`.
**Why:** The CR is the operator's whole contract, so the apiserver must enforce it (defaults, bounds, enum, immutability) before any controller exists.
**Gotcha:** controller-runtime v0.25.x `pkg/envtest` does not compile on Windows (upstream `signalProcess` redeclared in `internal/testing/process`), so the harness and its tests carry `//go:build !windows`; the Windows gate builds without them and Linux runs them. envtest was verified locally in a Linux container.
**Links:** docs/specs/operator.md (API v1alpha1).

## 2026-11-05 — Operator ticket 02: reconciler core (builders, server-side apply, generated token)
**Decision:** `internal/operator` has pure builders (`TeamCoordinator` -> typed Deployment, Services, StatefulSet, NetworkPolicy, token Secret) mirroring the chart, and a `Reconciler` that server-side applies them (field manager `concord-operator`, `ForceOwnership`, controller ownerReference on every child) with watches on the CR and its owned kinds, no timed requeue. The token Secret `<cr>-token` is created only when absent (32 `crypto/rand` bytes, hex, key `token`, labelled `app.kubernetes.io/managed-by=concord-operator`) and never overwritten; its SHA-256 goes on the concord pod template as `concord.kminhas21.github.io/token-hash`, so deleting the Secret regenerates it and rolls the pods. The manager's Secret cache is label-filtered. `cmd/concord-operator` takes `--concord-image` (default `ghcr.io/kminhas21/concord:<ldflags version, else dev>`), `--dragonfly-image` (default the chart's current `...dragonfly:latest`; pinned later in the parity ticket), `--leader-elect`, metrics and probe addresses. controller-gen emits the ClusterRole (no delete verb) into the operator chart via `make generate`. Apply goes through `client.Apply()` with an unstructured apply configuration because `client.Apply` as a Patch type is deprecated in controller-runtime v0.25.
**Also:** Makefile `.PHONY` typo fixed; CI envtest-asset steps now fail loudly on an empty path instead of silently skipping tests; added the missing `dataStore.storage` immutability API test.
**Why:** Typed builders plus SSA keep declared state the real state while leaving other actors' fields alone; the hash annotation makes token rotation a delete.
**Links:** docs/specs/operator.md (Builders, Reconcile, Cache and RBAC); `.superpowers/sdd/plan-operator/task-2-brief.md`.

## 2026-11-05 — Operator ticket 03: status, conditions, secretRef, Warning Events
**Decision:** The reconciler patches `/status` only when it changed: `Ready` (True iff Deployment availableReplicas == spec.replicas and the Dragonfly StatefulSet has 1 ready replica; reason `Available`), `Progressing` (True/`Reconciling` while not Ready and not blocked), `observedGeneration`, `endpoint` (`<cr>-concord.<ns>.svc.cluster.local:8080`), `readyReplicas`. `spec.auth.secretRef` is read with the manager's uncached APIReader; a missing Secret or key sets `Ready=False/SecretNotFound`, emits a Warning Event, skips only the concord Deployment (the other children still apply) and returns an error so controller-runtime backs off and retries. A pre-existing `<cr>-token` Secret without the `managed-by=concord-operator` label (invisible to the label-filtered cache) is detected via the APIReader and reported as `Ready=False/TokenSecretUnmanaged` plus a Warning Event; it is never adopted, relabelled or overwritten. Other errors become `Ready=False/ReconcileError` plus a Warning Event; there are no Normal events and event text never carries token values. RBAC adds `update` on `teamcoordinators/finalizers` (children set blockOwnerDeletion, which needs it under OwnerReferencesPermissionEnforcement) with no finalizer actually added, and `events.k8s.io` events create/patch (controller-runtime v0.25's non-deprecated recorder uses the new events API).
**Why:** The CR should say truthfully whether the unit is serving, and a missing user-supplied token must stop the Deployment rather than start it unauthenticated or with a stale token. The unlabelled-token case would otherwise be an endless AlreadyExists backoff.
**Alternatives:** Adopting or relabelling a pre-existing token Secret - rejected, it would silently take over a user's Secret. Watching secretRef Secrets - rejected, it would widen the Secret cache past operator-owned Secrets; backoff retry suffices.
**Links:** docs/specs/operator.md (Reconcile, Cache and RBAC); `.superpowers/sdd/plan-operator/task-3-brief.md`.

## 2026-11-05 — Operator ticket 04: chart parity test, Dragonfly pin, ADR-0012, docs
**Decision:** `internal/operator/parity_test.go` renders `deploy/helm/concord` with `helm template` (release = CR name, `concord.auth.existingSecret=<cr>-token`, replicas, intentTTL) and compares it with the builders: images, ports, env names and secretKeyRef target, probes, security contexts, Service ports/selectors, NetworkPolicy, workload selectors and the shared `app.kubernetes.io` labels (TTL compared as `time.Duration`). It skips when `helm` is not on PATH; the CI Linux gate installs helm v4.3.0 (not Windows). Dragonfly is pinned to `v2.1.0` (image tag verified to exist at docker.dragonflydb.io; `latest` resolved to the same digest) as `operator.DefaultDragonflyImage` (the `--dragonfly-image` default) and the chart's `dragonfly.tag`, with a chart unittest. ADR-0012 records the operator design; CONTEXT.md gains *TeamCoordinator* and *operator*; platform.md's CRD prototype is corrected (port 8080, `Progressing`, ingress/ServiceMonitor deferred); README gains an operator section.
**Parity findings:** one real difference, the Dragonfly object name (`<cr>-dragonfly` in the spec, `<release>-concord-dragonfly` in the chart). The spec decides child names, so builders were not changed; the test maps the chart name onto the spec's and records it as a deliberate delta in ADR-0012. Everything else matched.
**Why:** Two install paths for one unit must not drift; a floating `latest` makes the same CR deploy different Dragonfly versions over time.
**Links:** ADR-0012; docs/specs/operator.md (Testing Decisions); `.superpowers/sdd/plan-operator/task-4-brief.md`.

## 2026-11-05 — Operator PR-1 final-review fixes
**Decision:** `spec.intentTTL` carries a CEL rule `duration(self) > duration('0s')`, so the apiserver rejects unparseable and non-positive TTLs (a malformed value previously failed the whole typed list decode and halted the operator for every team). `Ready=True` now also requires a finished rollout: Deployment `observedGeneration >= generation` and `updatedReplicas == availableReplicas == spec.replicas`, StatefulSet `observedGeneration >= generation`, `readyReplicas == 1` and `updateRevision == currentRevision`; otherwise `Ready=False/Progressing`. Docs: rotating a user-supplied `secretRef` Secret does not roll pods (run `kubectl rollout restart deployment/<cr>-concord`; only the generated token rolls automatically); platform.md no longer claims a finalizer, Ingress or ServiceMonitor for this piece; README quickstart tells the reader to pass `--concord-image`.
**Why:** Final whole-branch review findings C1, I1, I2 and minors 3-4.
**Links:** `.superpowers/sdd/plan-operator/final-review-pr1.md`; docs/specs/operator.md.

## 2026-11-05 — Operator ticket 05: operator image, install chart, `make operator-test`
**Decision:** `deploy/docker/Dockerfile` gains an `operator` target (same distroless base, `/concord-operator`, version via `-X main.version=$VERSION`); the concord image stays the last stage so a plain `docker build` is unchanged. CI's `image` job builds both targets without pushing; the release workflow pushes `ghcr.io/kminhas21/concord-operator` with the same tags and GoReleaser builds the operator binary (linux). `deploy/helm/concord-operator` adds Chart.yaml, ServiceAccount, a ClusterRoleBinding to the controller-gen ClusterRole (referenced by its fixed generated name `concord-operator`, so generated files stay generated), a lease-only leader-election Role/RoleBinding, and a Deployment (`--leader-elect`, `--concord-image`/`--dragonfly-image` from values, probes on the health port). Manager metrics are served on plain HTTP at `:8082` (the `:8443` default implied TLS it does not have); no TLS built. `scripts/lib/rpc.sh` holds the shared RPC helpers (`call`, `assert_auth_rejects`, `assert_version_check`) sourced by both `chart-test.sh` and `operator-test.sh`. `make chart-lint` and the CI chart job cover the operator chart.
**Why:** Prove end to end on kind that a TeamCoordinator becomes a working authenticated unit and disappears on delete; keep one copy of the RPC assertions.
**Alternatives:** Hand-templating the ClusterRole name - rejected, it would fork generated output. A separate copy-only Dockerfile for the operator - rejected, same reasoning as the concord image.
**Links:** ADR-0012; docs/specs/operator.md (Packaging, Testing Decisions); `.superpowers/sdd/plan-operator/task-5-brief.md`.

## 2026-11-05 — Operator PR-2 final-review fixes; piece #4 done
**Decision:** The operator chart's `appVersion` is `0.2.0`, the first release that ships the operator image (v0.1.0 predates it, so `concord-operator:0.1.0` would never exist); bump it in lockstep with release tags. The manager's `--metrics-bind-address` default is `:8082`, matching the chart. `LeaderElectionReleaseOnCancel` is on, so a rollout hands over leadership without waiting out the lease. `make operator-test` asserts every `<cr>-*` child exists before deleting the CR and fails on any kubectl error while polling, so "all gone" can't pass vacuously. Piece #4 shipped in PRs #18 and #19.
**Why:** A default `helm install` must pull a real image; the e2e delete check must prove something.
**Alternatives:** A release.yml check that the tag equals `appVersion` - deferred, one more moving part before the first operator release.
**Links:** ADR-0012; docs/specs/operator.md; PRs #18, #19.

## 2026-12-24 — Intent eviction, bounded shutdown, SSE resume (#32, #33, #36)
**Decision:** (1) `ListIntents` removes an expired actor id through a Lua script that checks both of the actor's record keys again, and reports expiry only for ids it removed. A failed or corrupt read is an error, never an expiry. Registering a predicted footprint again replaces the whole record, actual footprint included. (2) `AsyncEmitter.Close` has one 5s limit for the whole flush and counts every abandoned event as dropped; `Publisher.Close` waits at most 1s for the NATS client. (3) Each SSE message has the id `<stream creation time>-<stream sequence>`, and `Last-Event-ID` selects the events that follow it.
**Why:** A touch that landed between the read and the removal lost its place in the registry. Close waited up to 5s per queued event, so a hung NATS could outlast Kubernetes' 30s grace period. Every browser reconnect showed the whole buffer again.
**Alternatives:** `WATCH`/`MULTI` for the eviction — rejected, it needs a retry loop where the script needs none. A configurable flush limit — rejected, nobody needs to tune it. An id epoch per `event-web` process — rejected, a restart would replay everything; the stream's creation time changes only when the sequence restarts.
**Links:** ADR-0002, ADR-0009; issues #32, #33, #36; docs/specs/observability.md.

## 2026-12-24 — Operator and chart: Secret rights, names, secretRef, image default (#30, #31, #34, #35)
**Decision:** (1) The operator's ClusterRole allows only get, list, watch and create on Secrets. (2) The apiserver rejects a `TeamCoordinator` name that does not start with a letter, has characters other than lowercase letters, digits and `-`, or is longer than 42 characters: `<cr>-dragonfly-<10-digit hash>` is a pod label and must fit 63. (3) A CR with a `secretRef` is requeued every minute, so a rotated Secret rolls the pods and a created one unblocks the unit within that time. This replaces the manual `rollout restart` in the 2026-11-05 PR-1 entry. A Warning Event is sent once per state, not once per retry. (4) The concord chart's `appVersion` is `0.2.0`, like the operator chart's: v0.1.0 never shipped an image.
**Why:** The operator never modifies a Secret, so it should not be able to. A bad name was accepted and then failed forever. A default `helm install` must point at an image that a release publishes.
**Alternatives:** Watching `secretRef` Secrets — rejected, it would widen the Secret cache past the Secrets the operator generated.
**Links:** ADR-0011, ADR-0012; issues #30, #31, #34, #35; docs/specs/operator.md.

## 2026-12-24 — Toolchain, CI and release gate (#27, #28, #29)
**Decision:** (1) `go.mod` declares the Go version (1.26.12) and the workflows read it from there; CI checks that the Dockerfile matches. (2) The codegen tools, helm-unittest and govulncheck are pinned, CI module downloads retry, and Dependabot opens weekly grouped updates. (3) CI fails on a known vulnerability that our code can reach. (4) `release.yml` calls all of `ci.yml` on the tagged commit and requires the tag to be `v` + the `appVersion` of both charts, before anything is published. This builds the check deferred in the 2026-11-05 PR-2 entry. (5) The test Dragonfly runs with two threads.
**Why:** Go 1.26.5 had reachable vulnerabilities. A tag could publish from a commit that failed its tests, or under a version that no chart points at. Dragonfly's default of one thread per core ran out of memory when packages were tested in parallel on a machine with many cores.
**Cost:** A newly published vulnerability turns CI red with no code change, even when no fix exists yet.
**Links:** issues #27, #28, #29; `.github/workflows/`; `scripts/check-release-tag.sh`; `test/dragonfly.go`.

## 2026-12-24 — Hook client: attribution, delegation prompt, time limits, visible warnings (#21–#26)
**Decision:** (1) `ReconcileFileChange` takes `prior_hashes` and `allow_unread`: a read-hash advances only if the actor was current on the file just before the command. (2) The sweep also reconciles files the command created in new directories, files it deleted, and writes of a command that exits non-zero (`PostToolUseFailure`). There is one snapshot per tool call. (3) Path keys fold case before the repo root is stripped. (4) All RPCs of one hook process share 2s, each git call gets 5s, and the sample hooks time out at 15s. (5) Every pre-edit check that fails open also prints a `systemMessage`, which the session shows. (6) `PreToolUse` on `Agent` keeps the delegation prompt and `SubagentStart` takes it, so predicted footprints are registered in real sessions.
**Why:** A formatter run after a human's edit could hide that edit from the version check. The actor was blocked on its own shell writes. A hung daemon stalled every edit. Claude Code hides the stderr of a hook that exits 0, and `SubagentStart` carries no prompt.
**Alternatives:** `git cat-file --batch --filters` to get a clean file's on-disk form — rejected, it reports unfiltered sizes, so its output cannot be split reliably; the client compares the LF and CRLF forms instead. Injecting context at `SubagentStart` — now possible, not built.
**Upgrade:** Update the client and the daemon together, and copy the sample hook settings again.
**Links:** ADR-0005, ADR-0008, ADR-0011 (amendments); issues #21–#26; docs/hooks/settings.sample.json.

## 2026-12-24 — Stop development after platform piece #4
**Decision:** No further features. Platform pieces 5 to 7 (#11, #12, #13) and #42 are closed as not planned. The README says what Claude Code now does itself and what concord still adds.
**Why:** Claude Code 2.1.208 (2026-07-14, before concord's first commit) already lets its Edit tool handle a file that changed after the last read. A run of 2.1.358 with no concord hooks lost no change: it refused same-line edits and whole-file writes, and applied edits to other lines while keeping the other writer's change. What concord's version check adds is a forced re-read, which is too little to justify more infrastructure.
**Alternatives:** Build pieces 5 to 7 anyway — rejected, they add infrastructure around a check few users need. Detect changes that break code in other files — a different product, not an extension of a per-file hash check.
**Links:** README "Should you use it?"; docs/PLATFORM-ROADMAP.md; https://code.claude.com/docs/en/tools-reference#edit-tool-behavior.
