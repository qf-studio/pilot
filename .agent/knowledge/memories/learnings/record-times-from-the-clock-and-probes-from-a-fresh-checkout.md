# Learning: Read the time from the clock before each record, and bring the checkout to main before the dispatch script

## Summary
Three process faults of 12-16. (1) Time stamps written from memory were up to 30 minutes in the future (15:50Z at 15:20Z); read date -u or the GitHub time of the issue before each status line. (2) The dispatch script for task legs reads the probes from the checkout; a records worktree behind main gives a wrong present or absent, so run git merge --ff-only origin/main in the worktree first. (3) An automatic merge of a records pull request takes the head at the moment of the merge, so a commit pushed later needs a new branch from main.

## Context
12-16: the records of TASK-690 and TASK-689 needed a correction commit; PR 7134 merged without the last pushed commit.

## Details
Three process faults of 12-16. (1) Time stamps written from memory were up to 30 minutes in the future (15:50Z at 15:20Z); read date -u or the GitHub time of the issue before each status line. (2) The dispatch script for task legs reads the probes from the checkout; a records worktree behind main gives a wrong present or absent, so run git merge --ff-only origin/main in the worktree first. (3) An automatic merge of a records pull request takes the head at the moment of the merge, so a commit pushed later needs a new branch from main.

## Recommended Approach
date -u before a record; ff the worktree before a dispatch; read the merged head with gh pr view before a late push.

## Related
- TASK-690

---
**Captured**: 2026-12-16
**Confidence**: 90%
**Concepts**: workflow, context
