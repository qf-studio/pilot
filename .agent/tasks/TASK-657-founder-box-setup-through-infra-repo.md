# TASK-657: Founder box set-up through the infra repository — host script run for the agent user, GitHub App credentials

**Status**: ⏸ **PARKED 12-22 08:20Z (founder decision 12-21).** The box runs with `run_as_user` for each project since 11-26. Left for a later start: the review of the infra owner, the box image (the wheel group and the sudo line, `bun` and `pnpm`, Chromium), an SOP for the agent user, and the daemon user in the `docker` group. The GitHub App steps wait for the Pilot Cloud plan. Before: 📅 **Check date 2026-12-08 (founder go, 12-04):** on that day the session brings one line of state, and the founder gives a go, a new date or a park. Open until then: the GitHub App by the founder and the steps of the infrastructure owner. Before: ⏸ **State 2026-12-04: no work until the founder names a date** (founder, 12-04). The open steps need a person: the review and the window of the infrastructure owner (step 4), the GitHub App by the founder (step 6), the Parameter Store path (step 7). New side tracks from the close of TASK-651: the SOP for the agent user, and the daemon user in the group docker. Before: ✅ **Update 2026-11-30 08:41Z: founder decision — no read token for the agent user now** (TASK-662, archived; a run in a private repository is proven without one). Step 12 of this task is closed by it. **Update 2026-11-27 18:21Z: a run as the agent user in a PRIVATE repository is proven** — a real ticket of a private project of the box ran on 11-27 from 15:42Z to a merged pull request at 16:12Z with no Warn or Error of the option and three passed gates; 26 runs since 11-26 (25 public, 1 private). The record is in TASK-662. Statements below that say "not proven" were true until that run. Step 12 of this task is answered by TASK-662; the open point there is the founder's choice on a read token (recommendation: none). **State 2026-11-27 14:02Z: the infrastructure owner answered each open point (Slack, 11-27 10:47Z).** (1) The review of the five merged pull requests of the infra repository is in work; the workflow, the send script, the hash and the tests have no finding so far; the host script is not read yet. (2) Chromium for the box image: agreed, only the system libraries. (3) The infra repository stays with its owner: on the owner's request it is OUT of the daemon config again (config block removed 10:59Z with a backup; full restart 11:03Z with no active task; 13 projects; no log line for the repository and no Error line since the start), and the old ticket infra#23 is on hold with no `pilot` label. The infrastructure of the SaaS product moves later into a repository that the founder manages. (4) A new rule of the owner for each box, accepted by the founder: people come in with their own AWS user; the daemon runs as a service user that holds the keys; the agent runs as a second service user with no keys. The founder box misses the second point (the daemon runs as the default user of the image); the move comes with the box image. The host set-up script goes into the box image and into the customer image. (5) Leftovers on the box: 5,661 directories of Go test runs older than 24 hours were removed from the temporary directory at 10:59Z (8,107 entries before, 2,446 after). About 1,280 worktree directories of the old ticket GH-5399 stay until a check shows that the daemon does not read them. The tests of Pilot leave about 70 directories each day; a ticket for the cause is not written yet. (6) GitHub App (steps 6 to 9): the founder confirmed the decision of 11-24 again on 11-27: Pilot in the terminal needs no GitHub App, and no App key goes onto the founder box; the App belongs to the Pilot Cloud plan of the console repository. Steps 6 to 9 and 12 stay open only as a dependency on that plan. The owner named a Parameter Store path for a key of the founder box; it is NOT to be used for the key of the Pilot Cloud App (the sandbox pool shares the role of the box and can read the path). **State 2026-11-26 09:11Z: the option `run_as_user` is ON for all projects since the restart of 09:10Z (founder: "on"; v2.327.2; details in TASK-651).** **State 2026-11-25 09:57Z: nothing is in work; the test ticket's pull request PR#6699 merged 11-24 22:26Z after green CI, so one ticket went the full way (session, commit, gates, push, pull request, CI, merge) with the agent as a second Unix user. The box runs v2.327.1 with the option off; the queue is empty; the infrastructure owner has not answered yet (ten Slack messages).** State of 2026-11-24 22:10Z: the agent isolation works end to end on the founder box.** **The first full run with `run_as_user` on a Linux host passed, 11-24 21:56Z to 22:06Z (ticket [#6698](https://github.com/qf-studio/pilot/issues/6698), 9 minutes 28 seconds, daemon v2.327.1):** the workspace made by the agent user; the agent session and its commit as the agent user (1 minute 14 seconds); the three quality gates as the agent user, all passed (7 minutes 36 seconds); the pre-PR review; the hand-over, the push and the pull request PR#6699 by the daemon user; the workspace removed after the run; no process of the agent user left. One expected Warn line: no GitHub read token for the agent (no App). How it came: the fix F1 (PR#6696, merged 20:56Z) put the askpass helper into a private directory; the session cut the release v2.327.1 by a tag push at 21:29Z on the founder's word (main CI green first; the pre-push hook took 15 minutes); the box ran it at 21:37Z. Second test window 21:39Z to 22:09Z (30 minutes, option off again, config without the four lines, daemon healthy). In it: the re-arm of the first test ticket #6693 by a label change did NOT start a run ("dispatch claim lost": a ticket parked at the retry cap of five does not start from a new label), seen at the 16-minute check; a fresh ticket with the same text was filed by hand and ran at once; #6693 is closed as replaced. **The option is OFF.** **Correction of 11-25 10:50Z (read from the code after a question of the founder): the records of 11-23 and 11-24 said that a private repository fails with the option on because the agent has no GitHub credential. That was not verified, and the code says otherwise.** The daemon fills each agent workspace itself: a git bundle of the base commit from its own repository, piped to the agent user (transportWorkspaceBase, `internal/executor/agent_workspace.go`); the agent never fetches the repository from GitHub. The daemon also takes the commit back, pushes it and opens the pull request with its own credential. With no read token the run goes on and logs one Warn line (startRunAgentTokenFile, `internal/executor/agent_token.go`). So a GitHub App is NOT a condition for the option. Without it the agent only lacks `gh` (for example a read of an issue or a pull request from inside the session) and a fetch from GitHub inside the session; a quality gate that downloads a private dependency from GitHub as the agent user fails too (not checked for each project; the Go and package caches of the agent user are its own and start empty). The option is still off on the box: to turn it on for all projects is a founder decision, with a watch on the first run of each project. **Open:** the review of the infra pull requests by the infrastructure owner (no answer to nine Slack messages yet); the same host state in the box image; candidates for a follow-up from PR#6696 (other names below the shared temporary directory in the worktree code); test directories of the agent user below /tmp and 1.6 GB of caches below the agent root; the old ticket 23 of the infra repository is parked after a run with no change. History of the day: first window — v2.327.0 (with PR#6684) reached the box at 15:14Z. Option on and full restart at 15:15Z: **the start check passed on a real Linux host.** Test ticket T1 [#6693](https://github.com/qf-studio/pilot/issues/6693), taken 15:18Z: the workspace was made by the agent user (a bundle, then a clone below the workspace root), the agent session ran as `pilot-agent` (seen in the process list, with `go test` below it), the agent made its commit in 2 minutes, and the quality gates ran as the agent user. **The test gate failed** (`make test-changed`, package `internal/executor`, 19 failed tests, each attempt): the askpass helper of git is written to one fixed name in the shared temporary directory (`pilot-git-askpass.sh`, function gitAskpassHelperPath); the daemon user owns that file on the box, so the tests, run by the agent user, cannot write it ("permission denied"; found by a run of the package tests as the agent user in a kept workspace). The push and the pull request by the daemon were not reached. **Session error:** the window was planned for 30 minutes and stayed open until 20:05Z (4 hours 49 minutes): the watcher waited for "closed or parked" with no time limit, and the daemon ran six attempts before it parked the ticket. Only T1 ran in that time; no ticket of another repository started. 20:05Z: option off, restart, config byte-identical to the backup. 20:25Z: the six kept workspaces removed on the founder's word (each held the one test commit). Left on the box: test directories of the agent user below /tmp and its caches (1.6 GB below the agent root). **Next:** F1 merged → tag for the next patch release → the box upgrades itself → the test window again with a hard limit of 30 minutes (re-arm T1: remove and add the label `pilot`). Earlier on 11-24: `golangci-lint` copied to /usr/local/bin (14:35Z); a first try of the option at 14:36Z failed at the start check because the box still ran v2.326.0, rolled back in 80 seconds (mem-335). **Founder decisions 11-24:** the GitHub App for the agent comes through the Pilot Cloud work (its own session), so no private App for the founder box, and the option stays off for private repositories until that path exists; the Chromium answer to the infrastructure owner is "the Playwright way" (sent); the old ticket 23 of the infra repository runs again (label `pilot` back at 14:38Z). ⏳ **Host set-up state of 2026-11-24 12:27Z: the host set-up of the agent user is applied on the founder box (TASK-651 step O4), on the founder's word "run the changes", ahead of the review of the infrastructure owner.** Workflow runs of the infra repository, 11-24 12:22Z to 12:26Z, each after a check for no active task: remove-wheel (run 45392953868, exit 0) → apply (45393076556, exit 1 as planned: the modes record written, the stop at the eight open directories, each later step skipped) → close-daemon-dirs (45393197548, exit 0, eight chmod commands) → dry-run (45393340885, exit 0) → apply (45393441133, exit 0, each step done). Checked on the box after it (read-only, through SSM): user `pilot-agent` (uid 992), group `pilot` (gid 991) with the daemon user as a member; the daemon user has no general sudo (`sudo -n true` fails) and can run commands as the agent user; the chain PILOT_AGENT_EGRESS is in place for IPv4 and IPv6 and its unit is enabled; the data directory is at mode 711 and the seven entries have no bit for others; the agent root has `home` (750) and `workspaces` (2770). The cloud-init sudoers step was skipped (nothing left to comment out). The daemon was not restarted and its config is unchanged: the option is still off. This is the first run of the host script on a real Linux host. The infrastructure owner has the full report in Slack (five messages on 11-23 and 11-24, no answer yet); the undo mode and the modes record are ready. Phase 1 legs: PR 28, 29, 30, 32, 34 of the infra repository, each read by the session. The old ticket 23 there (AMI refresh) has no label `pilot` until the founder decides. **GitHub App (phase 2): decided 11-24 — through Pilot Cloud; see "Which GitHub App" in phase 2.**
**Created**: 2026-11-23
**Assignee**: Pilot for each leg; the founder for each step that needs the live box, AWS credentials or org owner rights; the infrastructure owner reviews each pull request in the infra repository.

---

## Context

**Problem**:
TASK-651 put each code change for `run_as_user` on main (last: PR#6684, 11-23). The host is not prepared: no agent user, no group, no firewall rules, no sudo rule, and the agent user has no GitHub credential. The steps O2, O3 and O4 of TASK-651 are changes of the box. The rule of the infrastructure owner (11-17, accepted by the founder): no change of the box by hand while Pilot runs on it; a box change goes into the infra repository `qf-studio/aws-infrastructure-pilot`, with a review, and runs in a window with no active task.

The infrastructure owner answered on 11-18 how the host script comes: a pull request against the infra repository, the script in a directory for the founder box, the removal of the daemon user from the group wheel as the first step, run through SSM by a workflow on demand, a dry run first, then the real run.

**Goal**:
The founder box is ready for agent sessions under a second Unix user. The host set-up script runs on the box through a workflow of the infra repository. The daemon gets its GitHub credential from a GitHub App, and the agent gets a read-only token for each run. Then the option is turned on and the first run proves the work on Linux.

---

## Known Pitfalls & Patterns

- **PITFALL** (mem-300, TASK-651): never ask an executor ticket to read or change the live box. → Each leg here writes files in a repository; each run on the box is an operator step.
- **PITFALL** (`box-start-script-exec-kills-tmux-on-stop`): the start script ends in an exec of the daemon; a stop ends the tmux server. → The restart after the set-up is stop, check, a new tmux session (the pilot-aws skill).
- **PITFALL** (`ssm-runs-as-root-cli-reads-empty-ledger`): an SSM command runs as root. → Good for the host script (it needs root); each daemon step uses the login of the daemon user.
- **PITFALL** (pilot-aws skill): a multi-line command with escapes does not survive the SSM JSON. → The workflow sends short commands; the wrapper travels as base64, the large script is fetched on the box and checked by its hash.
- **PITFALL** (`config-env-expansion-eats-dollar-vars-in-commands`): the config loader expands `$` names. → Phase 2 uses `${VAR}` references only where the loader expects them.
- **LEARNING** (`operator-issue-bodies-must-pass-base-presence-check-before-filing`): a backticked path that is not on the main branch of the target repository parks the ticket. → New files are named in plain text in each leg.
- **PITFALL** (mem-334): a record that says "no answer" must come after a search of the message channel.
- **DECISION** (mem-333, founder 11-23): no draft holds; the daemon merges, a review comes after the merge.

---

## Acceptance Criteria

- [ ] The infra repository holds a copy of the host script that is byte-identical to the Pilot commit 7697fcb2 (SHA-256 `f7d052de9cb809156408ea19303314137ce6f10b386312fceb42f2b2f7a1b91e`), a wrapper, and a workflow on demand with the modes dry run, wheel removal and apply.
- [ ] A dry run on the box exits 0 after the wheel removal, and the infrastructure owner has seen its output.
- [ ] The apply run exits 0; the script prints the four `run_as_` config values.
- [ ] The daemon log shows the GitHub App as the token source, and a poll and an autopilot action pass after the one-hour token boundary.
- [ ] One ticket runs with `run_as_user` set: the agent processes belong to the agent user, the quality gates pass, the pull request opens.
- [ ] Each step has a tested way back: the undo mode of the script, the option cleared, the personal token restored.

---

## Route

### Phase 1: The host script runs through the infra repository
- [x] 1. The infra repository gets a copy of the host set-up script, pinned by a hash, and the lint covers the new directory (qf-studio/aws-infrastructure-pilot#25)
- [x] 2. A wrapper removes the daemon user from the group wheel and then starts the script (qf-studio/aws-infrastructure-pilot#26, needs 1)
- [x] 3. A workflow on demand sends the wrapper to the box through SSM, with a dry run mode (qf-studio/aws-infrastructure-pilot#27, needs 2)
- [x] 13. A wrapper mode runs the chmod lines that the host script prints for the open directories of the daemon (qf-studio/aws-infrastructure-pilot#33, needs 3)
- [ ] 4. The infrastructure owner reviews the merged pull requests and gives a window (operator, needs 3) — 11-27: the review is in work, no finding so far
- [x] 5. On the box, in a window with no active task: wheel removal, first apply (it only writes the modes record), close the daemon directories, dry run, second apply (operator, needs 4, 13)

### Phase 2: GitHub App and secrets
- [ ] 6. The founder creates the GitHub App and installs it on the repositories that the daemon polls (operator)
- [ ] 7. The infrastructure owner names the Parameter Store path; the App key goes there (operator, needs 6)
- [ ] 8. The start script of the box reads the App key and the seven secrets from the Parameter Store (needs 7; legs not written yet)
- [ ] 9. Full restart of the daemon with the App config; check of the token source, a poll, an action after one hour (operator, needs 8)

### Phase 3: First run with the option on
- [x] 14. `golangci-lint` in a system directory, so that the agent user finds it (operator, needs 5)
- [x] 16. A release with the removal of the preflight refusal runs on the box
- [x] 10. A test window: the four `run_as_` values go into the daemon config; full restart with a new tmux server (operator, needs 5, 14, 16, 18; first try 11-24 15:15Z: the start check passed)
- [x] 11. One small ticket in the public Pilot repository runs as the agent user up to its pull request (#6693; first try 11-24: session, commit and gates as the agent user, the test gate failed; needs 10)
- [x] 17. The askpass helper of git gets a private directory, so that the test gate passes as the agent user (#6694)
- [x] 18. A release with that fix runs on the box (operator: a tag push; needs 17)
- [x] 15. The option goes off again after the test, with a full restart; the window has a hard limit of 30 minutes (operator, needs 11)
- [x] 12. The option stays on for the private repositories only after the GitHub App works (operator, needs 9, 11) — 11-27: each of the 19 runs with the option was in a public repository; a run in a private repository is not proven — **closed 11-30: proven by a real run in a private repository with no token; founder decision: no token now (TASK-662)**

### Side tracks
- [ ] The box image gets the override for the group wheel and the sudo line (infrastructure owner, their step 4)
- [ ] The SOP for the agent user (rotation, rollback, a new host) — moved from TASK-651 on 12-04
- [ ] The daemon user is in the group docker, which is equal to root (found 12-04, see TASK-671); decide with the infrastructure owner
- [ ] Chromium for the UI tests in the box image (answer to the infrastructure owner: system libraries from the package tool, the browser from Playwright) — agreed by the infrastructure owner 11-27

### Waits for you
- [x] How the infrastructure owner reviews: after the merge and before the first run (founder "go", 11-23)
- [x] The infra repository as a project of the daemon again (done 11-23 16:53Z on the founder's word) — **reversed 11-27 11:03Z on the request of the infrastructure owner: the repository is out of the daemon config**
- [x] A message to the infrastructure owner (sent 11-23 on the founder's word; the links of the merged pull requests follow)
- [x] The old ticket infra#23 (AMI refresh): label `pilot` back (founder, 11-24) — **on hold since 11-27 (label removed) until the SaaS infrastructure has its own repository**
- [ ] The OK of the infrastructure owner before the first workflow run
- [ ] The word for a read of the start script of the box with each value masked (needed for step 8)
- [x] Which GitHub App serves the founder box: the Pilot Cloud path (founder, 11-24); no private App

---

## Implementation

### Phase 1: host script through the infra repository

**Assignees**: legs A1, A2, A3 = Pilot (the infra repository was a Pilot project from 2026-08-03; **on 11-23 the active daemon config has no project for it**, see the status line). Review = the infrastructure owner. Runs on the box = the founder starts the workflow (or gives the word and the session starts it with `gh workflow run` and reads the output).

**Facts from the research (2026-11-23, infra repository at its main branch):**
- Each workflow there runs on the self-hosted runner with the labels `self-hosted` and `aws-infra-admin` (the management instance, administrator role). No OIDC. So a workflow can send an SSM command to the box with no IAM change.
- `scripts/validate-golden-ami.sh` holds the pattern: send-command with the document AWS-RunShellScript, wait, read the status, print stdout and stderr, fail when the status is not Success.
- The instance ID of the box is already in `stacks/workload/iam-founder-box-operators.yml`.
- CI on a pull request: only the validate workflow, and only for paths below `stacks/`. The lint target of the `Makefile` runs `bash -n` over the top level of the scripts directory only. So a pull request with only new scripts and a workflow gets no check today. Leg A1 widens the lint.
- The host script (`scripts/box/setup-agent-user.sh` in this repository, 1,821 lines, one file, no other file needed): runs as root; flags `--dry-run`, `--undo`, `--confirm-root-path`, `--daemon-user`, `--agent-user`, `--group`, `--data-dir`; exit 0 done, 1 a failed step or a refused sudo check, 2 bad arguments. It never removes a group membership; its check of the sudo rules refuses, before any change, while the daemon user has a rule for all users (the wheel rule). After a refusal in a dry run each step still prints "done (dry-run)" and the exit status is 1: read the exit status.
- The Pilot repository is public, so the box can fetch the script by commit with no credential.

**Order on the box (step 5), each in a window with no active task for the two changes:** dry run (expected: exit 1, the sudo check names the wheel rule) → wheel removal → dry run (expected: exit 0) → apply → record the output in TASK-651 (O4).

### Phase 2: GitHub App and secrets

**Assignees**: App creation and install = the founder (org owner rights). Parameter Store path and the role of the box = the infrastructure owner (their rule of 11-17). Start script change = Pilot leg in the infra repository, after the facts below. Restart and checks = the founder's word, the session runs them.

**Facts:**
- Config block `adapters.github.app`: `app_id`, `installation_id`, `private_key_path`; a partial block fails at load. The key is read from a file only. So the start script writes the key from the Parameter Store to a file with mode 0400 of the daemon user before the daemon starts.
- The boot check of the token warns "could not verify" under App auth (GitHub answers 403 for the user endpoint). The proof is the first poll.
- An ambient `GH_TOKEN` or the personal token export shadows the App path. The start script loses that export in the same change.
- A hot restart keeps the old environment: a full restart is needed.
- With App auth, pull requests and commits of Pilot come from the bot user of the App, not from the founder's account.

**Permissions of the App (repository level), from the API calls of the daemon in `internal/adapters/github/client.go` and the scoped mint in `internal/adapters/github/apptoken.go`:**

| Permission | Level | Why |
|---|---|---|
| Contents | Read and write | branches, pushes, releases, tags |
| Pull requests | Read and write | create, merge, update branch, reviews |
| Issues | Read and write | labels, comments, close |
| Checks | Read and write | check runs |
| Commit statuses | Read and write | statuses |
| Actions | Read and write | job logs, re-run of failed jobs |
| Workflows | Read and write | a push that changes a workflow file (the infra legs of this task do) |
| Metadata | Read | automatic |

The read-only token for each run asks for Contents, Issues, Pull requests and Metadata at read level for one repository; the list above contains them. Organization permission "Projects" only when a project board is in use (not verified). No webhook: the daemon polls.

**Which GitHub App (question of the founder, 11-24):** two different Apps exist in the plans, and neither exists on GitHub yet. (1) The App of Pilot Cloud (console plan TASK-652 in the console repository, planned only): public, each customer installs it, its private key lives only in the control plane, and a box gets hourly tokens with no key on it. (2) An App for the founder box: private to the org, the daemon on the box mints its own tokens, so the private key is a file on the box. The daemon code of today supports only form (2): the key is read from a file on the host. The key of the Pilot Cloud App must never go onto the founder box: it can mint a token for each customer installation, and the box runs agent code. So the choices for the private repositories are: a small private App for the founder box now (recommended when the option must stay on for private repositories; about 15 minutes, no code change), or wait until the token path of the console plan exists and treat the founder box as one more box of it (no key on the box; needs that plan built). With the option off, or for the public Pilot repository, no App is needed.

**Discovery of 11-23:** the org has no GitHub App for Pilot yet (the installation list shows one other App), so step 6 starts from zero. The infra repository has no branch protection and no CI for script paths, so a pull request there merges about one minute after it opens. The first test of phase 3 needs no App: the Pilot repository is public, so the agent user can fetch it without a credential (its `gh` has no token until the App works).

**Not known yet (needs the masked read of the start script):** the current shape of the start script, the instance role of the box, the names of the seven literal keys in the config. The legs B1 (role statement for the Parameter Store path) and B2 (start script in the infra repository with an install workflow) are written after that read.

### Phase 3: first run

The four values that the apply run prints go into the daemon config; the gateway port is 9091 (the script has it fixed). Full restart with a new tmux server: the daemon user gets the new group only in a new login. First ticket: a small docs or test change in the Pilot repository. Checks: the preflight line in the daemon log, the owner of the agent processes, the gates as the agent user (tools on the PATH of the agent user, a cold build cache), the pull request. Way back: clear the option, restart.

---

## Out of Scope

- Rootless Docker and the removal of the docker group (a step of the infrastructure owner's plan).
- A GitHub App installation for each project (new daemon work, named in the founder's message of 11-17).
- The box image changes (infrastructure owner).
- TASK-656 (process clean-up) and the open TASK-651 design decisions.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| How the script reaches the review | a copy in the infra repository; only a hash of a Pilot commit; the Pilot checkout on the box | a copy, pinned by commit and SHA-256 | the infrastructure owner asked for the script in the repository and reviews the bytes; the hash stops a silent edit and ties the copy to the tested commit |
| How the script reaches the box | inline in the SSM command; S3; a fetch on the box from the public Pilot repository by commit with a hash check | fetch by commit with the hash check; the small wrapper inline as base64 | the script is too large for an SSM command; the box role for S3 is unknown; the hash is the same one that the reviewed copy has |
| Wheel removal | inside the apply run; a separate mode | a separate mode | the dry run refuses while the rule exists, so a dry run with exit 0 is possible only after the removal; each change of the box is one visible run |
| Who runs the box steps | Pilot ticket; the founder through the workflow | the founder through the workflow | mem-300; the run needs a window and the admin runner |
| Review of the infra pull requests | a draft; a required review; a review after the merge and before the first run | a review after the merge and before the first run (founder, 11-23) | the daemon merges on its own and the founder ended draft holds; nothing runs at a merge, the workflow starts only on demand |

---

## Verify

```bash
# infra repository, after the three legs
make lint
shasum -a 256 scripts/founder-box/setup-agent-user.sh
# box, through the workflow: mode dry-run, then remove-wheel, then dry-run, then apply
gh workflow run founder-box-setup.yml -R qf-studio/aws-infrastructure-pilot -f mode=dry-run -f confirm=founder-box
```

---

## Done

- [ ] Steps 1 to 5 of the route: the apply run exits 0 and its output is in TASK-651 (O4).
- [ ] Steps 6 to 9: the token source in the daemon log is the GitHub App; O2 and O3 of TASK-651 are checked.
- [ ] Steps 10 and 11: one ticket delivered with the option on; TASK-651 records the first Linux run.

---

## Legs

### LEG A1 — repo: qf-studio/aws-infrastructure-pilot — title: feat(founder-box): the host set-up script of the agent user as a pinned copy; the lint covers script subdirectories

probe: present qf-studio/aws-infrastructure-pilot bash[[:space:]]-n
probe: absent  qf-studio/aws-infrastructure-pilot PILOT_AGENT_EGRESS

## Context

This issue is for this repository (qf-studio/aws-infrastructure-pilot); the code is in the working tree.

The Pilot daemon on the founder box will run its agent sessions as a second Unix user. A host set-up script prepares the box for that: the user, a group, firewall rules, one sudo rule. The script lives in the public repository qf-studio/pilot at the path scripts/box/setup-agent-user.sh, with its own test suite there. The owner of this repository asked for the script in this repository, in a directory for the founder box, so that the bytes that run on the box are reviewed here. This issue adds the copy and nothing that runs it. Two later issues add a wrapper and a workflow.

## Scope

1. A new directory scripts/founder-box with the file setup-agent-user.sh: a byte-identical copy of scripts/box/setup-agent-user.sh of qf-studio/pilot at the commit 7697fcb203cc646d35a36478e49cc523544cb558. Fetch it from the raw file address of that commit. Do not edit the file, not even a header line: its SHA-256 must be f7d052de9cb809156408ea19303314137ce6f10b386312fceb42f2b2f7a1b91e.
2. A new file SHA256SUMS in the same directory with that hash and the file name, in the format that `sha256sum -c` reads.
3. A new file README.md in the same directory: the source repository, path and commit; that the file is never edited here (a new version is a new copy with a new hash); that the tests of the script live in the source repository; the flags of the script in one short list (--dry-run, --undo, --confirm-root-path, --daemon-user, --agent-user, --group, --data-dir) and its exit statuses (0 done, 1 a failed step or a refused check of the sudo rules, 2 bad arguments).
4. The lint target of the `Makefile`: the `bash -n` loop also covers each .sh file one level below the scripts directory, and a new step checks SHA256SUMS in scripts/founder-box with `sha256sum -c` (on macOS `shasum -a 256 -c`; pick the tool that exists).
5. The layout section of `README.md` at the top level gets one line for the new directory.

## Acceptance

- [ ] The SHA-256 of the copied script is the value of item 1; paste the output of the hash command into the PR body.
- [ ] `make lint` passes; paste the output into the PR body.
- [ ] The PR body names the source commit and says that nothing in this PR runs on a host.

## Out of scope

A wrapper. A workflow. Any edit of the copied script. The tests of the script. Any stack template.

## Refs

- Navigator TASK-657 of qf-studio/pilot (plan) · the request of the repository owner of 2026-11-18

### LEG A2 — repo: qf-studio/aws-infrastructure-pilot — title: feat(founder-box): a wrapper for the host set-up script — modes dry-run, remove-wheel, apply and undo; a mock test

probe: absent  qf-studio/aws-infrastructure-pilot gpasswd[[:space:]]-d

## Context

This issue is for this repository (qf-studio/aws-infrastructure-pilot); the code is in the working tree.

Depends on: #{{A1}}

The directory scripts/founder-box holds a pinned copy of the host set-up script of the Pilot agent user (see its README). The script refuses to change anything while the daemon user (ec2-user) has a sudo rule for all users. On the founder box that rule comes from the group wheel. The owner of this repository decided on 2026-11-18: nothing needs ec2-user in wheel, and the removal is the first step of the set-up. The script itself never removes a group membership. This issue adds a wrapper that does the removal as its own mode and starts the script. It runs as root on the box (an SSM command runs as root). A later issue adds the workflow that sends it.

## Scope

1. A new file run.sh in scripts/founder-box, bash, `set -euo pipefail`. Arguments: --mode with one of dry-run, remove-wheel, apply, undo; --script with the path of the host script (default: setup-agent-user.sh next to the wrapper); --daemon-user (default ec2-user). Any other argument: exit 2 with a usage text. Not root: exit 2.
2. Mode remove-wheel: when the daemon user is in the group wheel, run `gpasswd -d` for that user and that group, then print the group list of the user. When the user is not in the group, print that and exit 0. No other change.
3. Mode dry-run: print whether the daemon user is in wheel (when yes, also print that the check of the sudo rules will refuse until the mode remove-wheel ran), then run the script with --dry-run and --confirm-root-path and --daemon-user. Exit with the exit status of the script.
4. Mode apply: when the daemon user is still in wheel, exit 1 with one line that names the mode remove-wheel; start nothing. Else run the script with --confirm-root-path and --daemon-user, and exit with its exit status.
5. Mode undo: run the script with --undo and --daemon-user, and exit with its exit status. The wrapper never puts the user back into wheel.
6. The last line of each mode is "founder-box run: mode=MODE exit=N", so that a reader sees the exit status in the output.
7. A new test file run_test.sh in the same directory, plain bash, no root: it puts mock commands (id, gpasswd, and a mock host script that records its arguments and exits with a set status) first on the PATH and checks each mode, the pass-through of the exit statuses 0 and 1, the refusal of apply while the user is in wheel, and the refusal of an unknown mode. The wrapper needs a way to skip the root check under the test (an environment variable that the README names as test-only).
8. The lint target of the `Makefile` runs the new test. The README of the directory gets the modes and the order of use: dry-run, remove-wheel, dry-run, apply.

## Acceptance

- [ ] The new test passes; paste its output into the PR body.
- [ ] `make lint` passes; paste the output into the PR body.
- [ ] The PR body lists each command that the wrapper can run as root on a host.

## Out of scope

Any edit of the copied host script. A workflow. A change of a stack template. A step that puts a user into a group.

## Refs

- Navigator TASK-657 of qf-studio/pilot (plan) · the decision of the repository owner of 2026-11-18

### LEG A3 — repo: qf-studio/aws-infrastructure-pilot — title: feat(founder-box): a workflow on demand that runs the set-up wrapper on the founder box through SSM

probe: present qf-studio/aws-infrastructure-pilot aws[[:space:]]ssm[[:space:]]send-command
probe: absent  qf-studio/aws-infrastructure-pilot founder-box-setup

## Context

This issue is for this repository (qf-studio/aws-infrastructure-pilot); the code is in the working tree.

Depends on: #{{A2}}

The directory scripts/founder-box holds a pinned copy of the host set-up script of the Pilot agent user and a wrapper run.sh with the modes dry-run, remove-wheel, apply and undo (see the README of the directory). The owner of this repository asked for a run through SSM by a workflow on demand: a dry run first, then the real run in a window with no active task. `scripts/validate-golden-ami.sh` already shows the SSM pattern of this repository: send-command with the document AWS-RunShellScript, wait, read the status, print stdout and stderr, fail when the status is not Success. Each workflow here runs on the self-hosted runner with the labels self-hosted and aws-infra-admin. The instance ID of the founder box is in `stacks/workload/iam-founder-box-operators.yml`.

## Scope

1. A new workflow file founder-box-setup.yml in the workflows directory. Trigger: workflow_dispatch only. Inputs: mode (a choice: dry-run, remove-wheel, apply, undo; default dry-run) and confirm (a string; the job fails at once unless it is "founder-box"). Runner labels as in the other workflows. No schedule, no push trigger.
2. Step one checks SHA256SUMS of scripts/founder-box (the copy in the checkout is the reviewed one).
3. A new script in scripts/founder-box, send.sh, that the workflow calls with the mode and the instance ID. It builds a short list of shell commands for the box and sends it with send-command:
   - make a new temporary directory with mktemp -d, mode 0700;
   - write the wrapper there from a base64 text (the wrapper is small; base64 keeps quotes and line ends safe in the SSM JSON);
   - fetch the host script with curl from the raw file address of qf-studio/pilot at the commit that the README of the directory names, into the same directory;
   - check the fetched file with sha256sum against the hash of SHA256SUMS; a mismatch ends the run with exit 1 before the wrapper starts;
   - run the wrapper with bash, the mode and the path of the fetched script;
   - remove the temporary directory in each case, and exit with the exit status of the wrapper.
4. send.sh then waits for the command, prints stdout and stderr of the invocation, and exits non-zero when the SSM status is not Success. The output limit of get-command-invocation is 24,000 characters: when the output is cut, print one line that says so and names the last line "founder-box run: mode=... exit=..." as the result to trust.
5. The instance ID is one variable at the top of the workflow file, with a comment that names the stack template where the same ID lives.
6. A test file send_test.sh in the same directory, plain bash: a mock aws command on the PATH records the parameters; the test checks that the command list has the hash check before the wrapper start, that the mode reaches the wrapper, that a status other than Success gives a non-zero exit, and that the JSON of the parameters parses (python3 -c with json.load). The lint target of the `Makefile` runs it.
7. The README of the directory gets a section "How to run": the four modes, the order (dry-run, remove-wheel, dry-run, apply), the rule "apply and remove-wheel only in a window with no active Pilot task", and where to read the result.

## Acceptance

- [ ] The new test passes; paste its output into the PR body.
- [ ] `make lint` passes (it lints the workflow YAML too); paste the output into the PR body.
- [ ] The PR body says plainly that the workflow was not started and that no command reached a host.

## Out of scope

A start of the workflow. Any call of the real aws command in a test. A change of an IAM role or a stack template. A schedule. The daemon config of Pilot and its restart.

## Refs

- Navigator TASK-657 of qf-studio/pilot (plan) · the request of the repository owner of 2026-11-18

### LEG A4 — repo: qf-studio/aws-infrastructure-pilot — title: feat(founder-box): wrapper mode close-daemon-dirs — runs the chmod lines that the host script prints, after a strict check of each line

probe: present qf-studio/aws-infrastructure-pilot gpasswd[[:space:]]-d
probe: absent  qf-studio/aws-infrastructure-pilot close-daemon-dirs

## Context

This issue is for this repository (qf-studio/aws-infrastructure-pilot); the code is in the working tree.

The directory scripts/founder-box holds the wrapper `scripts/founder-box/run.sh` (modes dry-run, remove-wheel, apply, undo), the sender `scripts/founder-box/send.sh` and the workflow `.github/workflows/founder-box-setup.yml`. The first dry run on the founder box (2026-11-24) showed a step that the wrapper cannot do yet. The first step of the host script (daemon-private) changes no mode itself. When a directory of the daemon is open to other users it prints, on stderr, one line for each entry and fails. Each such line ends with a chmod command in exactly this form:

runuser -u ec2-user -- chmod o-rwx '/var/lib/pilot/repos'

The mode is go-rw, o-rwx or go-rwx. The path is the data directory (/var/lib/pilot) or an entry in it, in single quotes. In an apply run the host script also writes the modes it found to a record file of root (/root/.setup-agent-user.modes, lines of the form MODE, a tab, PATH), so that its undo mode can print the commands that put them back; a dry run writes no record. After the operator ran each line, the next apply passes the step. On the founder box eight lines are printed. This issue adds a wrapper mode that runs those lines, so that the step goes through the same workflow as each other change.

## Scope

1. `scripts/founder-box/run.sh` gets a fifth mode, close-daemon-dirs, and two new optional arguments for it: --data-dir (default /var/lib/pilot) and --modes-record (default /root/.setup-agent-user.modes).
2. The mode refuses (exit 1, one line, nothing started) while the daemon user is in the group wheel, as the mode apply does.
3. The mode runs the host script with --dry-run, --confirm-root-path and --daemon-user, and reads its stdout and stderr together. It prints that output. From it, it takes each line that contains the text "runuser -u".
4. Each taken line must end with: runuser -u DAEMON_USER -- chmod MODE 'PATH' — with DAEMON_USER equal to the --daemon-user value, MODE one of go-rw, o-rwx, go-rwx, and PATH equal to the data directory or strictly below it, made only of letters, digits, dot, underscore, hyphen and slash, with no empty part and no part "." or "..". When one taken line does not have this form, the mode prints the line, runs no chmod at all, and ends with exit 1.
5. The record check: when the record file does not exist, or one PATH of a taken line is not the second field of a line of the record, the mode runs no chmod and ends with exit 1 and a message that names the mode apply ("run the mode apply once first: it writes the record of the modes and changes nothing while a directory is open"). This keeps the undo of the host script able to put each mode back.
6. Then the mode runs each command as an argument list — runuser, -u, the user, --, chmod, the mode, the path — never through eval or a shell string. It prints each command before it runs it. A failed command ends the mode with exit 1 after it printed which commands ran.
7. With no taken line the mode prints "no directory of the daemon is open: nothing to close" and ends with exit 0.
8. The last line is "founder-box run: mode=close-daemon-dirs exit=N", as for each other mode.
9. `scripts/founder-box/send.sh` and the workflow file accept the new mode (the list of modes in the usage text, in the case statements and in the choice input).
10. `scripts/founder-box/run_test.sh` gets cases for the new mode, with a mock runuser that records its arguments and a mock host script that prints lines: the eight-line case runs eight commands with the right arguments; a line with a path outside the data directory, a path with "..", a path with a space or a quote, a wrong user and a wrong mode each give exit 1 with zero commands run; a missing record and a record without one of the paths give exit 1 with zero commands run; the wheel refusal; the empty case. `scripts/founder-box/send_test.sh` gets one case for the new mode.
11. `scripts/founder-box/README.md`: the new mode, and the new order of use: dry-run, remove-wheel, apply (it stops at the open directories, writes the record and changes nothing else), close-daemon-dirs, dry-run, apply.

## Acceptance

- [ ] Both test files pass; paste their output into the PR body.
- [ ] `make lint` passes; paste the output into the PR body.
- [ ] The PR body lists each command that the new mode can run as root on a host, and says that no workflow was started.

## Out of scope

Any edit of the copied host script. A chmod that the host script did not print. A change of the modes record. The start of the workflow. Any stack template.

## Refs

- Navigator TASK-657 of qf-studio/pilot (plan) · the first dry run on the founder box of 2026-11-24

### LEG T1 — repo: qf-studio/pilot — title: test(executor): run_as_user name check — cases for a non-ASCII letter, a slash, a colon, a newline and a trailing hyphen

probe: present qf-studio/pilot func[[:space:]]TestRunAsUserValidName\(
probe: present qf-studio/pilot func[[:space:]]validRunAsName\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-657. The function validRunAsName (`internal/executor/agent_command.go`) accepts a Unix user or group name for the option run_as_user: lower-case ASCII letters and underscore at each place, digits and hyphen after the first place, at most 32 bytes. Its table test TestRunAsUserValidName (`internal/executor/agent_command_cancel_test.go`) has no case for a byte outside ASCII, a slash, a colon, a newline or a trailing hyphen. This issue adds those cases. It is a small test-only change; it is also the first ticket that runs with the option set on the founder box.

## Scope

1. In the table of TestRunAsUserValidName add these cases: a name with a non-ASCII letter (for example "agént") is refused; "a/b" is refused; "a:b" is refused; a name with a newline inside ("a\nb") is refused; a name that ends with a newline ("agent\n") is refused; "agent-" is accepted (a hyphen is allowed after the first place).
2. No change of validRunAsName. When a new case fails, do not change the function: report the case in the PR body and leave it out of the table.

## Acceptance

- [ ] `go test -race -count=1 ./internal/executor/ -run TestRunAsUserValidName` passes; paste the output into the PR body.
- [ ] The diff touches one file, the test file named above.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

Any change of non-test code. Other tests. The host script.

## Refs

- Navigator TASK-657 in this repo

### LEG F1 — repo: qf-studio/pilot — title: fix(executor): the git askpass helper is written into a private directory of the process, not to a fixed name in the shared temporary directory

probe: present qf-studio/pilot func[[:space:]]gitAskpassHelperPath\(
probe: present qf-studio/pilot pilot-git-askpass\.sh
probe: absent  qf-studio/pilot func[[:space:]]TestGitAskpassHelperPathIgnoresAForeignFileWithTheOldName\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-657. The function gitAskpassHelperPath (`internal/executor/git_credentials.go`) writes the askpass helper script once for each process to one fixed name in the shared temporary directory: the file name pilot-git-askpass.sh below os.TempDir(). Two things are wrong with a fixed name in a directory that each user of the host can write to.

First, found on 2026-11-24 on a Linux host: the daemon runs as one Unix user and owns that file. With run_as_user set, the quality gates run as a second Unix user. The tests of this package then try to write the same file, the system refuses ("open /tmp/pilot-git-askpass.sh: permission denied"), the error is kept for the process, and 19 tests of the package fail (TestGitAskpassHelperPath_ScriptContainsNoSecret, TestWithGitCredentials_InstallsAskpassEnv, TestTokenCommandsRunNoConfigProgram, TestTokenCommandsRunNoTransportProgram, TestDaemonGitEnvDropsInheritedGitNames and others). So this repository cannot pass its own test gate as the agent user on a host where a daemon runs.

Second, a fixed name in a shared directory is a known weak pattern: another local user can make a file with that name first. Then the daemon cannot write its helper, or it uses a file that another user controls as the program that git calls with the token in its environment.

## Scope

1. gitAskpassHelperPath makes a new private directory for the process with os.MkdirTemp (mode 0700, a name prefix such as pilot-askpass-) and writes the helper script into it with mode 0700. It still does this once for each process and returns the same path on each later call. The script text does not change.
2. When the directory or the file cannot be made, the function returns the error as today; it never falls back to the fixed name.
3. Search this package and `internal/quality` for each other write to a fixed file name directly below os.TempDir() or /tmp (not a name from os.MkdirTemp or os.CreateTemp). Do not change them in this issue: list each one, with file and line, in the PR body. When there is none, say so.
4. Tests, in the test file of the credentials (`internal/executor/git_credentials_test.go`):
   - a new test TestGitAskpassHelperPathIgnoresAForeignFileWithTheOldName: with TMPDIR set to a new directory that holds a directory named pilot-git-askpass.sh (so a write to the old fixed name must fail), the helper path is made with no error, the file is below a directory with mode 0700, and its content is the script. The test must reset the once-state of the helper for its run and put it back after (a small test helper in the test file is fine).
   - the existing tests of the helper keep their meaning; adapt only what names the old fixed path.

## Acceptance

- [ ] `go test -race -count=1 ./internal/executor/ -run 'Askpass|WithGitCredentials|TokenCommands|DaemonGitEnv'` passes; paste the output into the PR body.
- [ ] `git grep -n 'pilot-git-askpass.sh' internal/` finds the name only in test code that builds the foreign entry, or nothing.
- [ ] The PR body holds the list of item 3.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The removal of helper directories of earlier processes. The gh credentials. The git credential helper of the agent side. Any change of the script text. Any other fixed name that item 3 finds.

## Refs

- Navigator TASK-657 in this repo · the first run with run_as_user on a Linux host, 2026-11-24

## Refs

- TASK-651 (`.agent/tasks/archive/TASK-651-agent-uid-isolation.md`): operator steps O2, O3, O4; the box facts of 11-18; the answer of the infrastructure owner of 11-18.
- TASK-461 (`.agent/tasks/archive/TASK-461-app-cutover-sdk-token-wiring.md`): operator steps of the GitHub App cutover.
- Design: `.agent/system/agent-isolation-design.md`.
- Dispatch SOP: `.agent/sops/development/dispatch-task-legs-to-pilot.md`. Infra repository checkout for the dispatch script: a clone outside this repository (`--checkout qf-studio/aws-infrastructure-pilot=PATH`).
- A1 → https://github.com/qf-studio/aws-infrastructure-pilot/issues/25
- A2 → https://github.com/qf-studio/aws-infrastructure-pilot/issues/26
- A3 → https://github.com/qf-studio/aws-infrastructure-pilot/issues/27
- A4 → https://github.com/qf-studio/aws-infrastructure-pilot/issues/33
- T1 → https://github.com/qf-studio/pilot/issues/6693
- F1 → https://github.com/qf-studio/pilot/issues/6694

---

**Last Updated**: 2026-11-23
