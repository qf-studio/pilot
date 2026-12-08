# Roadmap: Plane integration — it works with a current Plane server, then it is robust, then it routes

**Source plan**: `.agent/tasks/TASK-658-plane-integration-works-with-current-plane.md`
**Owner**: founder · **Created**: 2026-11-25 · **Status**: 2026-12-08 — **the founder decided to repair the webhook path now; two tickets are dispatched (rows 2.3 and 3.2), one needs a design (row 2.4).** The poll path is complete. Before: 2026-12-07 — **no work until the founder names a date (founder, 12-04); check date 12-08.** Each ticket of the plan is released; the one open point is a run against a live Plane server, which needs a server and an API key from the founder. Earlier: 2026-11-30 09:24Z — milestones 1 to 3 and the two items of milestone 4 are released (Pilot v2.329.0, on the founder box); the second run after a closed pull request (PR#6780, SDK v0.39.6 pinned) and the link on a fix pull request (PR#6792) are released in v2.330.0 (11-30 15:05Z, on the founder box); open: the webhook routing for several projects (no user today), a run against a live Plane server (never made; Plane is off on the founder box)
**Why**: an outside user ran Pilot with Plane on 2026-11-18 and Pilot took no ticket. The research of 2026-11-25 found the cause and six more gaps.

## Status Legend

| Symbol | Meaning |
|--------|---------|
| ✅ | Done / merged |
| 🚀 | Dispatched to Pilot, in queue or in flight |
| 🎫 | Ticket written, not dispatched |
| ⏳ | Blocked — waits for an earlier row |
| 📋 | Planned, no ticket yet |

## The goal in one paragraph

A user with a current Plane server sets an API key, a workspace, the project IDs and a label named `pilot`. Each ticket with that label is picked up, by polling and by webhook. One broken ticket or a second page of tickets does not stop the intake. A ticket of each Plane project goes to its own repository. The documentation page says what the code does.

## Milestone 1 — Tickets from a current Plane server are picked up

| # | Item | Status | Where | Ticket |
|---|------|--------|-------|--------|
| 1.1 | The SDK accepts the priority as text (`none`, `urgent`, `high`, `medium`, `low`), as the Plane API sends it | ✅ merged 2026-11-25 16:05Z (outside pull request, reviewed, CI green) | studio-sdk | studio-sdk PR 160 |
| 1.2 | One work item that does not decode is skipped with a Warn; the page is not lost | ✅ merged 11-26 15:23Z (PR 165; follow-up studio-sdk#166, PR 168) | studio-sdk | [studio-sdk#163](https://github.com/qf-studio/studio-sdk/issues/163) |
| 1.3 | The work item list follows the cursor; each page is read | ✅ merged 11-26 15:30Z (PR 167) | studio-sdk | [studio-sdk#164](https://github.com/qf-studio/studio-sdk/issues/164) |
| 1.4 | An SDK release holds 1.1 to 1.3 | ✅ v0.39.2, 11-26 17:17Z (cut by hand on the founder's word) | studio-sdk | operator step |
| 1.5 | Pilot pins that SDK release; a test runs the poller against a fake Plane server with a text priority and sees one dispatched task | ✅ merged 11-26 17:52Z (PR#6723) | pilot | [#6722](https://github.com/qf-studio/pilot/issues/6722) |

**Exit**: the test of 1.5 passes on main, and a Pilot release holds it.

## Milestone 2 — The webhook path and the documentation

| # | Item | Status | Where | Ticket |
|---|------|--------|-------|--------|
| 2.1 | The webhook accepts the Pilot label by its name (today it compares the name with label IDs and never matches) | ✅ merged 11-26 15:40Z (PR#6714) | pilot | [#6705](https://github.com/qf-studio/pilot/issues/6705) |
| 2.2 | The Plane documentation page matches the code (task ID, webhook events, the label precondition) | ✅ merged 11-26 16:02Z (PR#6715; follow-up #6716, PR#6718) | pilot | [#6706](https://github.com/qf-studio/pilot/issues/6706) |
| 2.3 | A work item from the webhook carries its description and its priority into the plan (today only the title) | ✅ merged 12-08 14:22Z (PR#6948); v2.336.0 | pilot | [#6946](https://github.com/qf-studio/pilot/issues/6946) |
| 2.4 | The webhook does not start a work item again that was already processed (an edit of the item; polling and webhooks together) | 📋 design first: the webhook path cannot read the record of processed work items | pilot | — |
| 2.3 | The unused internal Plane client, poller and notifier are removed | ✅ merged 11-26 17:14Z (PR#6721) | pilot | [#6719](https://github.com/qf-studio/pilot/issues/6719) |

**Exit**: a webhook event with the default config starts a task in a test; the page is correct.

## Milestone 3 — Several Plane projects

| # | Item | Status | Where | Ticket |
|---|------|--------|-------|--------|
| 3.1 | A project entry of the config can name its Plane project ID; the poller routes each ticket to that repository | ✅ merged 11-26 16:34Z (PR#6717); on the poll path it needs a label lookup for each project in the SDK poller ([studio-sdk#169](https://github.com/qf-studio/studio-sdk/issues/169), merged 11-26 17:04Z; follow-up [studio-sdk#171](https://github.com/qf-studio/studio-sdk/issues/171) merged 17:16Z; both in the SDK release v0.39.2) | pilot | [#6707](https://github.com/qf-studio/pilot/issues/6707) |
| 3.2 | The same routing for the webhook path | ✅ merged 12-08 14:25Z (PR#6950; follow-up #6951, PR#6952); v2.336.0 | pilot | [#6945](https://github.com/qf-studio/pilot/issues/6945) |

## Milestone 4 — Behaviour that needs a founder decision first

| # | Item | Status | Proposal |
|---|------|--------|----------|
| 4.1 | The ticket is set to done at the merge, not when the pull request opens | ✅ decided and released in v2.329.0 (issue 6751 → PR#6760; see TASK-658) | At the pull request: keep the state, add the label `pilot-done` only at the merge, and move the ticket to the completed state at the merge. It needs a hook at the merge for tasks that come from Plane, and a trace of the pull request lifecycle for that task family first (the pitfall of PR#4992). |
| 4.2 | One comment for each event in Plane | ✅ decided and released in v2.329.0 (see TASK-658) | Today three places can write after a success: the task handler (result comment), the SDK poller (pull request comment, with a duplicate guard) and the notifier (pull request link). Proposal: one "started" comment and one result comment that holds the pull request link; the other two writers are removed. Verify the three writers with a fake server before the ticket. |
| 4.3 | A pull request that closes with no merge opens the work item for a second run by a person | ✅ merged 11-30 09:24Z ([#6779](https://github.com/qf-studio/pilot/issues/6779) → PR#6780; SDK part studio-sdk#193 → PR#194, v0.39.6); founder decision 11-30 | The done label and the trigger label come off, the processed mark is cleared, one comment says how to run it again (add the trigger label). The work item keeps its state. A second run after a failed run is not part of it. |
| 4.4 | The pull request of a fix ticket keeps the link to the work item, so its merge completes the work item | ✅ merged 11-30 11:48Z ([#6791](https://github.com/qf-studio/pilot/issues/6791) → PR#6792) | After a failed CI or a review that asks for changes, autopilot closes the pull request and a fix ticket opens a new one. The state store keeps the link for each fix ticket; the new pull request gets it at its registration. |

## Not on this roadmap

- A code host other than GitHub or GitLab for Plane users (the Forgejo request; see the research report of 2026-11-25).
- A write of the priority from Pilot to Plane.

## Facts that the tickets rest on

- Plane API (developers.plane.so, read 2026-11-25): `priority` is a string; the header is `X-API-Key`; 60 requests each minute for each key; lists page at 100 with `next_cursor` and `next_page_results`.
- Polling, state changes and comments use the SDK (`cmd/pilot/poller_plane.go`); the internal adapter is live only for the config type and the webhook handler.
- Pull request 6510 (merged 2026-11-25) changed the internal type; it does not change the polling path.
- There is no Plane server for a live test. The proof is a test against a fake server that answers as the documentation says; the outside user can confirm on a real server.

## Log

- 2026-11-25: research, plan TASK-658, this roadmap; founder: "plan to tickets all that, create a roadmap, run it"; SDK pull request 160 merged 16:05Z; then founder: "create tickets, do not dispatch them" — five tickets filed 16:27Z with no label `pilot`.
- 2026-11-26 15:16Z: founder: "let's ship the Plane roadmap" — the label `pilot` added to studio-sdk#163 and #164 and to pilot #6705, #6706 and #6707 (#164 waits for #163 by its Depends-on line).
- 2026-11-26 17:52Z: the pin ticket #6722 merged (PR#6723); each ticket of milestones 1 to 3 is merged and reviewed. Next: a Pilot release that holds them; the two founder decisions of milestone 4; a check against a live Plane server.
- 2026-11-26 17:18Z: studio-sdk#171 merged (17:16Z); the SDK release v0.39.2 cut by hand (17:17Z, on the founder's word); #6719 merged (17:14Z); the pin ticket [#6722](https://github.com/qf-studio/pilot/issues/6722) dispatched.
- 2026-11-26 17:08Z: studio-sdk#169 merged (SDK pull request 170, 17:04Z); follow-up [studio-sdk#171](https://github.com/qf-studio/studio-sdk/issues/171) dispatched from the reviews (the daemon's own follow-up was skipped by its daily cap); the SDK release waits for it.
- 2026-11-26 16:54Z: founder: "go labels and release updates in sdk" — [studio-sdk#169](https://github.com/qf-studio/studio-sdk/issues/169) dispatched (the SDK poller looks up the labels for each Plane project; the condition for 3.1 on the poll path); the SDK release follows its merge, then the pin ticket (1.5).
- 2026-11-26 16:45Z: the five tickets are merged (15:23Z to 16:34Z), each reviewed after its merge; the removal ticket #6719 is dispatched. Found: the SDK poller uses the label IDs of the first project for each project, so a second Plane project is not picked up on the poll path (founder decision open).
