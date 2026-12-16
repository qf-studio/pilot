# Learning: Verification and ticket facts go through navigator-research, not hand greps

## Summary
The founder corrected the session two times (12-15 19:35Z, 12-16 09:13Z): verify review findings and collect the code names for a ticket with the navigator-research agent, not with hand grep calls. Keep by hand only state reads (gh, the board) and the dispatch script.

## Context
Sessions of 12-15 and 12-16 (TASK-687, TASK-688). First correction: 'Hey, you can use nav research instead' during a hand check of review findings. Second: 'you are not useing nav research again!' after the names for ticket #7121 came from hand greps.

## Details
The hand lookups were quick but anchored on the session's own reading: the rule of ticket #7107 (a bootstrap row is known by its task id prefix) came from such a narrow lookup and was wrong, because a second code path writes the same id. One research pass that asks 'who else writes or reads this' found it in a minute.

## Recommended Approach
After a code-review verdict: one navigator-research pass verifies the findings on origin/main (or the pull request head) and returns the real names, lines and tests for a repair ticket. Before a ticket goes out: let the same pass check each name in the ticket text. Label a finding 'not verified' until that pass is back.

## Related
- TASK-687
- TASK-688

---
**Captured**: 2026-12-16
**Confidence**: 95%
**Concepts**: workflow, review, planning, context
