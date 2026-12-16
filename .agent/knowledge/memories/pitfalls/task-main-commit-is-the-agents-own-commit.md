# Pitfall: The main commit of a task is the agent's own commit: the engine staging rule covers only two side paths

## Summary
GitOperations.Commit (the selective add with defaultExcludeDirs) has only two callers, git_freshness.go and review_hygiene.go. The agent session makes the main commit of a task with its own git commands, and the hand-over packs its commits with no path filter. A claim 'the commit path keeps X out' is false until each writer is checked; a guard for every writer sits at the git level of the workspace (info/exclude), not in one Go function.

## Context
12-16: this session told the console session that the normal commit path keeps the Navigator folder out of a pull request; a research pass for TASK-690 showed the opposite one hour later.

## Details
GitOperations.Commit (the selective add with defaultExcludeDirs) has only two callers, git_freshness.go and review_hygiene.go. The agent session makes the main commit of a task with its own git commands, and the hand-over packs its commits with no path filter. A claim 'the commit path keeps X out' is false until each writer is checked; a guard for every writer sits at the git level of the workspace (info/exclude), not in one Go function.

## Recommended Approach
Before a claim or a ticket about what enters a commit: list the callers of the function, and ask who else runs git add in the workspace (the agent, the lint amend, a fix run). Put the guard where each writer passes.

## Related
- TASK-690

---
**Captured**: 2026-12-16
**Confidence**: 90%
**Concepts**: git, workflow, context
