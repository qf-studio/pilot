# TASK-684: A billing refusal of GitHub Actions is read from the annotation of the check run — no fix ticket and no closed pull request for a job that never started

**Status**: ✅ **12-15 14:10Z: released in v2.343.0; the box runs it. Open: the proof at the next billing refusal.** Before: ✅ **12-15 12:02Z: the ticket is merged (#7069). On main and in no release yet.** Before: 🚀 **12-14 20:53Z: one ticket dispatched with the founder's word (`pilot` + `no-decompose`): the CI monitor reads the annotations of an empty failed check ([#7069](https://github.com/qf-studio/pilot/issues/7069)).** Before: 📝 **12-14 20:52Z: the plan and one leg text are written after a research of the code. The founder asked for the ticket ("use nav task", 12-14).**
**Created**: 2026-12-14
**Assignee**: Pilot (leg), the session (plan, review)

---

## Context

**Problem**:
On 2026-12-14 GitHub Actions refused each job of the private repositories of the organisation for a billing reason. On one pull request the three checks failed in about two seconds with no step. The autopilot read them as a code failure: it closed the pull request and opened a fix ticket. A fix run cannot repair billing.

The engine has a class for this case since GH-4591 (`infra_billing`: an alert, a re-run, a hold, and never a fix ticket). It did not apply, because the engine looks for the refusal text in the wrong place. GitHub gave each failed check run a null title, a null summary and a null text; the text "The job was not started because recent account payments have failed or your spending limit needs to be increased" was only in the ANNOTATION of the check run. The engine fills its field AnnotationText from the summary and the text of the check run only. The second signal (a job with zero steps) needs the step lookup of the job; it did not apply either, and the cause is not proved (the lookup probably returned an error).

**Goal**:
A check run that failed with no log and no output text gets its annotations read. A billing refusal in an annotation gives the class `infra_billing`. The same read applies to the CI check before the merge and after the merge.

---

## Known Pitfalls & Patterns

- **PITFALL** (ci-infra-failure-misclassified-as-code): GitHub reports conclusion=failure the same way for a real finding and for a job that the platform did not run. The leg adds one more source of evidence for the platform case and keeps the fail-safe direction: a read error leaves the class as it is today.
- **PITFALL** (golangci-action-cache-self-poisoning-sa5011): a wrong code class makes the autopilot close green work. The leg has a controller test that proves no fix issue and no closed pull request for the billing case.

---

## Acceptance Criteria

- [ ] A failed check run with a null title, summary and text, an empty log and a billing text in its annotation gets the class `infra_billing`, also when the step lookup of the job fails.
- [ ] For that case the autopilot fires the billing alert, opens no fix issue and does not close the pull request.
- [ ] An error of the annotation read changes nothing: the class is the one of today.
- [ ] A check run with a real log gets no extra API call.

---

## Route

### Phase 1: The read
- [ ] 1. The CI monitor reads the annotations of a failed check run that has no log and no output text, and the billing class applies to their text (#7069)

### Phase 2: Proof
- [ ] 2. A release holds it and the box runs it; the daemon log of the next billing refusal shows the billing alert and no fix ticket (operator and session, needs 1)

### Side tracks
- [ ] The cause of the missed second signal (zero steps): read the debug line "jobs API lookup failed for per-check classification" of 12-14 15:43Z on the box, when the log level allows it

### Waits for you
- (nothing)

---

## Implementation

### Phase 1: The read
**Goal**: the field that the billing rule reads gets the annotation text.

**Files**:
- `internal/autopilot/ci_monitor.go` - GetFailedCheckLogsByCheck reads the annotations of an empty check
- `internal/autopilot/ci_monitor_test.go`, `internal/autopilot/controller_test.go` - the new cases

---

## Legs

### LEG B1 — repo: qf-studio/pilot — title: fix(autopilot): a billing refusal of GitHub Actions is read from the annotation of the check run — a check with no log and no output text gets its annotations read before the failure class is chosen

probe: present qf-studio/pilot func[[:space:]]\(m[[:space:]]\*CIMonitor\)[[:space:]]GetFailedCheckLogsByCheck\(
probe: present qf-studio/pilot func[[:space:]]\(c[[:space:]]\*Client\)[[:space:]]GetCheckRunAnnotations\(
probe: present qf-studio/pilot func[[:space:]]isJobsNeverStartedInfra\(chk
probe: absent  qf-studio/pilot func[[:space:]]TestCIMonitor_GetFailedCheckLogsByCheck_BillingTextInAnnotatio[n]

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-684. On 2026-12-14 GitHub Actions refused each job of a private repository for a billing reason. Each failed check run had a null title, a null summary and a null text in its output, an empty job log, and ONE annotation of the level failure with the message "The job was not started because recent account payments have failed or your spending limit needs to be increased. Please check the 'Billing & plans' section in your settings". The autopilot chose the class code, closed the pull request and opened a fix ticket.

The path today: handleCIFailed (`internal/autopilot/controller.go`) calls GetFailedCheckLogsByCheck of the CI monitor (`internal/autopilot/ci_monitor.go`). That function builds one FailedCheckLog for each failed check: the job log, the field AnnotationText (the summary and the text of the check run output, joined), and, with a step log client, the step counts of the job. classifyCIFailure then calls the checks of `internal/autopilot/failure_class.go`: isJobsNeverStartedInfra gives the billing class when the pattern billingRefusalRe matches AnnotationText, or when the step count is known and zero. With an empty AnnotationText and a step lookup that failed, both signals are off and the class is code.

The GitHub client has the call for annotations already: GetCheckRunAnnotations in `internal/adapters/github/jobs.go`. It is part of the interface StepLogClient of the CI monitor. Today only the excerpt of a fix ticket uses it (buildFailingStepExcerpt), not the classification.

The CI check after a merge uses the same function GetFailedCheckLogsByCheck, so one change covers both.

## Scope

1. `internal/autopilot/ci_monitor.go`, GetFailedCheckLogsByCheck: after it builds AnnotationText for a failed check, and ONLY when the step log client exists, AnnotationText is empty AND the job log is empty, it calls GetCheckRunAnnotations for the check run. It joins the message of each annotation whose level is failure (and its title when it has one), each cut to 500 characters, at most 10 annotations, into AnnotationText.
2. The title of the check run output is added to AnnotationText beside the summary and the text (it is not read today).
3. An error of GetCheckRunAnnotations: write one Debug line with the check name and the error, and leave AnnotationText as it is. Never fail the whole function for it.
4. No change of the pattern billingRefusalRe and no change of the order of the checks in `internal/autopilot/failure_class.go`: the pattern matches the text already.
5. A check with a job log that is not empty, or with an output text that is not empty, gets NO call for annotations (the count of API calls for a normal code failure stays the same).
6. Update the comment of the field AnnotationText of FailedCheckLog: it names its sources (the output title, summary and text; the annotations of the check run when those are empty and the log is empty).
7. Tests, table-driven, with the test HTTP server pattern of `internal/autopilot/ci_monitor_test.go` (see TestCIMonitor_GetFailedCheckLogsByCheck_JobsNeverStarted):
   - TestCIMonitor_GetFailedCheckLogsByCheck_BillingTextInAnnotation: a check run with a null title, summary and text, an empty log, an annotations route that returns the billing message, and a jobs route that answers 404: AnnotationText holds the message, and the class of classifyCIFailure for this check is the billing class.
   - The annotations route answers 500: AnnotationText stays empty, the function returns the check, and the class is the one of today.
   - A check with a log that is not empty: the annotations route gets no request (count the requests).
   - An annotation of the level warning is not added; a message of 2000 characters is cut to 500; 30 annotations give at most 10.
   - The output title alone holds the billing text: the billing class applies.
   - A new case beside TestHandleCIFailed_JobsNeverStarted_BillingRefusal in `internal/autopilot/controller_test.go`: with the billing text only in the annotation and no step data, the controller fires the billing alert, creates no fix issue and does not close the pull request.
   - A case for the CI check after a merge (the same input through the post-merge path): no fix issue.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/autopilot/ -run 'GetFailedCheckLogsByCheck|JobsNeverStarted|BillingRefusal|ClassifyPRFailure|CIFailure'` passes; paste the output into the PR body.
- [ ] Remove the call of GetCheckRunAnnotations -> the test TestCIMonitor_GetFailedCheckLogsByCheck_BillingTextInAnnotation fails
- [ ] Call it for each failed check -> the case of the check with a log fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A change of the billing pattern or of the class order. A new failure class. A repair of the step lookup of a job. A change of the alert, of the re-run or of the hold of the billing class. The typed judge of the classifier. A read of annotations for a check that has a log.

## Refs

- Navigator TASK-684 in this repo
- GH-4591 (the billing class)

---

## Out of Scope

- The billing of the organisation itself.
- A clean-up of the fix tickets that the fault of 12-14 opened on other repositories (the console session closed them).

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| Where the text is read | A new class rule; one more source for the field that the rule reads | One more source | The pattern and the class exist and are tested; only the input was empty |
| When the annotations are read | For each failed check; only for a check with no log and no output text | Only for the empty check | No extra API call for a normal failure; a job that ran has a log |
| A read error | Fail the classification; keep the class of today | Keep the class of today | The same fail-safe direction as the step lookup |

---

## Verify

```bash
go build ./...
go test -race -count=1 ./internal/autopilot/ -run 'GetFailedCheckLogsByCheck|JobsNeverStarted|BillingRefusal'
```

---

## Done

- [ ] The leg B1 is merged and reviewed
- [ ] A release holds it and the box runs it

---

## Refs

- Research of 2026-12-14 (session report): the path from a failed check to the fix ticket, the two billing signals, the annotations call
- Evidence of 2026-12-14: three failed check runs of one pull request of a private repository, each with one failure annotation and a null output

---

**Last Updated**: 2026-12-14

## Refs

- B1 → https://github.com/qf-studio/pilot/issues/7069
