# The shell reconcile sweep attributes writes by content delta, not tree dirtiness

The T02 spike closed the Bash hole with a `PostToolUse` `Bash|PowerShell` sweep that ran `git status --porcelain` and called `ReconcileFileChange` for **every** dirty file (ADR-0002, SPEC "Bash-hole mechanism"). `git status` reports the whole working tree, not what the just-run command wrote, so the sweep could not tell an actor's own shell write from a file a **human's editor** had dirtied out of band. It reconciled both — advancing the actor's read-hash onto a change it never made, so the actor's next edit of that file was allowed and silently clobbered the human's uncommitted work. That defeats User Story 3, the top-ranked failure the whole design exists to prevent, whenever a shell command runs between the human's edit and the agent's edit. The spike had claimed this case was "covered, not a gap"; it was not.

## Decision

Attribute a shell command's writes by **content delta across the command**, not by tree dirtiness after it. A `PreToolUse` `Bash|PowerShell` hook snapshots the hashes of every currently-dirty file to a per-actor temp file just before the command runs; the `PostToolUse` sweep re-hashes the dirty tree and reconciles only the paths whose hash **appeared or changed** since the snapshot (`hook.ReconcileTargets`). A file already dirty and left untouched by the command has an equal before/after hash and is excluded, so a foreign out-of-band edit is never reconciled to the acting actor.

- The attribution is a pure function (`internal/hook.ReconcileTargets`), unit-tested at the seam; the snapshot filename is a pure, per-actor, filesystem-safe derivation (`internal/hook.SnapshotName`). Only the git call and temp-file I/O live in the thin client.
- **Correctness-first fallback:** with no snapshot (the `PreToolUse` shell hook was not wired, or git failed at snapshot time) the sweep reconciles **nothing**. The cost is a possible false self-block on the actor's own shell write — an efficiency loss the version check already tolerates — never a clobber.

## Consequences

- T05's goal is preserved: an actor editing a file it rewrote via its own shell command is still not falsely blocked (the file's hash changed during the command, so it is reconciled).
- The hook surface gains a `PreToolUse` `Bash|PowerShell` snapshot; the client is now stateful across a command's two hook spawns (one temp file per actor, deleted on the post sweep). This is a deliberate step away from the fully stateless "dumb client," justified by the correctness hole it closes.
- The residual gap shrinks to a human editing a file **during** the agent's shell command's execution window — far narrower than "any dirty file at post time," and still best-effort as the guarantee permits. Non-git directories remain outside the guarantee, unchanged.
- Added latency: two `git status` runs plus hashing the dirty set per shell command. The dirty set is small and shell calls are not the hot path (budgets: spawn dominates), so this stays a negligible fraction of turn time.

## Amendment (2026-12-24): advance only an actor that was current

Content delta alone still clobbered. An actor reads `foo`, a human edits it, and the actor's formatter then rewrites it: the hash did change during the command, so the sweep advanced the read-hash past a change the actor never read (issue #21).

**Rule.** A shell write advances an actor's read-hash only when the actor was current on the file immediately before the command. The client sends what the file held then (`prior_hashes`); the daemon advances the record only if the stored read-hash is one of them. Otherwise the record stays and the next edit is blocked as stale.

- **Dirty before:** the prior is the snapshot hash.
- **Clean before:** the prior is the committed blob, in LF or CRLF form, because `core.autocrlf` means either can be on disk. The snapshot records HEAD for this.
- **Absent before:** the prior is the empty hash.
- **Never read:** the actor gains a read-hash only when the file was absent or git-clean before (`allow_unread`) and its new content is not that of a file that was dirty before. A move or copy of a file a human changed therefore still has to be read. The same rule makes an actor read its own copy of a dirty file, which costs one read. A file that was already dirty is not reconciled.
- **Commits made by the command** are attributed like any other write. Content that arrives because HEAD moved another way (pull, merge, checkout, reset, rebase) is not: it is someone else's and must be read.
- An unset `prior_hashes` keeps the old unconditional advance, so an older hook client works against a newer daemon, with the old hole. Upgrade the client.

**Remaining gap.** Another writer changing a file **while** the command runs is still attributed to the command, and an ignored file that the command makes visible to git (`git add -f`, a `.gitignore` edit) looks newly created. Uncommitted work can also be hidden when one command moves or copies a dirty file **and** rewrites it, because the hashes no longer match, when the source could not be hashed, or when a dirty file is copied over a file the actor had read and was current on. Content a git command leaves uncommitted without moving HEAD (`git stash pop`, `git merge --no-commit`) counts as the command's own write. Failures in the other direction only cost a re-read: a repository's first commit, a merge or rebase, and files under a checkout filter other than line-ending conversion (LFS, `ident`) are not reconciled.

## Amendment (2026-12-24): the actor's own creations, deletions and failed commands

Three kinds of own shell write were never reconciled and blocked the actor on its own change (issue #22):

- **Files in a new directory.** `git status` collapses an untracked directory to one entry; the scan now lists every untracked file (`-uall`). `.gitignore`d files stay out. Hashing stops after two seconds per scan, so a huge untracked tree costs a re-read, not a stalled shell call.
- **Deletions.** A file the command deleted is reconciled to the empty hash, which `CheckEdit` compares equal to "no file on disk", so the actor may recreate it. A delete by anyone else leaves the read-hash alone and still blocks.
- **Commands that exit non-zero.** Claude Code fires `PostToolUseFailure`, not `PostToolUse`, for those; the same sweep is wired to both.

The snapshot is now one temp file **per tool call**, not per actor, so overlapping commands do not overwrite each other's and one left by a denied command is never picked up (it is removed after a day). A command moved to the background is swept when the tool call returns; what it writes later is not reconciled.
