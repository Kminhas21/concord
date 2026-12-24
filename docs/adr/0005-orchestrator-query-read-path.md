# Intent is delivered by orchestrator query, not by injecting context at subagent start

Before delegating, the orchestrator queries the intent registry and folds the answer ("who is already doing this") into the delegation prompt. We would have preferred to inject that context automatically at subagent start, but a capability check found that the `SubagentStart` hook does not support `hookSpecificOutput.additionalContext` the way `SessionStart` and `UserPromptSubmit` do — hook-based delivery into a subagent is not possible. This is surprising enough to record: a future reader will ask why the read path runs through the orchestrator instead of a hook, and the answer is a platform limitation, not a preference.

## Amendment (2026-12-24): the platform limitation is gone, the decision stands for now

`SubagentStart` now accepts `hookSpecificOutput.additionalContext` (Claude Code hooks reference; checked against 2.1.358), so hook-based delivery into a subagent has become possible. The orchestrator query stays the read path: injection is not built, and adopting it is a separate decision, since it reaches the subagent only after the work has already been partitioned.

The same check showed that `SubagentStart` carries `agent_id` and `agent_type` but **no prompt**, so the write path never registered a predicted footprint in a real session (issue #23). The prompt is on the `PreToolUse` event of the `Agent` tool, which does not know the agent id yet. The hook client pairs the two: `PreToolUse` stashes the prompt in a temp file (mode 0600), and `SubagentStart` claims the oldest one for the same session, user prompt and agent type, then calls `RegisterPredicted`.

The pairing is a best guess. An unclaimed stash (a denied call) is dropped after two minutes, or as soon as the user sends another prompt; within that window a retry of the same type can pick up the denied call's intent, and siblings of one type can swap. That costs dedup efficiency, never correctness (ADR-0001). A subagent with no matching stash, such as a resumed one, registers nothing.
