# Pitfall: A count of runs must name a source that sees each caller of Execute: the drain checker of the self-upgrade does not

## Summary
The ticket for runs_in_progress (GH-7137) named the drain checker of the self-upgrade as the source and said 'count each id one time'. Both were wrong: a chat or Telegram task on a daemon with no dashboard is in no dispatcher worker, and a task id is not unique across projects. The repair (GH-7142) counts the rows with the status running in the store. For a hold, a number that is too low is the dangerous direction.

## Context
12-16: session review of PR 7140, verified by one research pass; the fault came from the ticket text of the planning session, not from the executor.

## Details
The ticket for runs_in_progress (GH-7137) named the drain checker of the self-upgrade as the source and said 'count each id one time'. Both were wrong: a chat or Telegram task on a daemon with no dashboard is in no dispatcher worker, and a task id is not unique across projects. The repair (GH-7142) counts the rows with the status running in the store. For a hold, a number that is too low is the dangerous direction.

## Recommended Approach
Before a ticket names the source of a count or a guard: list each path that starts a run (the dispatcher, the comms handler, the direct fallback, the bootstrap, the gateway orchestrator) and check that the source sees each one. Say in the ticket which direction of error is safe.

## Related
- TASK-690

---
**Captured**: 2026-12-16
**Confidence**: 90%
**Concepts**: api, workflow, testing
