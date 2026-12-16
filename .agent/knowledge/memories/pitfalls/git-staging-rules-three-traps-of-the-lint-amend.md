# Pitfall: Three git traps that the lint amend tickets hit: a path list with a staged deletion, no-renames with an added-files filter, and the base branch from the remote default

## Summary
(1) git add -- <path> exits 128 for a path that is only deleted in the index (git rm): a path list from git status cannot replace git add -A. (2) git diff --cached --diff-filter=A --no-renames lists the target of a move as an added path; a reset of that path leaves a bare deletion in the commit; use -M so a move is not an added path. (3) GetDefaultBranch gives the default branch of the remote and keeps only the last part of a name with a slash; the base branch of a task comes from default_branch or branch_from of the project config (task.BaseBranch), and detectOriginDefaultBranch keeps slashes. Each trap came from a ticket text of the planning session, not from the executor.

## Context
12-16, TASK-690: GH-7136 (merged with regressions), GH-7147 with GH-7155, GH-7143 (draft closed) with GH-7156.

## Details
(1) git add -- <path> exits 128 for a path that is only deleted in the index (git rm): a path list from git status cannot replace git add -A. (2) git diff --cached --diff-filter=A --no-renames lists the target of a move as an added path; a reset of that path leaves a bare deletion in the commit; use -M so a move is not an added path. (3) GetDefaultBranch gives the default branch of the remote and keeps only the last part of a name with a slash; the base branch of a task comes from default_branch or branch_from of the project config (task.BaseBranch), and detectOriginDefaultBranch keeps slashes. Each trap came from a ticket text of the planning session, not from the executor.

## Recommended Approach
For a ticket that names a git command: run the command in a scratch repository for a staged deletion, a move, a path with a space, and a configured base branch BEFORE the dispatch. Compare the new form with the behaviour before the change, not only with the fault that the ticket repairs.

## Related
- TASK-690

---
**Captured**: 2026-12-16
**Confidence**: 90%
**Concepts**: git, testing
