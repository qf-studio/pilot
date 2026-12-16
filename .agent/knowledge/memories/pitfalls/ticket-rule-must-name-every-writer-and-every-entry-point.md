# Pitfall: A ticket rule must name every writer of the data and every entry point of the behaviour

## Summary
In the review rounds of 12-15 and 12-16, most 'important' faults of the merged pull requests came from the ticket text, not from the executor: a rule that knew a bootstrap row by the task id prefix (a second code path writes the same id), a hold of the self-upgrade that did not cover the upgrade call, a status text 'a resume call is necessary' for owners that a resume call cannot end, a claim flag that only one of four request sources set.

## Context
TASK-687 (#7107, PR 7115, removed by #7121) and TASK-688 (#7111, #7112, #7120). The executor built what each ticket said.

## Details
Each fault had the same shape: the ticket described one path (the CLI bootstrap, the loop, the operator owner, the control call) and was silent or wrong about the other paths that share the same data or the same function.

## Recommended Approach
Before a ticket states a rule, ask research two questions and put the answers into the ticket: (1) who else writes or reads the row, flag or channel that the rule keys on; (2) which entry points reach the behaviour (for the upgrade: the version checker, the dashboard key, the ticker, the control route). Write one acceptance line for each of them. When a design needs a link between two processes, prefer to remove the cause (the upgrade waits) over an exemption at the place of the effect.

## Related
- TASK-687
- TASK-688

---
**Captured**: 2026-12-16
**Confidence**: 90%
**Concepts**: planning, workflow, review, self-upgrade
