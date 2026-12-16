# Pitfall: The bundle of a shallow clone cannot feed an agent workspace: the fetch walks to a parent that is absent

## Summary
With run_as_user, createAgentWorkspace makes a bundle of the base commit and fetches it into a new repository. For a project clone made with git clone --depth 1 the fetch fails: 'did not send all necessary objects'. git fetch --update-shallow and --depth from a bundle fail too; the base commit id in the shallow file of the workspace before the fetch makes it pass (scratch test, git 2.52). A ticket run fails the same way as the bootstrap command, and the bootstrap cost script under scripts/bench clones shallow.

## Context
12-16: the bootstrap measurement on the founder box (v2.344.0) failed in 2 seconds on a shallow clone, with no spend; a full clone worked. Repair ticket GH-7138.

## Details
With run_as_user, createAgentWorkspace makes a bundle of the base commit and fetches it into a new repository. For a project clone made with git clone --depth 1 the fetch fails: 'did not send all necessary objects'. git fetch --update-shallow and --depth from a bundle fail too; the base commit id in the shallow file of the workspace before the fetch makes it pass (scratch test, git 2.52). A ticket run fails the same way as the bootstrap command, and the bootstrap cost script under scripts/bench clones shallow.

## Recommended Approach
Use a full clone for a project on a host with run_as_user until GH-7138 is released.

## Related
- TASK-690
- TASK-581

---
**Captured**: 2026-12-16
**Confidence**: 90%
**Concepts**: git, deployment
