# Learning: The autopilot merges a pull request of Pilot when its checks pass: a draft is the hold for a session review

## Summary
On 12-16 PR 7146 and PR 7154 merged before or without the session review; the checks take about 20 minutes and a review with its verification pass takes longer. The autopilot never merges a draft and treats it as a normal state (the rule of GH-5263 in the merge stage of the autopilot controller). Hold: gh pr ready <PR> --undo at once after the pull request opens; gh pr ready <PR> and a merge after the review. A watch that sets drafts must stay active until each ticket has its pull request: a watch that ends at its first event left a gap while the session waited two hours in a question dialog.

## Context
12-16, TASK-690: the founder chose 'hold until the review ends' and later 'lighter': the session reads the review of Pilot first and reviews only product code that a console gate or a release depends on.

## Details
On 12-16 PR 7146 and PR 7154 merged before or without the session review; the checks take about 20 minutes and a review with its verification pass takes longer. The autopilot never merges a draft and treats it as a normal state (the rule of GH-5263 in the merge stage of the autopilot controller). Hold: gh pr ready <PR> --undo at once after the pull request opens; gh pr ready <PR> and a merge after the review. A watch that sets drafts must stay active until each ticket has its pull request: a watch that ends at its first event left a gap while the session waited two hours in a question dialog.

## Recommended Approach
Start one watch script per dispatch that drafts each new pull request of the listed tickets and ends only when each has one. Do not ask a blocking question while a pull request can open without a watch.

## Related
- TASK-690

---
**Captured**: 2026-12-16
**Confidence**: 90%
**Concepts**: workflow, testing
