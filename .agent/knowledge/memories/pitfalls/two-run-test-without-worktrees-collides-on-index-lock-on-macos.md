# Pitfall: A test that starts two runs in one clone with worktree isolation off fails on macOS with index.lock and passes on Linux

## Summary
TestProcessQueue_TwoSlots_FreeRowBehindAConflictStarts failed 5 of 5 times on the laptop and blocked the pre-push gate of the tag v2.344.0, also on the code of v2.343.1; CI on Linux was green. Its helpers built the runner with UseWorktree false and a run limit of two, so two runs created a branch in one clone at the same moment. Repair GH-7131: the helpers use worktree isolation. The same collision is a known limit of production with use_worktree false and a run limit above one (founder 12-16: no ticket).

## Context
12-16: release of v2.344.0; the tag push went past the gate with the founder's word after the fault was shown on the released code too.

## Details
TestProcessQueue_TwoSlots_FreeRowBehindAConflictStarts failed 5 of 5 times on the laptop and blocked the pre-push gate of the tag v2.344.0, also on the code of v2.343.1; CI on Linux was green. Its helpers built the runner with UseWorktree false and a run limit of two, so two runs created a branch in one clone at the same moment. Repair GH-7131: the helpers use worktree isolation. The same collision is a known limit of production with use_worktree false and a run limit above one (founder 12-16: no ticket).

## Recommended Approach
A red pre-push gate with green CI: run the failed test alone on the last release tag before the tag push, to tell a host fault from a regression. Tests of parallel runs use the production default (worktrees).

## Related
- TASK-689
- TASK-664

---
**Captured**: 2026-12-16
**Confidence**: 90%
**Concepts**: testing, git
