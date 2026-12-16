# Pitfall: With run_as_user the pre-PR review of Pilot has no repository: the review checkout fails and the fall-back is silent

## Summary
The pre-PR review is the post-merge reviewer with the pre-merge flag; it has a read-only checkout mode (Read, Grep, Glob, 40 turns). On a host with run_as_user the agent user owns the review worktree and the daemon user cannot write its settings file ('permission denied'), so each review reads the diff only. The only sign is the Warn line 'post-merge review: checkout unavailable, reviewing the diff only' in the daemon log; the pull request body shows a normal verdict. On 12-16 seven reviews approved changes of which five had a real fault in a caller outside the diff.

## Context
12-16: the founder asked why the session repeats the reviews of the model in Pilot. Repair ticket GH-7157.

## Details
The pre-PR review is the post-merge reviewer with the pre-merge flag; it has a read-only checkout mode (Read, Grep, Glob, 40 turns). On a host with run_as_user the agent user owns the review worktree and the daemon user cannot write its settings file ('permission denied'), so each review reads the diff only. The only sign is the Warn line 'post-merge review: checkout unavailable, reviewing the diff only' in the daemon log; the pull request body shows a normal verdict. On 12-16 seven reviews approved changes of which five had a real fault in a caller outside the diff.

## Recommended Approach
Until GH-7157 is released, do not trust an APPROVE of the pre-PR review on a host with run_as_user for a change whose risk is in callers outside the diff. Check the daemon log for the Warn line.

## Related
- TASK-691
- TASK-690

---
**Captured**: 2026-12-16
**Confidence**: 90%
**Concepts**: testing, deployment, workflow
