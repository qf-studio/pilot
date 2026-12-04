# TASK-670: A version tag that is older than the newest one starts no release and closes no version pull request

**Status**: ✅ **12-04 15:10Z: PROVEN IN A RELEASE AND ARCHIVED.** The daily train made v2.333.0 at 15:05Z. The step "Tag guard" passed in each of the four tag workflows (release run 47360331682 with the line `newest: v2.333.0`, image run 47360331759, desktop run 47360331764, version sync run 47360332033); the three desktop builds passed, the Windows one included; the release has 10 assets; the box runs v2.333.0 (build metric 15:10Z). Not proven live: the refusal of an older tag (unit tests and three mutations cover it; a live test needs a throwaway tag, which is not worth the risk). Nothing is open. Before: ✅ **12-04 11:41Z: the desktop follow-up merged (#6913 → PR#6916, 11:40Z, `b4797e006`) and is reviewed (https://github.com/qf-studio/pilot/pull/6916#issuecomment-7410415001): no defect; the guard is one Linux job that the three desktop builds need. Both tickets are on main before the release train of 15:00Z.** Open: the read of that release (a passed guard in each of the four tag workflows, and a Windows desktop build that ran). Before: 🚀 **12-04 11:10Z: the guard merged (#6908 → PR#6912, 11:09Z, `cf969b5ec`) and is reviewed after the merge (https://github.com/qf-studio/pilot/pull/6912#issuecomment-7409747706): the script and three workflows are correct (three mutations each fail the intended case); ONE DEFECT: the desktop workflow runs the guard on the Windows runner, where the script has Windows line ends and bash fails. The follow-up is DISPATCHED 11:10Z → [pilot#6913](https://github.com/qf-studio/pilot/issues/6913) (`pilot` + `no-decompose`): the guard runs one time on Linux before the matrix. It must merge before the release train of 15:00Z, or the Windows desktop build of that release fails.** Open: the merge and review of #6913, the read of the next release. Before: 🚀 **The ticket is DISPATCHED 2026-12-04 10:39Z → [pilot#6908](https://github.com/qf-studio/pilot/issues/6908) (`pilot` + `no-decompose`).** Nothing is held. Planned 2026-12-04 10:38Z. Founder go: 12-04 ("Ok, let's continue" on the list of 12-03; the item "one ticket for the two gaps of the release race", recommended go). One ticket.
**Created**: 2026-12-04
**Assignee**: Pilot

---

## Context

**Problem**: on 2026-12-02 a hand tag v2.331.4 reached GitHub at 15:08Z, six minutes after the daily release train made v2.332.0 (mem-366). Four workflows start on a version tag and none compares the tag with the newest one:

- The workflow "Sync Docs Version" (`.github/workflows/docs-version-sync.yml`) closes each open pull request with the title "docs: sync version to" and the comment "Superseded by", then opens one for its own tag. The run for v2.331.4 closed the open pull request of v2.332.0.
- The workflow "Release" (`.github/workflows/release.yml`) runs GoReleaser for each tag. A release of an older tag after a newer one would become the latest release on GitHub and would put the older version into the Homebrew formula.
- The workflows "Docker" (`.github/workflows/docker.yml`) and "Release Desktop" (`.github/workflows/release-desktop.yml`) build and publish for each tag in the same way.

On 12-02 the session cancelled the runs by hand before a publish and deleted the tag. The repair took a hand step and luck with the time.

**Goal**: a plain version tag that is older than the newest plain version tag of the repository starts no release, no image and no desktop build, and it does not touch the version pull request of the newer tag. The tag of the daily train is the newest one by design, so the train does not change.

**Release rule (founder, 12-04)**: merged work goes with the daily train (15:00Z); a hand tag only on the founder's word for an urgent fix.

---

## Known Pitfalls & Patterns

- **PITFALL** (mem-366): a hand tag raced the train; the workflows of the older tag closed the version pull request of the newer release. → The guard compares against the tags of the remote at the time of the run.
- **PITFALL** (`goreleaser-rerun-on-published-tag-fails-422-push-formula-by-hand`): a second GoReleaser run on a published tag fails. → The guard runs before GoReleaser, so a re-run after a refused or failed guard step is safe.
- **PITFALL** (mem-352, mem-357): write the ticket against the production path. → The ticket names the four workflow files and the step position in each.
- **PITFALL** (mem-363): say what the agent does when a test fails that its change cannot cause.

---

## Acceptance Criteria

- [x] A push of a plain version tag that is older than the newest one fails the workflows Release, Docker and Release Desktop before a build step.
- [x] The same push ends the workflow Sync Docs Version with no closed pull request and no new pull request.
- [x] The newest tag, a tag that is not a plain version, and a manual run of Sync Docs Version or Docker behave as today.

---

## Route

### Phase 1: The guard
- [x] 1. An older version tag starts no release, image or desktop build, and closes no version pull request (#6908)
- [x] 1b. The desktop release runs the guard one time on Linux, not on the Windows runner (#6913)

### Phase 2: Close
- [x] 2. Review the pull request after the merge and post the review comment (needs 1)
- [x] 3. Read the workflow runs of the next daily release: each one passed the guard step (operator, needs a release with 1)

### Waits for you
- [x] Nothing.

---

## Implementation

### LEG R1 — repo: qf-studio/pilot — title: fix(ci): a version tag older than the newest one starts no release, image or desktop build, and the version sync closes no pull request for it

probe: present qf-studio/pilot Superseded[[:space:]]by
probe: present qf-studio/pilot args:[[:space:]]release[[:space:]]--clean
probe: absent  qf-studio/pilot release-tag-guar[d]\.sh

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-670. Four workflows start on a push of a version tag: `.github/workflows/release.yml` (GoReleaser, then the Homebrew formula), `.github/workflows/docker.yml`, `.github/workflows/release-desktop.yml` and `.github/workflows/docs-version-sync.yml`. None compares its tag with the newest tag. On 2026-12-02 a tag v2.331.4 reached GitHub six minutes after the release v2.332.0. The version sync run of the older tag closed the open pull request of the newer release (its step "Close previous version-sync PRs" closes each open pull request with the title "docs: sync version to"), and the release runs of the older tag were stopped by hand.

Keep the change small: only the items below.

## Scope

1. A new shell script in the directory scripts with the file name release-tag-guard.sh. Usage: one argument, the tag.
   - A plain version tag has the form v, number, dot, number, dot, number, and nothing more.
   - When the argument is not a plain version tag, the script prints one line that says so and exits 0. No check is made.
   - The script reads the tags of the remote origin with git ls-remote (tags only, refs only). When the environment variable RELEASE_TAG_LIST_FILE is set, it reads the tag names from that file, one name on each line, and does not call git. This is for the tests.
   - Only plain version tags of the list count. The script compares the three numbers as numbers (v2.99.0 is older than v2.100.0). Do not depend on the version sort option of sort.
   - When no plain version tag of the list is newer than the argument, the script prints "newest: TAG" and exits 0. The argument does not have to be in the list.
   - When a newer one is in the list, the script prints "older: TAG is older than NEWEST" and exits 3.
   - When the list cannot be read (git fails, or the file is absent), the script prints an error to standard error and exits 1. It never exits 0 in this case.
   - The script sets errexit, nounset and pipefail, and it passes ShellCheck.
2. `.github/workflows/release.yml`: a step "Tag guard" directly after the checkout step and before "Set up Go". It runs the script with the tag name of the run. Each exit code other than 0 fails the job. For exit 3 the step prints a GitHub error annotation: the tag is older than the newest tag, so no release is made.
3. `.github/workflows/docker.yml` and `.github/workflows/release-desktop.yml`: the same step directly after the checkout step of each job that builds, only when the event is a tag push. A manual run of the Docker workflow has no guard.
4. `.github/workflows/docs-version-sync.yml`: a step "Tag guard" directly after "Get release version" and before "Close previous version-sync PRs", only when the event is a tag push. With exit 3 the step sets an output that says the tag is older and prints a GitHub notice annotation; each later step of the job is then skipped and the job ends green. With exit 1 the job fails. A manual run (workflow_dispatch) has no guard and works as today.
5. Tests: a new Python test file in the directory scripts with the file name release_tag_guard_test.py (the CI step "Run checker tests" finds each file there with that suffix). It runs the script with RELEASE_TAG_LIST_FILE and checks the exit code and the output for these cases: the tag is the highest of the list; the tag is higher than each one of the list and not in it; an older tag (v2.331.4 with v2.332.0 in the list, exit 3, the output names v2.332.0); numbers compared as numbers (v2.99.0 against v2.100.0, exit 3); the list holds names that are not plain version tags and they do not count (for example a name with a suffix after the third number that is higher); an argument that is not a plain version tag (exit 0, no check, also with an absent list file); an empty list (exit 0); an absent list file with a plain version tag (exit 1).

After the change these things must NOT be possible: a GoReleaser run, an image push or a desktop build for a plain version tag when a newer plain version tag is on the remote; a closed version sync pull request from the run of an older tag; an exit 0 of the guard when it could not read the tags.

When a test fails for a reason that this change cannot cause, do not change that test and do not change code outside the scope. Name the test and its output in the PR body.

## Acceptance

- [ ] `python3 -m unittest discover -s scripts -p "release_tag_guard_test.py"` passes; paste the output into the PR body.
- [ ] `python3 -m unittest discover -s scripts -p "*_test.py"` passes; paste the last lines of the output into the PR body.
- [ ] Each of the four workflow files has the step "Tag guard" at the position that the scope names.
- [ ] In the version sync workflow, each step after the guard has a condition on the output of the guard.
- [ ] The PR body names, for each of the four workflows, what a run does for an older tag and what it does for the newest tag.
- [ ] The PR body says that no workflow run for a tag was possible on this host, and that the first release after the merge is the live proof.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The release code of the autopilot (`internal/autopilot`). The GoReleaser config. The script `scripts/docs-version-sync.sh`. The workflow for the docs content sync. Tags that are not plain versions. A way to release an older tag on purpose (a patch line for an old version): no such release exists today. Any Go file.

## Refs

- Navigator TASK-670 in this repo · memory mem-366 (the race of 2026-12-02)

### LEG R2 — repo: qf-studio/pilot — title: fix(ci): the desktop release runs the tag guard one time on Linux — the Windows runner cannot run the script with its line ends

probe: present qf-studio/pilot no[[:space:]]desktop[[:space:]]build[[:space:]]is[[:space:]]made
probe: absent  qf-studio/pilot needs:[[:space:]]tag-guar[d]

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-670, a follow-up of GH-6908. The workflow `.github/workflows/release-desktop.yml` has one job, build-desktop, with a matrix of three runners: macOS, Windows and Linux. GH-6908 added the step "Tag guard" to that job; the step runs the script `scripts/release-tag-guard.sh` with the bash shell on each runner.

The repository has no gitattributes file. On the Windows runner git checks text files out with Windows line ends (core.autocrlf is true there by default). A bash script with those line ends does not run: a copy of the script with such line ends fails on a laptop with "set: pipefail: invalid option name". So the guard step fails on the Windows runner for each tag, and the Windows desktop build is not made. No release ran since the merge, so no run has shown it yet.

Keep the change small: only the items below.

## Scope

1. `.github/workflows/release-desktop.yml`: a new first job with the id tag-guard and the name "Tag guard" on ubuntu-latest. Its steps: the checkout, then the step "Tag guard" with the same condition, the same script call and the same error annotation as today.
2. Remove the step "Tag guard" from the job build-desktop. The job build-desktop gets `needs: tag-guard`. When the guard job fails, no matrix job starts.
3. Keep the comment that explains the guard, at the new job; add one line: the guard runs one time on Linux, because the Windows runner checks the script out with Windows line ends.
4. Do not add a gitattributes file and do not change a git setting of a runner.
5. Do not change the script, its test file, or the three other workflows (each of them runs on ubuntu only).

When a test fails for a reason that this change cannot cause, do not change that test and do not change code outside the scope. Name the test and its output in the PR body.

## Acceptance

- [ ] `python3 -m unittest discover -s scripts -p "release_tag_guard_test.py"` passes; paste the output into the PR body.
- [ ] The workflow file has the job tag-guard on ubuntu-latest, and the job build-desktop needs it.
- [ ] The job build-desktop has no step that calls the guard script.
- [ ] The PR body says that no workflow run for a tag was possible on this host, and that the next release is the live proof.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The guard script and its tests. The workflows for the release, the image and the version sync. A gitattributes file. Any Go file.

---

## Out of Scope

- A lock between the daily train and a hand tag inside the daemon. The rule "a hand tag only on the founder's word, and not in the hour before the train" stays a rule for people.
- A release of an older patch line on purpose. When that is needed one day, the guard gets an explicit switch then.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| What "newest" means | The newest GitHub release; the highest version tag on the remote | The highest version tag on the remote | The tag exists before the release does; on 12-02 the two tags were six minutes apart and the release of the newer one was still in a run |
| Release, image, desktop for an older tag | Skip with a green job; fail the job | Fail the job before a build step | A refused release must be seen; a red run with one clear line is the signal |
| Version sync for an older tag | Fail the job; skip with a green job | Skip with a notice | Nothing is wrong with the docs; the newer tag's pull request stays as it is |
| Where the compare lives | Inline in each workflow; one script | One script with a test file | Four call sites; the CI step for checker tests already runs each test file of the scripts directory |
| When the tags cannot be read | Go on; fail | Fail | The guard runs before GoReleaser, so a re-run is safe; a silent pass is the gap of today |

---

## Verify

```bash
python3 -m unittest discover -s scripts -p "release_tag_guard_test.py"
shellcheck scripts/release-tag-guard.sh
```

After the next daily release: `gh run list --workflow release.yml --limit 1` and the same for the three other workflows; each run has a passed step "Tag guard".

---

## Done

- [x] The ticket is merged and reviewed after the merge.
- [x] The next daily release passed the guard step in each of the four workflows.

---

**Last Updated**: 2026-12-04

## Refs

- R1 → https://github.com/qf-studio/pilot/issues/6908
- R2 → https://github.com/qf-studio/pilot/issues/6913
