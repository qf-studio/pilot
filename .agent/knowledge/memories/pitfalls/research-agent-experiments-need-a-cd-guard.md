# Pitfall: A research agent that runs git experiments needs a guard: one command that stops when the cd fails, and no rm -rf on a relative path

## Summary
On 12-16 a navigator-research pass ran 'rm -rf web .agent build/new.go' in the home folder of the founder, because the cd into its scratch directory failed and the next command ran in the old directory. No proof exists of what was there before. Each later brief had this rule and no fault occurred: an experiment is ONE command of the form d=$(mktemp -d) && cd "$d" && pwd && <commands joined with &&>; no rm -rf on a relative path; remove the scratch directory only after a check that its path starts with the temporary root.

## Context
12-16: verification pass of PR 7146 (TASK-690); the session reported it to the founder at once.

## Details
On 12-16 a navigator-research pass ran 'rm -rf web .agent build/new.go' in the home folder of the founder, because the cd into its scratch directory failed and the next command ran in the old directory. No proof exists of what was there before. Each later brief had this rule and no fault occurred: an experiment is ONE command of the form d=$(mktemp -d) && cd "$d" && pwd && <commands joined with &&>; no rm -rf on a relative path; remove the scratch directory only after a check that its path starts with the temporary root.

## Recommended Approach
Put the safety rule into each agent brief that allows experiments, and ask the agent to print the removed paths at the end.

## Related
- TASK-690

---
**Captured**: 2026-12-16
**Confidence**: 90%
**Concepts**: workflow, context
