# 177 — No time limits on a workflow step by default

**Status:** ✅ done (3/3) · **Opened:** 2026-12-13

"Update the workflow related timelimits to be unlimited by default." A step that
declared no limit of its own got one from `defaults:` in `config.yaml`: 60
minutes for an agent, 15 for a command or a check, 24 hours for an answer, 30
minutes for background work. [Task 176](176-unlimited-chat-timeouts.md) had
already taken the same limits off chats.

Conventions for this file are in [the tasks README](README.md).

## What this changes

- **[Task 176](176-unlimited-chat-timeouts.md) decision 1** kept a limit on
  unattended steps — **superseded** in that part. The `chat:` block stays.
- **[Task 133](133-background-work-across-a-result.md) decision 3**, the 30
  minute background wait — **superseded** for steps too.

## Tasks

- [x] **177.1** `defaults:` takes `unlimited` and defaults to it, in config and
  the settings screen. ✓ 2026-12-13
- [x] **177.2** An attempt with no limit records and shows that. ✓ 2026-12-13
- [x] **177.3** The scaffold, the skill, the built-in prompts, spec and
  references. ✓ 2026-12-13

## Decisions

1. **All four keys, background work included**, as in task 176. The cost is
   known: a hung step, an unanswered question or a server the agent left running
   holds a `max_parallel_tasks` slot until a human acts. Someone who runs tasks
   unattended sets a limit, in `config.yaml` or in the workflow.
2. **An existing `config.yaml` is not rewritten.** The generated file writes the
   old numbers out, and the daemon cannot tell those from ones a person chose.
   The configuration reference gives the four commands that clear them.
3. **`timeout_ms` is `-1` for no limit.** `0` already means "not recorded", and
   the longest duration there is would read as 2.5 million hours.
4. **Workflow files keep their limits.** The shipped examples and this
   repository's own workflows chose theirs. The `vincent workflow init` scaffold
   did not choose, so its `timeout: 30m` is now a comment.
5. **`timeout: unlimited` in a workflow is not added.** The fields there override
   a limit with a duration, as before.
6. **The other bounds stay:** retries, `loop.max_iterations`,
   `transcript_max_bytes` and the cost caps.
