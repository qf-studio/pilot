// Package executor — GH-5045/GH-5052
//
// Dispatch-time "base presence" guard: before a queued task's claim commits
// to executing, check whether the issue body's own stated prerequisites
// (an explicit "Depends on: #N" reference, or a backtick-quoted file path)
// have actually landed on the target repo's default branch yet. A sub-issue
// authored against a still-open sibling PR — directly, or indirectly via an
// issue whose attached PR hasn't merged yet — or against a path a prior step
// hasn't merged yet, has nothing to build on — executing it anyway wastes a
// run reproducing work that's already in flight or racing a base that
// doesn't exist.
//
// Mirrors issue_state.go's IssueStateChecker/fetchIssueState shape: a
// narrow probe interface (BasePresenceProbe), a gh-CLI fallback
// implementation, per-repo registration on Runner
// (RegisterBasePresenceProbe/basePresenceProbeFor), and a swappable
// package-level var (checkBasePresence) so dispatcher.go's claim-path check
// and tests both call the exact same entry point.
//
// The two REQUIRED probe methods — IssueOrPRState and
// FileExistsOnDefaultBranch — match internal/adapters/github/repo_state.go's
// signatures exactly (including its merged-vs-closed distinction: a merged
// PR reports state "merged", not "closed") so a *github.Client can satisfy
// BasePresenceProbe directly once a composition-root registers one (a
// separate subtask — this package only needs the interface shape to match).
package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// resolveOwnerRepoForBasePresence resolves (owner, repo) for the claim-path
// hold check, mirroring fetchIssueState's resolution order (issue_state.go):
// task.SourceRepo when populated, else the `origin` remote at projectPath.
// buildTaskFromExecution never populates SourceRepo, so the dispatcher
// claim-path call site always falls through to the git-remote path.
func resolveOwnerRepoForBasePresence(ctx context.Context, task *Task, projectPath string) (string, string, error) {
	owner, repo := "", ""
	if task.SourceRepo != "" {
		owner, repo, _ = strings.Cut(task.SourceRepo, "/")
	}
	if owner != "" && repo != "" {
		return owner, repo, nil
	}
	return resolveGitRemote(ctx, projectPath)
}

// labelPilotNeedsHuman is the escalation label applied once a held task has
// exhausted DispatcherConfig.BasePresenceHoldMaxCycles held cycles without
// its prerequisites landing — mirrors labelPilotSuperseded's
// cycle-avoidance pattern (issue_state.go): defined once here rather than
// imported from adapters/github to avoid the same import-cycle constraint
// documented there.
const labelPilotNeedsHuman = "pilot-needs-human"

// labelPilotRetryReady mirrors adapters/github.LabelRetryReady, defined
// locally for the same import-cycle reason as labelPilotNeedsHuman above.
// GH-5056: escalateBasePresenceHold must strip this label in the same
// mutation that applies labelPilotNeedsHuman — the GH-5042/PR#5048
// never-coexist invariant autopilot's escalateAndHold (controller.go)
// already enforces for its own escalation path.
const labelPilotRetryReady = "pilot-retry-ready"

// BasePresenceProbe is the narrow read surface basePresenceChecker needs:
// one lookup for a referenced issue/PR's live state, one lookup for the PR
// number(s) attached to a referenced issue (the "Depends on: #N" where #N is
// an issue rather than a PR shape), and one existence check for a
// referenced file path on the repo's default branch. Kept as an interface
// (rather than calling gh/adapters directly) so tests inject fakes —
// mirrors IssueStateChecker (issue_state.go) and ContractContentFetcher
// (contract_evidence.go).
//
// IssueOrPRState and FileExistsOnDefaultBranch intentionally match
// internal/adapters/github.Client's methods of the same name byte-for-byte
// (repo_state.go) so that Client already satisfies everything but
// LinkedPRNumbers — a composition-root adapter only needs to add the one
// new method, not reimplement the other two.
type BasePresenceProbe interface {
	// IssueOrPRState fetches the live state of issue-or-PR `number` in
	// owner/repo. kind is "issue" or "pr". state mirrors GitHub's PR
	// lifecycle: "open", "closed", or "merged" — a merged PR reports state
	// "merged", never "closed" (see repo_state.go's Client.IssueOrPRState
	// doc comment for why that distinction requires an extra round trip).
	// For kind "issue", state is the issue's own "open"/"closed".
	// Implementations must make at most one GitHub API call for a plain
	// issue, two for a PR.
	IssueOrPRState(ctx context.Context, owner, repo string, number int) (kind, state string, err error)
	// LinkedPRNumbers returns the numbers of every pull request that
	// delivers issue `issueNumber` in owner/repo — the canonical incident
	// shape (GH-5021/GH-5028): a sub-issue's "Depends on: #N" names an
	// issue, not a PR, and the actual unmerged work lives on the PR
	// attached to that issue. A PR delivers issue N when any of
	// PRDeliversIssue's three rules holds: (1) N is in the PR's
	// closingIssuesReferences, (2) the PR body carries a closing keyword
	// for #N (closes/fixes/resolves and their tenses, optional colon), or
	// (3) the PR's head branch is pilot/GH-N or starts with pilot/GH-N-.
	// A PR that merely mentions #N is NOT returned (GH-5985). Order is
	// unspecified; callers probe every returned number via IssueOrPRState.
	// An issue with no delivering PR returns (nil, nil), not an error.
	LinkedPRNumbers(ctx context.Context, owner, repo string, issueNumber int) ([]int, error)
	// FileExistsOnDefaultBranch reports whether path exists at HEAD of
	// owner/repo's default branch.
	FileExistsOnDefaultBranch(ctx context.Context, owner, repo, path string) (bool, error)
}

// BasePresenceHold is the result of basePresenceChecker.Check: whether the
// task should be held back from claiming, and if so, the human-readable
// reason (used in the log line and execution-event detail).
type BasePresenceHold struct {
	Held   bool
	Reason string
}

// basePresenceChecker runs BasePresenceProbe lookups over a task's
// extracted refs/paths and decides whether any of them is an unmet
// prerequisite. Fails open per-lookup: a probe error is logged (via log,
// falling back to slog.Default() when unset) and treated as "not a hold"
// for that one ref/path, consistent with every other GH-4656-era
// pickup-time guard's "pipeline availability outranks the guard" stance
// (issue_state.go).
type basePresenceChecker struct {
	probe BasePresenceProbe
	log   *slog.Logger
}

func (c basePresenceChecker) logger() *slog.Logger {
	if c.log != nil {
		return c.log
	}
	return slog.Default()
}

// logProbeError logs a fail-open probe error (GH-5052 gap: the original
// GH-5045 draft swallowed per-lookup probe errors silently, with no way for
// an operator to notice a probe was mis-registered or a repo was
// unreachable other than the task never claiming). ref identifies what was
// being looked up (an issue/PR number or a file path) purely for the log
// line.
func (c basePresenceChecker) logProbeError(op, ref string, err error) {
	c.logger().Warn("base-presence probe error; failing open for this ref/path",
		slog.String("op", op),
		slog.String("ref", ref),
		slog.Any("error", err),
	)
}

// Check returns the first unmet prerequisite found among refs (checked
// before paths, in caller-supplied order) — an open-PR ref (directly, or
// via an issue whose attached PR is still open-unmerged), or a path missing
// from the default branch. Returns a zero-value (not held) result when
// nothing blocks, including when probe is nil (no adapter wired for this
// repo) or every lookup errors (fail-open).
func (c basePresenceChecker) Check(ctx context.Context, owner, repo string, refs []int, paths []string) BasePresenceHold {
	if c.probe == nil {
		return BasePresenceHold{}
	}

	for _, n := range refs {
		if hold, held := c.checkRef(ctx, owner, repo, n); held {
			return hold
		}
	}

	for _, p := range paths {
		exists, err := c.probe.FileExistsOnDefaultBranch(ctx, owner, repo, p)
		if err != nil {
			c.logProbeError("FileExistsOnDefaultBranch", p, err)
			continue
		}
		if !exists {
			return BasePresenceHold{
				Held:   true,
				Reason: fmt.Sprintf("referenced path %q not found on default branch", p),
			}
		}
	}

	return BasePresenceHold{}
}

// checkRef resolves one dependency-ref number and decides whether it's an
// unmet prerequisite, handling both ref shapes named in GH-5052:
//
//   - (a) #N is itself an open PR — blocks directly.
//   - (b) #N is an issue whose attached PR (found via LinkedPRNumbers) is
//     open-unmerged — the canonical incident shape (GH-5021, ui#120/124/139
//     lineage): a sub-issue's "Depends on: #N" almost always names the
//     tracking issue, not the PR that actually carries the unmerged work.
//
// A merged or closed PR (found directly or via the issue's linked-PR list)
// never blocks; neither does a plain issue with no attached PR at all.
func (c basePresenceChecker) checkRef(ctx context.Context, owner, repo string, n int) (BasePresenceHold, bool) {
	kind, state, err := c.probe.IssueOrPRState(ctx, owner, repo, n)
	if err != nil {
		c.logProbeError("IssueOrPRState", strconv.Itoa(n), err)
		return BasePresenceHold{}, false
	}

	switch kind {
	case "pr":
		if state == "open" {
			return BasePresenceHold{
				Held:   true,
				Reason: fmt.Sprintf("referenced PR #%d is still open (not merged)", n),
			}, true
		}
		return BasePresenceHold{}, false

	case "issue":
		prNumbers, lerr := c.probe.LinkedPRNumbers(ctx, owner, repo, n)
		if lerr != nil {
			c.logProbeError("LinkedPRNumbers", strconv.Itoa(n), lerr)
			return BasePresenceHold{}, false
		}
		for _, pn := range prNumbers {
			prKind, prState, perr := c.probe.IssueOrPRState(ctx, owner, repo, pn)
			if perr != nil {
				c.logProbeError("IssueOrPRState", strconv.Itoa(pn), perr)
				continue
			}
			if prKind == "pr" && prState == "open" {
				return BasePresenceHold{
					Held:   true,
					Reason: fmt.Sprintf("referenced issue #%d's attached PR #%d is still open (not merged)", n, pn),
				}, true
			}
		}
		return BasePresenceHold{}, false

	default:
		return BasePresenceHold{}, false
	}
}

// ghCLIBasePresenceProbe is the default fallback BasePresenceProbe: shells
// out to `gh`, the same idiom used by ghCLIIssueStateChecker (issue_state.go)
// for repos with no registered SDK-backed probe.
type ghCLIBasePresenceProbe struct{}

// ghCLIViewState runs `gh <kind> view <number> --repo owner/repo --json
// state` and reports the parsed state, lower-cased to match
// BasePresenceProbe's "open"/"closed"/"merged" convention. found is false
// when the command failed outright (most commonly: number doesn't resolve
// as this kind — `gh` reports "no <kind>s found" with the same exit code a
// genuine transport error would use, so the two aren't distinguishable from
// the exit code alone); err is only non-nil for a genuine parse failure of
// output the command DID produce, and for a command that never started without
// the GitHub credential of the daemon.
func ghCLIViewState(ctx context.Context, kind, owner, repo string, number int) (state string, found bool, err error) {
	args := []string{kind, "view", strconv.Itoa(number), "--repo", owner + "/" + repo, "--json", "state"}
	cmd := withGhCredentials(ctx, exec.CommandContext(ctx, "gh", args...))
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if runErr := cmd.Run(); runErr != nil {
		if isDaemonCredentialError(runErr) {
			return "", false, runErr
		}
		return "", false, nil
	}

	var resp struct {
		State string `json:"state"`
	}
	if jsonErr := json.Unmarshal(stdout.Bytes(), &resp); jsonErr != nil {
		return "", false, fmt.Errorf("parse gh %s view output: %w", kind, jsonErr)
	}
	return strings.ToLower(strings.TrimSpace(resp.State)), true, nil
}

// IssueOrPRState implements BasePresenceProbe by trying `gh pr view` first
// (a dependency ref is far more often a PR than a bare issue for a
// "prerequisite not landed" check), falling back to `gh issue view` when
// the number isn't a PR. Never shells out during `go test`.
func (ghCLIBasePresenceProbe) IssueOrPRState(ctx context.Context, owner, repo string, number int) (kind, state string, err error) {
	if testing.Testing() {
		return "", "", fmt.Errorf("ghCLIBasePresenceProbe: shellout disabled under go test")
	}

	if s, ok, verr := ghCLIViewState(ctx, "pr", owner, repo, number); verr != nil {
		return "", "", fmt.Errorf("gh pr view %d in %s/%s: %w", number, owner, repo, verr)
	} else if ok {
		return "pr", s, nil
	}

	s, ok, verr := ghCLIViewState(ctx, "issue", owner, repo, number)
	if verr != nil {
		return "", "", fmt.Errorf("gh issue view %d in %s/%s: %w", number, owner, repo, verr)
	}
	if !ok {
		return "", "", fmt.Errorf("number %d not found as PR or issue in %s/%s", number, owner, repo)
	}
	return "issue", s, nil
}

// LinkedPRNumbers implements BasePresenceProbe via the GitHub Search API
// (`gh api search/issues`, the same REST surface
// adapters/github.Client.SearchPRsForIssue queries) as the candidate source
// — every PR that mentions issueNumber in its title/body/comments — then
// keeps only candidates that actually deliver the issue (PRDeliversIssue,
// read via `gh pr view`). A lookup error on one candidate drops that
// candidate (logged at Warn); it never produces a hold. Never shells out
// during `go test`.
func (ghCLIBasePresenceProbe) LinkedPRNumbers(ctx context.Context, owner, repo string, issueNumber int) ([]int, error) {
	if testing.Testing() {
		return nil, fmt.Errorf("ghCLIBasePresenceProbe: shellout disabled under go test")
	}

	query := fmt.Sprintf("repo:%s/%s is:pr #%d", owner, repo, issueNumber)
	args := []string{"api", "search/issues", "-f", "q=" + query, "--jq", ".items[].number"}
	cmd := withGhCredentials(ctx, exec.CommandContext(ctx, "gh", args...))
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("gh api search/issues (linked PRs for #%d in %s/%s): %w (stderr: %s)", issueNumber, owner, repo, err, stderr.String())
	}

	var numbers []int
	for _, line := range strings.Split(strings.TrimSpace(stdout.String()), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		n, perr := strconv.Atoi(line)
		if perr != nil {
			continue
		}
		head, body, closing, verr := ghCLIPRDeliveryFields(ctx, owner, repo, n)
		if verr != nil {
			slog.Warn("base-presence: dropping candidate PR, delivery lookup failed",
				slog.Int("pr", n), slog.Int("issue", issueNumber), slog.Any("error", verr))
			continue
		}
		if PRDeliversIssue(head, body, closing, issueNumber) {
			numbers = append(numbers, n)
		}
	}
	return numbers, nil
}

// ghCLIPRDeliveryFields reads the three PRDeliversIssue inputs for PR
// `number` with a single `gh pr view --json headRefName,body,
// closingIssuesReferences`. References from other repositories are dropped
// when gh reports the repository, since a bare number there names a
// different issue.
func ghCLIPRDeliveryFields(ctx context.Context, owner, repo string, number int) (head, body string, closing []int, err error) {
	args := []string{"pr", "view", strconv.Itoa(number), "--repo", owner + "/" + repo, "--json", "headRefName,body,closingIssuesReferences"}
	cmd := withGhCredentials(ctx, exec.CommandContext(ctx, "gh", args...))
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if runErr := cmd.Run(); runErr != nil {
		return "", "", nil, fmt.Errorf("gh pr view %d in %s/%s: %w (stderr: %s)", number, owner, repo, runErr, stderr.String())
	}
	var resp struct {
		HeadRefName             string `json:"headRefName"`
		Body                    string `json:"body"`
		ClosingIssuesReferences []struct {
			Number     int `json:"number"`
			Repository struct {
				Name  string `json:"name"`
				Owner struct {
					Login string `json:"login"`
				} `json:"owner"`
			} `json:"repository"`
		} `json:"closingIssuesReferences"`
	}
	if jsonErr := json.Unmarshal(stdout.Bytes(), &resp); jsonErr != nil {
		return "", "", nil, fmt.Errorf("parse gh pr view %d output: %w", number, jsonErr)
	}
	for _, ref := range resp.ClosingIssuesReferences {
		if ref.Repository.Name != "" &&
			(!strings.EqualFold(ref.Repository.Name, repo) || !strings.EqualFold(ref.Repository.Owner.Login, owner)) {
			continue
		}
		closing = append(closing, ref.Number)
	}
	return resp.HeadRefName, resp.Body, closing, nil
}

// PRDeliversIssue reports whether a pull request delivers issue
// `issueNumber` (GH-5985), as opposed to merely mentioning it. It holds when
// any of three rules matches: (1) issueNumber is in closingRefs (GitHub's
// closingIssuesReferences for the PR); (2) body carries a closing keyword
// for #issueNumber — close/closes/closed, fix/fixes/fixed,
// resolve/resolves/resolved, case-insensitive, optional colon; or (3)
// headBranch is pilot/GH-<issueNumber> or starts with
// pilot/GH-<issueNumber>- (the boundary keeps pilot/GH-51 from matching
// issue 5). Exported because the composition root (cmd/pilot) applies it;
// the executor package cannot import the GitHub adapter or autopilot, so the
// closing-reference regex lives here.
func PRDeliversIssue(headBranch, body string, closingRefs []int, issueNumber int) bool {
	for _, n := range closingRefs {
		if n == issueNumber {
			return true
		}
	}
	branch := fmt.Sprintf("pilot/GH-%d", issueNumber)
	if headBranch == branch || strings.HasPrefix(headBranch, branch+"-") {
		return true
	}
	re := regexp.MustCompile(fmt.Sprintf(`(?i)\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?)\s*:?\s*#%d\b`, issueNumber))
	return re.MatchString(body)
}

// FileExistsOnDefaultBranch implements BasePresenceProbe via `gh api
// repos/<owner>/<repo>/contents/<path>` (no ref query param, so this reads
// the repo's default branch). A 404 means the path is genuinely absent
// (returns false, nil error); any other failure is a real lookup error.
func (ghCLIBasePresenceProbe) FileExistsOnDefaultBranch(ctx context.Context, owner, repo, path string) (bool, error) {
	if testing.Testing() {
		return false, fmt.Errorf("ghCLIBasePresenceProbe: shellout disabled under go test")
	}

	args := []string{"api", fmt.Sprintf("repos/%s/%s/contents/%s", owner, repo, path)}
	cmd := withGhCredentials(ctx, exec.CommandContext(ctx, "gh", args...))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if strings.Contains(stderr.String(), "404") {
			return false, nil
		}
		return false, fmt.Errorf("gh api repos/%s/%s/contents/%s: %w (stderr: %s)", owner, repo, path, err, stderr.String())
	}
	return true, nil
}

// RegisterBasePresenceProbe registers a BasePresenceProbe under an explicit
// key ("adapter:owner/repo"), mirroring RegisterIssueStateChecker
// (issue_state.go). Registrations happen once at startup, so concurrent
// tasks from different repos can never observe another repo's probe.
func (r *Runner) RegisterBasePresenceProbe(key string, probe BasePresenceProbe) {
	r.basePresenceProbesMu.Lock()
	defer r.basePresenceProbesMu.Unlock()
	if r.basePresenceProbes == nil {
		r.basePresenceProbes = make(map[string]BasePresenceProbe)
	}
	r.basePresenceProbes[key] = probe
}

// basePresenceProbeFor returns the registered probe for key, or nil.
func (r *Runner) basePresenceProbeFor(key string) BasePresenceProbe {
	r.basePresenceProbesMu.RLock()
	defer r.basePresenceProbesMu.RUnlock()
	return r.basePresenceProbes[key]
}

// checkBasePresence resolves (owner, repo) for task/projectPath (mirroring
// fetchIssueState's resolution order, issue_state.go), then resolves the
// BasePresenceProbe registered for that repo (falling back to the gh-CLI
// probe when none is registered) and runs basePresenceChecker.Check. A
// package-level swappable var — mirroring fetchIssueState and
// mergedPRPreflightCheck (dispatcher.go) — so dispatcher.go's claim-path
// check and tests both call the exact same entry point instead of tests
// wiring a real git remote plus a registered probe per case.
//
// Returns a non-nil error only when (owner, repo) could not be resolved at
// all — the caller (ProjectWorker.processQueue) logs that as a fail-open
// warning and proceeds, exactly like the GH-4656 fetchIssueState guard. A
// per-ref/per-path probe error is logged and swallowed internally by
// basePresenceChecker.Check (fail-open there too), since no single
// "the check failed" signal is worth surfacing for that case.
var checkBasePresence = func(ctx context.Context, runner *Runner, task *Task, projectPath string, refs []int, paths []string) (BasePresenceHold, error) {
	if len(refs) == 0 && len(paths) == 0 {
		return BasePresenceHold{}, nil
	}

	owner, repo, err := resolveOwnerRepoForBasePresence(ctx, task, projectPath)
	if err != nil {
		return BasePresenceHold{}, err
	}

	var log *slog.Logger
	if runner != nil {
		log = runner.log
	}
	probe := selectBasePresenceProbe(ctx, runner, task, projectPath, owner, repo)

	hold := basePresenceChecker{probe: probe, log: log}.Check(ctx, owner, repo, refs, paths)
	if hold.Held && task.SourceAdapter != "" && task.SourceAdapter != "github" {
		hold.Reason += nonGitHubHoldReleaseNote
	}
	return hold, nil
}

// nonGitHubHoldReleaseNote is appended to the hold reason for tasks from a
// non-GitHub adapter (GH-5608). Decision: the live-body refresh in the
// dispatcher is gated to the github adapter and the hold-cap escalation labels
// through GitHub issue APIs, so for a Linear/GitLab-sourced task neither
// "edit the issue body" nor "clear the hold label" releases the hold — only
// the path landing on the default branch does. Stating that in the reason puts
// it in the log line, the execution event and the tracker comment, instead of
// leaving the operator to discover it.
const nonGitHubHoldReleaseNote = "; editing the issue body or clearing a hold label does not release this hold for a non-GitHub task — it releases when the path lands on the default branch"

// selectBasePresenceProbe picks the probe for a task's project (GH-5601).
// Probes are only ever registered by the GitHub poller, so for a project whose
// `origin` remote lives on another forge (GitLab) the registry lookup misses
// and the old fallback ran `gh api repos/<owner>/<repo>/contents/<path>`
// against GitHub — always a 404 for a GitLab-only repo, i.e. a phantom
// "prerequisite not on main" hold. Order:
//
//  1. SourceRepo populated (a GitHub-sourced task) → GitHub behavior, unchanged.
//  2. origin remote on a non-GitHub host, or an origin URL whose host cannot be
//     parsed (file://, bare path, local mirror — GH-5608: the gh fallback maps
//     404 to "absent", the original phantom-hold bug) → localCheckoutBasePresenceProbe
//     (works for every forge, no API quota, never shells out to gh).
//  3. otherwise (no origin URL, or a parseable GitHub host) → registered
//     "github:owner/repo" probe, else the gh-CLI fallback.
func selectBasePresenceProbe(ctx context.Context, runner *Runner, task *Task, projectPath, owner, repo string) BasePresenceProbe {
	if task.SourceRepo == "" && projectPath != "" {
		if url := originURL(ctx, projectPath); url != "" {
			if host := parseRemoteHost(url); host == "" || !isGitHubHost(host) {
				p := &localCheckoutBasePresenceProbe{dir: projectPath}
				if runner != nil {
					p.log = runner.log
					p.cache = &runner.baseRefCache
				}
				return p
			}
		}
	}
	if runner != nil {
		if probe := runner.basePresenceProbeFor("github:" + owner + "/" + repo); probe != nil {
			return probe
		}
	}
	return ghCLIBasePresenceProbe{}
}

// isGitHubHost reports whether host is github.com or a GitHub Enterprise host.
func isGitHubHost(host string) bool {
	return strings.Contains(strings.ToLower(host), "github")
}

// originURL returns dir's raw `origin` remote URL ("" when it cannot be
// determined). It reads the configured URL (not `git remote get-url`, which
// expands url.<base>.insteadOf rewrites) so host classification reflects what
// the operator configured.
func originURL(ctx context.Context, dir string) string {
	out, err := gitCommand(ctx, dir, "-C", dir, "config", "--get", "remote.origin.url").Output()
	if err != nil {
		out, err = gitCommand(ctx, dir, "-C", dir, "remote", "get-url", "origin").Output()
		if err != nil {
			return ""
		}
	}
	return strings.TrimSpace(string(out))
}

// parseRemoteHost extracts the host from a git remote URL (https, ssh://, or
// scp-like git@host:path). Returns "" for bare paths / unparseable input.
func parseRemoteHost(url string) string {
	if url == "" {
		return ""
	}
	if i := strings.Index(url, "://"); i >= 0 {
		rest := url[i+3:]
		if at := strings.Index(rest, "@"); at >= 0 && at < strings.Index(rest+"/", "/") {
			rest = rest[at+1:]
		}
		if slash := strings.Index(rest, "/"); slash >= 0 {
			rest = rest[:slash]
		}
		if colon := strings.Index(rest, ":"); colon >= 0 {
			rest = rest[:colon]
		}
		return rest
	}
	if at := strings.Index(url, "@"); at >= 0 {
		if colon := strings.Index(url[at:], ":"); colon > 0 {
			return url[at+1 : at+colon]
		}
	}
	return ""
}

// pathsMissingTimeout bounds one PathsMissingOnDefaultBranch call (fetch plus
// the per-path lookups).
const pathsMissingTimeout = 20 * time.Second

// PathsMissingOnDefaultBranch returns the subset of paths that are absent from
// the default branch of the checkout at dir, in input order. It uses the same
// local-checkout probe as the dispatcher's base-presence gate, so its verdict
// matches what the gate would decide. Any lookup error (fetch failure, no
// resolvable default branch, timeout) returns (nil, err) so callers fail open
// instead of treating an unanswered question as "missing".
func PathsMissingOnDefaultBranch(ctx context.Context, dir string, paths []string) ([]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, pathsMissingTimeout)
	defer cancel()
	probe := &localCheckoutBasePresenceProbe{dir: dir}
	var missing []string
	for _, p := range paths {
		exists, err := probe.FileExistsOnDefaultBranch(ctx, "", "", p)
		if err != nil {
			return nil, err
		}
		if !exists {
			missing = append(missing, p)
		}
	}
	return missing, nil
}

// baseRefCacheTTL bounds how long a fetched default-branch ref is reused per
// project (GH-5608). The probe is constructed per checkBasePresence call, so
// without a runner-level cache every queued task in a project fetched origin
// on every tick (a 60s-capped network round trip, serialized in the project
// worker). 90s keeps it to one round trip per project per tick while a landed
// path is still seen within about one extra tick.
const baseRefCacheTTL = 90 * time.Second

// localProbeFetchTimeout caps the origin fetch. The fetch uses the login of the
// host, and the token of the daemon only when that is its one login
// (WithDaemonGitCredentials).
const localProbeFetchTimeout = 60 * time.Second

// localProbeFetchOrigin fetches origin in dir. Package-level seam so tests can
// count fetches without a network.
var localProbeFetchOrigin = func(ctx context.Context, dir string) error {
	fctx, cancel := context.WithTimeout(ctx, localProbeFetchTimeout)
	defer cancel()
	cmd := WithDaemonGitCredentials(fctx, gitCommand(fctx, dir, "-C", dir, "fetch", "-q", "origin"))
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git fetch origin in %s: %w (output: %s)", dir, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// baseRefCache caches the resolved default-branch ref (or the resolve error)
// per project path for baseRefCacheTTL. The zero value is ready to use.
type baseRefCache struct {
	mu      sync.Mutex
	entries map[string]*baseRefEntry
}

type baseRefEntry struct {
	mu  sync.Mutex // held across the fetch so concurrent callers share one
	ref string
	err error
	at  time.Time
}

func (c *baseRefCache) entry(dir string) *baseRefEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]*baseRefEntry)
	}
	e := c.entries[dir]
	if e == nil {
		e = &baseRefEntry{}
		c.entries[dir] = e
	}
	return e
}

// localCheckoutBasePresenceProbe is the forge-agnostic probe for non-GitHub
// projects (GH-5601): it fetches origin (cached per project, GH-5608) and
// answers path existence from the local object store
// (`git cat-file -e origin/<default>:<path>`). Issue/PR dependency refs
// ("Depends on: #N") are GitHub numbers and cannot be resolved without a forge
// API, so they are reported as unknown (no hold).
type localCheckoutBasePresenceProbe struct {
	dir string
	log *slog.Logger
	// cache is shared across probes (the runner's); nil falls back to a
	// probe-local cache.
	cache *baseRefCache

	ownCache baseRefCache
}

func (p *localCheckoutBasePresenceProbe) IssueOrPRState(context.Context, string, string, int) (string, string, error) {
	return "", "", nil
}

func (p *localCheckoutBasePresenceProbe) LinkedPRNumbers(context.Context, string, string, int) ([]int, error) {
	return nil, nil
}

// prepare fetches origin and resolves the default-branch ref, at most once per
// project per baseRefCacheTTL. A done context is returned as an error and is
// never cached or mistaken for an answer about the repo (GH-5608).
func (p *localCheckoutBasePresenceProbe) prepare(ctx context.Context) (string, error) {
	c := p.cache
	if c == nil {
		c = &p.ownCache
	}
	e := c.entry(p.dir)
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.at.IsZero() && time.Since(e.at) < baseRefCacheTTL {
		return e.ref, e.err
	}

	ref, err := p.resolve(ctx)
	if ctx.Err() != nil {
		if err == nil {
			err = ctx.Err()
		}
		return "", err
	}
	e.ref, e.err, e.at = ref, err, time.Now()
	return ref, err
}

func (p *localCheckoutBasePresenceProbe) resolve(ctx context.Context) (string, error) {
	if err := localProbeFetchOrigin(ctx, p.dir); err != nil {
		return "", err
	}
	candidates := []string{}
	out, err := gitCommand(ctx, p.dir, "-C", p.dir, "symbolic-ref", "--short", "refs/remotes/origin/HEAD").Output()
	if err == nil {
		if ref := strings.TrimSpace(string(out)); ref != "" {
			candidates = append(candidates, ref)
		}
	} else if ctx.Err() != nil {
		return "", fmt.Errorf("git symbolic-ref in %s: %w", p.dir, ctx.Err())
	}
	candidates = append(candidates, "origin/main", "origin/master")
	for _, ref := range candidates {
		rerr := gitCommand(ctx, p.dir, "-C", p.dir, "rev-parse", "--verify", "--quiet", ref+"^{commit}").Run()
		if rerr == nil {
			return ref, nil
		}
		if ctx.Err() != nil {
			return "", fmt.Errorf("git rev-parse %s in %s: %w", ref, p.dir, ctx.Err())
		}
	}
	return "", fmt.Errorf("cannot resolve origin default branch in %s", p.dir)
}

// FileExistsOnDefaultBranch implements BasePresenceProbe. A failure to fetch or
// to resolve the default branch, or a done context, is a lookup error (the
// checker fails open); once the ref resolves, a cat-file exit error on a live
// context means the path is genuinely absent.
func (p *localCheckoutBasePresenceProbe) FileExistsOnDefaultBranch(ctx context.Context, _, _, path string) (bool, error) {
	ref, err := p.prepare(ctx)
	if err != nil {
		return false, err
	}
	err = gitCommand(ctx, p.dir, "-C", p.dir, "cat-file", "-e", ref+":"+path).Run()
	if err == nil {
		return true, nil
	}
	// A process killed by context cancellation also yields an *exec.ExitError
	// ("signal: killed"), so the context must be checked before classifying.
	if ctx.Err() != nil {
		return false, fmt.Errorf("git cat-file -e %s:%s: %w", ref, path, ctx.Err())
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return false, nil
	}
	return false, fmt.Errorf("git cat-file -e %s:%s: %w", ref, path, err)
}
