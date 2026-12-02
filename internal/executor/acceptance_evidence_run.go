package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/qf-studio/pilot/internal/executor/secretpatterns"
	"github.com/qf-studio/pilot/internal/typesafe"
)

// AcceptanceCommandRunner runs an evidence command in dir and returns its
// combined stdout+stderr. Injected (rather than calling exec.Command
// directly) so pattern-detection callers can unit-test the paste-output and
// mutation harnesses with a fake double instead of a real subprocess.
type AcceptanceCommandRunner interface {
	RunCommand(ctx context.Context, dir, command string) (output string, err error)
}

// acceptanceEvidenceEnvAllowlist is the exhaustive set of env var names
// forwarded into an evidence/mutation-test command's environment (GH-5437).
// PR #5436 ran commands with the daemon's full process environment — on a
// public repo, an issue-authored `env` acceptance item published every
// credential the daemon held. Everything not on this list (every API key,
// token, and cloud credential the daemon process holds) is simply absent,
// not merely hidden: cmd.Env is built from scratch, never copied from
// os.Environ().
var acceptanceEvidenceEnvAllowlist = []string{
	"PATH", "HOME", "TMPDIR", "LANG",
	"GOPATH", "GOCACHE", "GOFLAGS", "GOMODCACHE",
	"NODE_ENV", "CI",
}

// sanitizedAcceptanceEnv builds a fresh environment containing only the
// values of acceptanceEvidenceEnvAllowlist entries that are actually set in
// the daemon's own environment — never a copy of os.Environ().
func sanitizedAcceptanceEnv() []string {
	env := make([]string, 0, len(acceptanceEvidenceEnvAllowlist))
	for _, name := range acceptanceEvidenceEnvAllowlist {
		if v, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+v)
		}
	}
	return env
}

// firstCommandToken returns the first whitespace-delimited token of
// command, or "" for a blank/whitespace-only command.
func firstCommandToken(command string) string {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

// isCommandAllowed reports whether command's first token is in allowed
// (GH-5437's command allowlist). An evidence command is only ever spawned
// when this returns true.
func isCommandAllowed(command string, allowed []string) bool {
	first := firstCommandToken(command)
	if first == "" {
		return false
	}
	for _, a := range allowed {
		if first == a {
			return true
		}
	}
	return false
}

// shellOperatorNotVerifiedReason is the Not-verified reason reported when an
// evidence command contains a shell control character or expansion sequence
// (GH-5442).
const shellOperatorNotVerifiedReason = "Not verified: shell operators are not allowed in evidence commands"

// disallowedShellOperatorBytes are the single-byte shell control characters
// GH-5442 refuses outright: `;` `&` `|` (sequencing/piping), a backtick
// (command substitution), `>` `<` (redirection), and a literal newline.
var disallowedShellOperatorBytes = []byte{';', '&', '|', '`', '>', '<', '\n'}

// disallowedShellOperatorSequences are the multi-byte expansion sequences
// GH-5442 refuses outright: `$(` (command substitution) and `${`
// (parameter expansion).
var disallowedShellOperatorSequences = []string{"$(", "${"}

// hasDisallowedShellOperators reports whether command contains any shell
// control character or expansion sequence GH-5442 refuses to run.
//
// GH-5442: isCommandAllowed only ever checked the first whitespace-delimited
// token, and the runner then handed the whole line to `sh -c` — so
// `go test ./... && echo second`, `make $(echo build)`, and
// `npm test | tee out.txt` all passed the allowlist and ran through a real
// shell, which interpreted everything after the allowlisted first token.
// This check runs before the allowlist check and before the command is ever
// tokenized, so a rejected command is never spawned.
//
// GH-6887: a byte or sequence inside a single-quoted span is not counted, so
// `go test -run 'TestA|TestB' ./...` is accepted. Inside single quotes a POSIX
// shell gives no character a special meaning, and splitCommandFields keeps
// the span as one argument. A double-quoted span is scanned as before, a
// newline is refused everywhere, and a single quote with no closing quote is
// refused.
func hasDisallowedShellOperators(command string) bool {
	masked, ok := maskSingleQuotedSpans(command)
	if !ok {
		return true
	}
	for _, b := range disallowedShellOperatorBytes {
		if strings.IndexByte(masked, b) >= 0 {
			return true
		}
	}
	for _, seq := range disallowedShellOperatorSequences {
		if strings.Contains(masked, seq) {
			return true
		}
	}
	return hasShellCommentStart(masked)
}

// maskSingleQuotedSpans returns command with each byte inside a single-quoted
// span replaced by a neutral byte, except a newline, which is kept so it is
// still refused. Quote spans are tracked the way splitCommandFields tracks
// them: a single quote inside a double-quoted span opens no span. ok is false
// when a single quote has no closing quote.
func maskSingleQuotedSpans(command string) (masked string, ok bool) {
	out := []byte(command)
	var quote byte
	for i := 0; i < len(out); i++ {
		c := out[i]
		switch {
		case quote == '\'':
			if c == '\'' {
				quote = 0
			} else if c != '\n' {
				out[i] = '_'
			}
		case quote == '"':
			if c == '"' {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		}
	}
	if quote == '\'' {
		return "", false
	}
	return string(out), true
}

// hasShellCommentStart reports whether command contains a `#` that would
// start a shell comment: at the very start of command, or preceded by a
// space or tab. hasDisallowedShellOperators passes the command with its
// single-quoted spans masked, so a `#` inside single quotes is no comment
// start (GH-6887).
func hasShellCommentStart(command string) bool {
	if strings.HasPrefix(command, "#") {
		return true
	}
	for i := 1; i < len(command); i++ {
		if command[i] != '#' {
			continue
		}
		if prev := command[i-1]; prev == ' ' || prev == '\t' {
			return true
		}
	}
	return false
}

// validateEvidenceCommand checks command against the GH-5442 shell-operator
// refusal and then the GH-5437 command allowlist, in that order, before it
// is ever tokenized or handed to the injected AcceptanceCommandRunner.
// Returns "" when command is clear to run, or the Not-verified reason to
// report instead.
func validateEvidenceCommand(command string, allowed []string) string {
	if hasDisallowedShellOperators(command) {
		return shellOperatorNotVerifiedReason
	}
	if !isCommandAllowed(command, allowed) {
		return "command not in allowlist"
	}
	return ""
}

// splitCommandFields splits command into argv fields the way a POSIX shell
// would for a simple word list: whitespace-separated tokens, with single-
// and double-quoted spans kept intact and their quotes stripped (so
// `go test -run '^TestMain$' ./...` keeps `^TestMain$` as one argument).
// Deliberately not a full shell parser: no variable/command expansion, no
// globbing, and no backslash escapes are interpreted — GH-5442 already
// refuses any command containing an expansion sequence or control character
// via hasDisallowedShellOperators before this ever runs, so the only syntax
// left to understand is quoting and whitespace.
func splitCommandFields(command string) ([]string, error) {
	var fields []string
	var current strings.Builder
	hasCurrent := false
	var quote byte

	for i := 0; i < len(command); i++ {
		c := command[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				current.WriteByte(c)
			}
		case c == '\'' || c == '"':
			quote = c
			hasCurrent = true
		case c == ' ' || c == '\t':
			if hasCurrent {
				fields = append(fields, current.String())
				current.Reset()
				hasCurrent = false
			}
		default:
			current.WriteByte(c)
			hasCurrent = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("unterminated %c quote in command", quote)
	}
	if hasCurrent {
		fields = append(fields, current.String())
	}
	return fields, nil
}

// acceptanceCommandTimeoutError is returned by shellAcceptanceCommandRunner
// when a command is killed for exceeding its per-command timeout, so
// callers can report the GH-5437-specified "timed out after <d>" reason
// verbatim instead of a generic execution-error wrapper.
type acceptanceCommandTimeoutError struct {
	timeout time.Duration
}

func (e *acceptanceCommandTimeoutError) Error() string {
	return fmt.Sprintf("timed out after %s", e.timeout)
}

// shellAcceptanceCommandRunner is the real AcceptanceCommandRunner, used in
// production. Commands are the issue author's own acceptance-criteria text
// (untrusted — GH-5437 is precisely about not trusting it), so unlike
// pre-GH-5437 this runner (a) only ever receives commands the caller has
// already validated (GH-5442: no shell operators, GH-5437: allowlisted
// first token), (b) never inherits the daemon's process environment, and
// (c) enforces its own timeout independent of the task's remaining context
// budget. Its name predates GH-5442 (no shell is involved any more) but is
// kept to avoid a mechanical rename across every call site.
type shellAcceptanceCommandRunner struct {
	// timeout bounds a single command's runtime. <= 0 falls back to
	// defaultAcceptanceEvidenceCommandTimeout.
	timeout time.Duration
}

func (r shellAcceptanceCommandRunner) RunCommand(ctx context.Context, dir, command string) (string, error) {
	// GH-5442: no shell. Commands used to run through `sh -c`, so an
	// allowlisted first token ("go") with a shell operator anywhere else in
	// the line ("go test ./... && echo second") was interpreted by the
	// shell. Callers already refuse operator-bearing commands before this
	// is ever invoked (validateEvidenceCommand); splitting into argv here
	// and exec'ing directly means even a command that slipped past that
	// check would be spawned as a single literal argument list, never
	// interpreted.
	argv, err := splitCommandFields(command)
	if err != nil {
		return "", err
	}
	if len(argv) == 0 {
		return "", errors.New("empty command")
	}

	timeout := r.timeout
	if timeout <= 0 {
		timeout = defaultAcceptanceEvidenceCommandTimeout
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd, err := evidenceCommand(cctx, dir, argv)
	if err != nil {
		return "", err
	}

	// GH-5437: own process group so a timeout (or outer ctx cancellation)
	// reaches every child the command forks, not just the tracked "sh" PID
	// — same fix class as GH-4503 elsewhere in this package.
	configureProcessGroup(cmd)
	cmd.Cancel = func() error {
		return killProcessGroup(cmd, syscall.SIGKILL)
	}

	out, err := cmd.CombinedOutput()
	if cctx.Err() == context.DeadlineExceeded {
		return string(out), &acceptanceCommandTimeoutError{timeout: timeout}
	}
	return string(out), err
}

// evidenceCommand builds the command of RunCommand in dir with the
// environment of sanitizedAcceptanceEnv. With run_as_user set (TASK-651) it
// runs as the agent user through agentCommand, still as argv with no shell
// (GH-5442), and setAgentEnvIn applies the allowlist of the agent user to that
// environment: the code of the agent never runs as the daemon user. With the
// option empty it is the exec.CommandContext of today.
func evidenceCommand(ctx context.Context, dir string, argv []string) (*exec.Cmd, error) {
	if runAsSettingsNow() == nil {
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) // #nosec G204 -- argv[0] was already allowlist-checked by the caller, and no shell is invoked, so no operator or expansion sequence in the remaining arguments can be interpreted.
		cmd.Dir = dir
		cmd.Env = sanitizedAcceptanceEnv()
		return cmd, nil
	}
	cmd, err := agentCommand(ctx, argv[0], argv[1:]...)
	if err != nil {
		return nil, err
	}
	cmd.Dir = dir
	setAgentToolEnvIn(cmd, sanitizedAcceptanceEnv(), dir)
	return cmd, nil
}

// finalizeEvidenceOutput trims output to the PR-body line cap and then
// redacts it (GH-5437) — the last step before any captured output is
// embedded.
func finalizeEvidenceOutput(output string) string {
	return redactOutputForEvidence(trimOutputForEvidence(output))
}

// runPasteOutputItem runs every command extracted from a paste-output
// acceptance item and captures its trimmed, redacted output.
//
// GH-5437: every command is checked against allowedCommands before this
// function ever calls runner.RunCommand — a disallowed command aborts the
// whole item as Not-verified without spawning anything (not just the
// disallowed command; the item's other commands are skipped too, so a
// single injected `env` can't hide behind a legitimate `go test` in the
// same acceptance item).
//
// An item with zero parsed commands, or whose every allowed command hit a
// real execution error (binary missing, timeout — as opposed to a non-zero
// exit code, which is a legitimate result worth pasting), is reported as
// Not-verified rather than silently dropped.
func runPasteOutputItem(ctx context.Context, runner AcceptanceCommandRunner, dir string, item AcceptanceItem, allowedCommands []string) AcceptanceEvidenceResult {
	return runPasteOutputItemReusing(ctx, runner, dir, item, allowedCommands, nil)
}

// runPasteOutputItemReusing is runPasteOutputItem with GH-5867 quality-gate
// reuse: a command whose argv matches a passed gate in gateOutputs renders
// that gate's captured output (trimmed and redacted like any other) instead
// of being executed again. A ctx that expires between commands skips the
// remaining ones with the budget-exhausted reason rather than spawning them.
func runPasteOutputItemReusing(ctx context.Context, runner AcceptanceCommandRunner, dir string, item AcceptanceItem, allowedCommands []string, gateOutputs evidenceGateOutputs) AcceptanceEvidenceResult {
	result := AcceptanceEvidenceResult{Item: item}

	if len(item.Commands) == 0 {
		result.NotVerifiedReason = "no commands parsed from acceptance item (expected an inline `command`)"
		return result
	}

	for _, command := range item.Commands {
		if reason := validateEvidenceCommand(command, allowedCommands); reason != "" {
			result.NotVerifiedReason = reason
			return result
		}
	}

	var lastErr error
	allErrored := true
	for _, command := range item.Commands {
		if out, ok := gateOutputs.lookup(command); ok {
			result.Commands = append(result.Commands, AcceptanceCommandResult{
				Command: command, Output: finalizeEvidenceOutput(out), FromQualityGate: true,
			})
			allErrored = false
			continue
		}
		if ctx.Err() != nil {
			lastErr = errEvidenceBudgetExhausted
			result.Commands = append(result.Commands, AcceptanceCommandResult{
				Command: command, Output: evidenceBudgetExhaustedReason, Err: evidenceBudgetExhaustedReason,
			})
			continue
		}
		started := time.Now()
		out, err := runner.RunCommand(ctx, dir, command)
		cr := AcceptanceCommandResult{Command: command, Output: finalizeEvidenceOutput(out)}
		var exitErr *exec.ExitError
		if err != nil && ctx.Err() != nil {
			// GH-5890: the budget (or a cancellation) ended while this command
			// was running, so its output is partial — a kill reads as a plain
			// timeout or an ExitError, neither of which may render as evidence.
			cr.Err = evidenceBudgetExhaustedReason
			lastErr = errEvidenceBudgetExhausted
		} else if err != nil && !errors.As(err, &exitErr) {
			cr.Err = redactOutputForEvidence(err.Error())
			lastErr = err
		} else {
			allErrored = false
			if exitErr != nil {
				// GH-6035: record which tests failed from the raw output, so the
				// daemon log names them even when the pasted block is trimmed.
				cr.Failed = true
				cr.ExitCode = exitErr.ExitCode()
				cr.Duration = time.Since(started)
				cr.FailedTests = evidenceFailedTestNames(out, evidenceLoggedFailedTests)
			}
		}
		result.Commands = append(result.Commands, cr)
	}

	if allErrored {
		var te *acceptanceCommandTimeoutError
		if errors.Is(lastErr, errEvidenceBudgetExhausted) {
			result.NotVerifiedReason = evidenceBudgetExhaustedReason
		} else if errors.As(lastErr, &te) {
			result.NotVerifiedReason = te.Error()
		} else {
			result.NotVerifiedReason = fmt.Sprintf("execution error running %q: %s", item.Commands[0], result.Commands[0].Err)
		}
	}
	return result
}

// runMutationItem applies a mutation-style acceptance item to the worktree
// file it names, runs the target test/package, records the outcome, and
// reverts the file byte-for-byte. Only the deterministic "delete/remove
// line N in <file>" mutation shape is applied automatically; anything else
// (GH-5438: classification no longer requires an edit-cue verb, so items
// like "drop …", "replace …", "swap …", "disable …", "move … -> TestX
// fails" now reach here as AcceptanceItemMutation too) is reported as
// Not-verified with reason "freeform mutation, run manually", per GH-5435's
// "record the gap, never omit it" requirement.
//
// GH-5437: the target file is resolved through resolveWorktreeConfinedPath
// before anything is read or written — a relative "..", an absolute path,
// or a symlink inside the worktree pointing outside it is refused with
// reason "path escapes worktree" and no filesystem access at all. The test
// command is subject to the same command allowlist as paste-output items
// (a go/vitest/pytest/cargo invocation from buildMutationTestCommand, chosen by
// detectMutationToolchain (GH-5625), so this only bites when an operator's
// allowed_commands excludes that runner).
// The file is never left mutated on disk: a read/parse/escape failure
// aborts before any write, and every path past the write — including a
// killed-by-timeout test run — reverts before returning. GH-6606: after each
// outcome restoreMutatedFile reads the file back and repairs it; a file it
// cannot repair is the result's Err, and the run stops before the push (or,
// for evidence collected at PR creation, before the PR: GH-6617).
func runMutationItem(ctx context.Context, runner AcceptanceCommandRunner, dir string, item AcceptanceItem, allowedCommands []string) AcceptanceEvidenceResult {
	result := AcceptanceEvidenceResult{Item: item}

	file, line, ok := parseLineMutation(item.MutationDescription)
	if !ok {
		// GH-5438: the item's full text (item.Text) is what
		// RenderAcceptanceEvidenceSections lists under "## Not verified" —
		// this reason is deliberately terse since the text alongside it
		// already shows the reviewer exactly what wasn't verified.
		result.NotVerifiedReason = "freeform mutation, run manually"
		return result
	}

	fullPath, err := resolveWorktreeConfinedPath(dir, file)
	if errors.Is(err, errPathEscapesWorktree) {
		result.NotVerifiedReason = "path escapes worktree"
		return result
	}
	if err != nil {
		result.NotVerifiedReason = fmt.Sprintf("could not read %s to apply mutation: %v", file, err)
		return result
	}

	// GH-6638: the type and the permission bits of the path itself, which
	// the check after the restore compares too (GH-6652: with the setuid,
	// setgid and sticky bits). A link, a directory or a device is not mutated.
	mode, err := agentLstatMode(ctx, fullPath)
	if err != nil {
		result.NotVerifiedReason = fmt.Sprintf("could not read %s to apply mutation: %v", file, err)
		return result
	}
	if !mode.IsRegular() {
		result.NotVerifiedReason = fmt.Sprintf("%s is not a regular file (%s), the mutation is not applied", file, mode.Type())
		return result
	}
	perm := mode & mutationModeBits

	// TASK-651: a path on the agent side is read as the agent user.
	original, err := agentReadFile(ctx, fullPath)
	if err != nil {
		result.NotVerifiedReason = fmt.Sprintf("could not read %s to apply mutation: %v", file, err)
		return result
	}

	mutated, err := deleteLineFromContent(string(original), line)
	if err != nil {
		result.NotVerifiedReason = fmt.Sprintf("could not apply mutation to %s: %v", file, err)
		return result
	}

	// GH-5625: pick the test command for the repo's toolchain before touching
	// the file, so an unsupported repo records the gap with the tree untouched.
	toolchain := detectMutationToolchain(dir)
	testCmd := buildMutationTestCommand(item.MutationTarget, toolchain, detectJSRunnerPrefix(dir))
	if testCmd == "" {
		result.NotVerifiedReason = noMutationToolchainReason
		return result
	}

	// GH-6606: the path the reports name, relative to dir.
	rel := file
	if resolvedDir, err := filepath.EvalSymlinks(dir); err == nil {
		if r, err := filepath.Rel(resolvedDir, fullPath); err == nil {
			rel = r
		}
	}

	// TASK-651: with run_as_user set the mutate and revert writes run as the
	// agent user (evidenceWriteFile). GH-6606: a failed write can have cut
	// the file already, so it is checked and repaired too.
	if err := mutationWriteFile(ctx, dir, fullPath, []byte(mutated), perm); err != nil {
		result.NotVerifiedReason = fmt.Sprintf("could not write mutated %s: %v", rel, err)
		if err := restoreMutatedFile(ctx, dir, fullPath, rel, original, perm, true); err != nil {
			result.Err = err
			result.NotVerifiedReason = err.Error()
		}
		return result
	}

	// Always revert, whatever the run returned — never leave the mutated
	// content on disk. GH-6606: restoreMutatedFile reads the file back and
	// repairs it, a file it cannot repair stops the run, and it does not
	// take the cancellation of ctx. GH-6638: it runs in a defer, so a panic
	// of the runner still restores the file.
	output, testErr, restoreErr := runMutationCommand(ctx, runner, dir, testCmd, allowedCommands, func() error {
		tried, _ := mutationRestoreWrite(context.WithoutCancel(ctx), dir, fullPath, rel, original, perm, false)
		return restoreMutatedFile(ctx, dir, fullPath, rel, original, perm, tried)
	})
	if restoreErr != nil {
		result.Err = restoreErr
		result.NotVerifiedReason = restoreErr.Error()
		return result
	}

	// GH-6606: a command the cancel of ctx or the end of the budget killed
	// says nothing about the mutation.
	if err := ctx.Err(); err != nil {
		result.NotVerifiedReason = evidenceContextReason(err)
		return result
	}

	var te *acceptanceCommandTimeoutError
	if errors.As(testErr, &te) {
		result.NotVerifiedReason = te.Error()
		return result
	}
	var exitErr *exec.ExitError
	if testErr != nil && !errors.As(testErr, &exitErr) {
		// A real harness failure (binary missing, not allowlisted) — not
		// the expected/success case of the target test failing.
		result.NotVerifiedReason = fmt.Sprintf("could not run %q: %v", testCmd, testErr)
		return result
	}

	trimmed := finalizeEvidenceOutput(output)
	failing := extractFailingTests(output, toolchain)
	if len(failing) == 0 && exitErr != nil {
		// GH-5627: the runner exited non-zero but no parser recognised a
		// failure line. That is still a kill, not a vacuous pin — record it
		// (Output carries the real run) instead of NoTestFailed.
		failing = []string{unparsedFailingTest}
	}
	mo := &MutationOutcome{
		Description: item.MutationDescription,
		Target:      item.MutationTarget,
		Output:      trimmed,
	}
	if len(failing) == 0 {
		mo.NoTestFailed = true
	} else {
		mo.FailingTests = failing
	}
	result.MutationOutcome = mo
	return result
}

// runMutationCommand runs testCmd for a mutation line and then restore, in a
// defer (GH-6638): a panic of the runner still restores the file and goes on
// after it.
func runMutationCommand(ctx context.Context, runner AcceptanceCommandRunner, dir, testCmd string, allowedCommands []string, restore func() error) (output string, testErr, restoreErr error) {
	defer func() { restoreErr = restore() }()
	if reason := validateEvidenceCommand(testCmd, allowedCommands); reason != "" {
		return "", errors.New(reason), nil
	}
	output, testErr = runner.RunCommand(ctx, dir, testCmd)
	return output, testErr, nil
}

// mutationRestoreTimeout bounds the check and the repair of the file of a
// mutation line (GH-6606).
const mutationRestoreTimeout = 2 * time.Minute

// mutationWriteFile is the write of the mutate and the restore steps of a
// mutation line to path, a file under the task directory dir; a seam for the
// tests of the repair (GH-6606). With the option empty the write goes through
// the workspace root (mutationRootWriteFile, GH-6664).
var mutationWriteFile = mutationRootWriteFile

// mutationRecreateFile is the restore of a path that is no longer the regular
// file of the first permission bits (GH-6638): it removes the path and makes a
// new regular file, never a write through a link. With the option empty it goes
// through the workspace root (mutationRootRecreateFile, GH-6664).
var mutationRecreateFile = mutationRootRecreateFile

// mutationModeBits are the bits of the mode of the file of a mutation line
// that are read, compared and set back: the permission bits with the setuid,
// setgid and sticky bits (GH-6652).
const mutationModeBits = os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky

// mutationGitCommand builds a git command of the repair in dir, with the
// hooks-off arguments and the environment of the evidence commands, never the
// full environment of the daemon: a filter program of the repository config
// runs with it (GH-6638). A path is a literal pathspec (GH-6652): a file
// a*.go never names ab.go.
func mutationGitCommand(ctx context.Context, dir string, args ...string) *exec.Cmd {
	args = append(append(secretpatterns.HooksOffArgs(), "--literal-pathspecs"), args...)
	return gitCommandInEnv(ctx, dir, sanitizedAcceptanceEnv(), args...)
}

// mutationGitCheckout runs `git checkout -- rel` in dir through the git route
// of dir; a seam for the tests of the repair (GH-6606).
var mutationGitCheckout = func(ctx context.Context, dir, rel string) error {
	cmd := mutationGitCommand(ctx, dir, "checkout", "--", rel)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git checkout -- %s: %w: %s", rel, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// mutationIndexMatches reports whether the index version of rel (`git show
// :rel`) is original (GH-6638): only then does the checkout repair keep the
// file of the agent. An uncommitted change, or any git error, is false.
func mutationIndexMatches(ctx context.Context, dir, rel string, original []byte) bool {
	cmd := mutationGitCommand(ctx, dir, "show", "--no-textconv", ":"+filepath.ToSlash(rel))
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return false
	}
	return bytes.Equal(stdout.Bytes(), original)
}

// mutationLeftChangedError is the Err of the result of a mutation line whose
// file could not be brought back to its first content (GH-6606): no later
// acceptance line runs and the run stops before the pre-PR review, its fix
// rounds and the push; at PR creation the run fails without a PR
// (evidenceLeftChangedAtPRCreation, GH-6617), and a hold opens none
// (evidenceLeftChangedOnHold). File is relative to the task directory. The
// Error text is neutral (GH-6664): each path adds what happens there.
type mutationLeftChangedError struct {
	File string
	// LeftWorkspace is set when the path of the file resolved outside the
	// task directory at the restore (GH-6652).
	LeftWorkspace bool
	// WriteTried is set when the restore tried a write of the file before the
	// path was found outside the task directory (GH-6664): the text then does
	// not say that nothing was written through it.
	WriteTried bool
	// restore runs the check and the repair of the file again on ctx
	// (putBackEvidenceLeftChanged); nil when there is none.
	restore func(ctx context.Context) error
}

func (e *mutationLeftChangedError) Error() string {
	return fmt.Sprintf("acceptance evidence left %s changed%s", e.File, e.leftWorkspaceText())
}

// leftWorkspaceText is the part of the texts of e that says the path left
// the workspace, or "".
func (e *mutationLeftChangedError) leftWorkspaceText() string {
	switch {
	case !e.LeftWorkspace:
		return ""
	case e.WriteTried:
		return " (the path left the workspace)"
	default:
		return " (the path left the workspace, nothing was written through it)"
	}
}

// mutationConfinedPath resolves the path of the file of a mutation line again
// (GH-6652), with the rule of resolveWorktreeConfinedPath for its directory:
// the command can have replaced a parent directory by a link. fullPath is the
// path of the first resolution, rel its form relative to dir. The last
// component is not resolved: the writes and the check never follow a link
// there. A directory outside dir is errPathEscapesWorktree.
func mutationConfinedPath(dir, fullPath, rel string) (string, error) {
	parent, err := resolveWorktreeConfinedPath(dir, filepath.Dir(rel))
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, filepath.Base(fullPath)), nil
}

// mutationRestoreWrite writes original back to the file of a mutation line
// (GH-6638), at the path mutationConfinedPath gives (GH-6652): a path outside
// dir is an error and nothing is written. A path that is no longer a regular
// file (a link, a directory) is never written through, it is removed and made
// again (mutationRecreateFile). With strict set a regular file whose mode is
// not perm is made again too: the repair after a failed check. tried reports
// whether a write was tried (GH-6664).
func mutationRestoreWrite(ctx context.Context, dir, fullPath, rel string, original []byte, perm os.FileMode, strict bool) (tried bool, err error) {
	path, err := mutationConfinedPath(dir, fullPath, rel)
	if err != nil {
		return false, err
	}
	mode, err := agentLstatMode(ctx, path)
	if err == nil && mode.IsRegular() && (!strict || mode&mutationModeBits == perm) {
		return true, mutationWriteFile(ctx, dir, path, original, perm)
	}
	return true, mutationRecreateFile(ctx, dir, path, original, perm)
}

// restoreMutatedFile checks the file of a mutation line after each outcome
// (GH-6606): the path must be a regular file with the mode perm and the
// content original (GH-6638). When it is not, the file is repaired once
// (mutationRestoreWrite, strict); when it still differs and the index version
// of the file is original, `git checkout -- rel` runs for it (and the file is
// made again with the mode perm), and the file is checked again. A file still
// changed after that is a *mutationLeftChangedError. GH-6652: each check and
// each write resolves the path again (mutationConfinedPath); a path outside
// dir is not restored, nothing is written through it, and the error says so.
// writeTried is set when the caller tried a write of the file just before
// (GH-6664). The check does not take the cancellation of ctx (the budget
// context).
func restoreMutatedFile(ctx context.Context, dir, fullPath, rel string, original []byte, perm os.FileMode, writeTried bool) error {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), mutationRestoreTimeout)
	defer cancel()
	left := &mutationLeftChangedError{File: rel, WriteTried: writeTried}
	left.restore = func(ctx context.Context) error {
		return restoreMutatedFile(ctx, dir, fullPath, rel, original, perm, false)
	}
	confined := func() (string, bool) {
		path, err := mutationConfinedPath(dir, fullPath, rel)
		if errors.Is(err, errPathEscapesWorktree) {
			left.LeftWorkspace = true
		}
		return path, err == nil
	}
	restored := func() bool {
		path, ok := confined()
		if !ok {
			return false
		}
		mode, err := agentLstatMode(rctx, path)
		if err != nil || !mode.IsRegular() || mode&mutationModeBits != perm {
			return false
		}
		got, err := agentReadFile(rctx, path)
		return err == nil && bytes.Equal(got, original)
	}
	recreate := func() bool {
		path, ok := confined()
		if !ok {
			return false
		}
		left.WriteTried = true
		return mutationRecreateFile(rctx, dir, path, original, perm) == nil
	}
	if restored() {
		return nil
	}
	if left.LeftWorkspace {
		return left
	}
	tried, err := mutationRestoreWrite(rctx, dir, fullPath, rel, original, perm, true)
	left.WriteTried = left.WriteTried || tried
	if err == nil && restored() {
		return nil
	}
	if _, ok := confined(); ok && mutationIndexMatches(rctx, dir, rel, original) {
		// git gives the new file the bits of the umask; a new file of the
		// first content brings the first bits back.
		left.WriteTried = true
		if err := mutationGitCheckout(rctx, dir, rel); err == nil &&
			(restored() || (recreate() && restored())) {
			return nil
		}
	}
	return left
}

// evidenceLeftChanged returns the error of the first result whose mutation
// line left its file changed (GH-6606), or nil.
func evidenceLeftChanged(results []AcceptanceEvidenceResult) *mutationLeftChangedError {
	for _, res := range results {
		var lc *mutationLeftChangedError
		if errors.As(res.Err, &lc) {
			return lc
		}
	}
	return nil
}

// GH-6617: the Error line of a mutation line whose file stayed changed says
// what the run does on its path. Before the review the run stops ahead of the
// review and the push; at PR creation the branch is already pushed, so the run
// fails and no PR is created; a hold (the timeout salvage, the pre-PR hold)
// parks the task and opens no PR (GH-6664).
const (
	evidenceLeftChangedBeforeReviewLog = "Acceptance evidence left a file changed; the run stops before the review and the push"
	evidenceLeftChangedAtPRCreationLog = "Acceptance evidence left a file changed; the branch is pushed, the run fails, no PR is created"
	evidenceLeftChangedOnHoldLog       = "Acceptance evidence left a file changed; the task is held, no PR is created"
)

// evidenceLeftChangedBeforeReview is the failure text of err before the pre-PR
// review (GH-6664): the run stops ahead of the review and the push.
func evidenceLeftChangedBeforeReview(err error) string {
	return err.Error() + "; the run stops before the review and the push"
}

// evidenceLeftChangedAtPRCreation is the failure text of err on the PR creation
// path (GH-6617): it names the file and says that branch is pushed (GH-6664).
func evidenceLeftChangedAtPRCreation(err error, branch string) string {
	return fmt.Sprintf("%v; the branch %s is pushed, the run fails, no PR is created", err, branch)
}

// evidenceLeftChangedOnHold is the hold reason part of err (GH-6664): the task
// is parked under pilot-needs-human and no PR is created.
func evidenceLeftChangedOnHold(err error) string {
	return err.Error() + "; the task is held, no PR is created"
}

// logEvidenceLeftChanged writes the Error line msg for err, the error of a
// mutation line whose file stayed changed (GH-6617).
func (r *Runner) logEvidenceLeftChanged(task *Task, err error, msg string) {
	if r == nil || r.log == nil || err == nil {
		return
	}
	attrs := []any{slog.String("task_id", task.ID)}
	var lc *mutationLeftChangedError
	if errors.As(err, &lc) {
		attrs = append(attrs, slog.String("file", lc.File))
	}
	r.log.Error(msg, attrs...)
}

// putBackEvidenceLeftChanged puts the file of err, a *mutationLeftChangedError,
// back in dir (GH-6664): the epic path returns before the reset of a failed run
// without a worktree, so a changed file would stay in the shared checkout for
// the next task. The restore of the collection runs again on a fresh context;
// when it fails and the file is not changed in the index, `git checkout --
// FILE` runs with the hooks-off arguments. A path that left the workspace is
// not touched. The error is nil once the file is back.
func putBackEvidenceLeftChanged(dir string, err error) error {
	var lc *mutationLeftChangedError
	if !errors.As(err, &lc) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), mutationRestoreTimeout)
	defer cancel()
	if lc.restore != nil {
		restoreErr := lc.restore(ctx)
		if restoreErr == nil {
			return nil
		}
		if errors.As(restoreErr, &lc) && lc.LeftWorkspace {
			return restoreErr
		}
	}
	if lc.LeftWorkspace {
		return lc
	}
	if out, err := mutationGitCommand(ctx, dir, "diff", "--cached", "--quiet", "--", lc.File).CombinedOutput(); err != nil {
		return fmt.Errorf("%s is changed in the index, not checked out: %w: %s", lc.File, err, strings.TrimSpace(string(out)))
	}
	if out, err := mutationGitCommand(ctx, dir, "checkout", "--", lc.File).CombinedOutput(); err != nil {
		return fmt.Errorf("git checkout -- %s: %w: %s", lc.File, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// evidenceCancelledReason is the Not-verified reason of a line whose command
// the cancel of the evidence context ended (GH-6606).
const evidenceCancelledReason = "Not verified: evidence run cancelled"

// evidenceContextReason is the Not-verified reason for the error of a done
// evidence context: the budget ran out, or the run was cancelled.
func evidenceContextReason(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return evidenceBudgetExhaustedReason
	}
	return evidenceCancelledReason
}

// relativeToTaskDir rewrites each form of dir in reason (as given, cleaned,
// resolved) to a path relative to it (GH-6606): a reason goes into the PR
// body and never names the workspace.
func relativeToTaskDir(dir, reason string) string {
	if dir == "" || reason == "" {
		return reason
	}
	forms := []string{dir, filepath.Clean(dir)}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		forms = append(forms, resolved)
	}
	sort.Slice(forms, func(i, j int) bool { return len(forms[i]) > len(forms[j]) })
	for _, f := range forms {
		if f == "" || f == string(filepath.Separator) {
			continue
		}
		reason = strings.ReplaceAll(reason, f+string(filepath.Separator), "")
		reason = strings.ReplaceAll(reason, f, ".")
	}
	return reason
}

// appendAcceptanceEvidence appends the "## Evidence" / "## Not verified"
// sections to prBody when the acceptance-evidence gate is enabled and task
// has evidence-requiring acceptance criteria, and/or the GH-5466
// diff-coverage check (below) finds a path the issue names but the PR's
// diff doesn't touch. Called once per PR-body-assembly site, right before
// the corresponding CreatePR call, with workDir set to the same worktree
// the branch was pushed from (git.ProjectPath()).
//
// Returns prBody unchanged (byte-identical) when the gate is disabled, or
// when task has no acceptance criteria AND the diff-coverage check finds
// nothing to report — this is the flag-off / no-op contract GH-5435
// requires, extended to cover the new check without weakening it: a task
// with acceptance criteria but no named Change/Acceptance-section paths
// still produces a byte-identical result when nothing else is reported,
// since runDiffCoverageCheck below shells out to git only when
// ExtractDiffCoveragePaths finds a candidate path at all.
//
// GH-6037: cached is the optional evidence the pre-PR review already read
// (collectAcceptanceEvidenceForReview). When one is passed the commands are not
// run again and its section is appended; without one the evidence is collected
// here, as before.
//
// GH-6617: the error is the leftChanged error of the collection — a mutation
// line whose file stayed changed. Every caller handles it: on the PR creation
// paths the run fails before the PR is created.
func (r *Runner) appendAcceptanceEvidence(ctx context.Context, task *Task, workDir, prBody string, gates *QualityGatesResult, cached ...*AcceptanceEvidenceCollection) (string, error) {
	if r == nil || task == nil {
		return prBody, nil
	}

	var ev *AcceptanceEvidenceCollection
	if len(cached) > 0 {
		ev = cached[0]
	}
	if ev == nil {
		ev = r.collectAcceptanceEvidence(ctx, task, workDir, gates)
	}
	err := ev.leftChanged()
	if ev == nil || ev.Section == "" {
		return prBody, err
	}
	return strings.TrimRight(prBody, "\n") + "\n\n" + ev.Section, err
}

// collectAcceptanceEvidence classifies the acceptance criteria, runs the
// evidence items and the diff-coverage check, and renders the sections. It
// returns nil when the acceptance-evidence gate is disabled; otherwise the
// collection's Section is "" when there is nothing to report.
//
// GH-5867: the classified items run on their own budget context
// (evidenceBudgetCtx) so a slow command can never consume the time the PR
// create step needs, and a paste-output command identical to a quality gate
// that passed in this run (gates) reuses that gate's captured output.
func (r *Runner) collectAcceptanceEvidence(ctx context.Context, task *Task, workDir string, gates *QualityGatesResult) *AcceptanceEvidenceCollection {
	if r == nil || task == nil {
		return nil
	}

	var cfg *AcceptanceEvidenceConfig
	if r.config != nil {
		cfg = r.config.AcceptanceEvidence
	}
	if !cfg.IsEnabled() {
		return nil
	}
	started := time.Now()

	var results []AcceptanceEvidenceResult
	if len(task.AcceptanceCriteria) > 0 {
		var runner AcceptanceCommandRunner = shellAcceptanceCommandRunner{timeout: cfg.EffectiveCommandTimeout()}
		if r.acceptanceRunner != nil {
			runner = r.acceptanceRunner
		}
		var classifier AcceptanceClassifier = regexAcceptanceClassifier{}
		if r.acceptanceClassifier != nil {
			classifier = r.acceptanceClassifier
		}
		items, stats := classifier.Classify(ctx, task.AcceptanceCriteria)
		r.logAcceptanceClassification(task, stats)

		budgetCtx, cancel := r.evidenceBudgetCtx(ctx)
		results = runAcceptanceEvidenceItemsBudgeted(budgetCtx, runner, workDir, items, cfg.EffectiveAllowedCommands(), evidenceRunOptions{
			gateOutputs: r.evidenceGateOutputsAtHead(ctx, task, workDir, gates),
			onEvent: func(event string, index int, elapsed time.Duration) {
				r.logEvidenceEvent(task, event, index, elapsed)
			},
			onCommandFailed: func(index int, c AcceptanceCommandResult) {
				r.logEvidenceCommandFailed(task, index, c)
			},
		})
		cancel()
	}

	// GH-5466: merged into the same "## Not verified" section as the
	// classified acceptance items above, appended after them — a reviewer
	// scanning "Not verified" shouldn't have to check two separate PR-body
	// sections for the same class of gap. Reusing
	// RenderAcceptanceEvidenceSections unchanged (rather than rendering a
	// distinct section) keeps every existing acceptance-evidence test
	// green, since that function's behavior and tests are untouched by this
	// change.
	// GH-5867: git probes only — own fresh window so a deadline the evidence
	// step ran into does not silently skip the check.
	diffCtx, diffCancel := finalizeCtx(ctx, finalizeGitTimeout)
	results = append(results, runDiffCoverageCheck(diffCtx, r, task, workDir)...)
	diffCancel()

	return &AcceptanceEvidenceCollection{
		Section:  RenderAcceptanceEvidenceSections(results),
		Results:  results,
		Duration: time.Since(started),
	}
}

// evidenceGateOutputsAtHead indexes the reusable gate output of gates, or
// returns nil when the pushed HEAD is no longer the tree the gates ran on
// (GH-5890). Self-review can commit fixes after the gates with no gate re-run,
// so a reused gate line would describe a tree that is not the pushed SHA; the
// command is then run instead. A gates result without a recorded HeadSHA
// predates the pin and is reused as before.
func (r *Runner) evidenceGateOutputsAtHead(ctx context.Context, task *Task, workDir string, gates *QualityGatesResult) evidenceGateOutputs {
	outputs := newEvidenceGateOutputs(gates)
	if len(outputs) == 0 || gates.HeadSHA == "" {
		return outputs
	}
	gitCtx, cancel := finalizeCtx(ctx, finalizeGitTimeout)
	defer cancel()
	head, err := NewGitOperations(workDir).GetCurrentCommitSHA(gitCtx)
	if err == nil && head == gates.HeadSHA {
		return outputs
	}
	if r.log != nil {
		r.log.Info("Acceptance evidence skipped quality-gate reuse: HEAD moved after the gates ran",
			slog.String("task_id", task.ID),
			slog.String("gate_sha", gates.HeadSHA),
			slog.String("head_sha", head),
		)
	}
	return nil
}

// evidenceBudgetCtx returns the context the acceptance-evidence step runs on
// (GH-5867): the task ctx's values with its deadline detached, bounded by the
// configured acceptance_evidence_budget. The step therefore has the same
// budget whether the task ctx is nearly spent or not, and an expired task
// deadline no longer cuts evidence commands off. A real cancellation
// (context.Canceled, e.g. an explicit stop request) still propagates, as in
// finalizeCtx (GH-5342).
func (r *Runner) evidenceBudgetCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	var cfg *BackendConfig
	if r != nil {
		cfg = r.config
	}
	bctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.EffectiveAcceptanceEvidenceBudget())
	stop := context.AfterFunc(ctx, func() {
		if errors.Is(ctx.Err(), context.Canceled) {
			cancel()
		}
	})
	return bctx, func() {
		stop()
		cancel()
	}
}

// logEvidenceEvent emits the GH-5867 WARN line for a quality-gate output reuse
// or the first item the evidence budget cut off.
func (r *Runner) logEvidenceEvent(task *Task, event string, itemIndex int, elapsed time.Duration) {
	if r == nil || r.log == nil {
		return
	}
	msg := "Acceptance evidence reused quality-gate output"
	if event == evidenceEventBudgetExhausted {
		msg = "Acceptance evidence budget exhausted"
	}
	r.log.Warn(msg,
		slog.String("task_id", task.ID),
		slog.Int("item_index", itemIndex),
		slog.Duration("elapsed", elapsed),
	)
}

// evidenceLoggedFailedTests is how many "--- FAIL:" test names the
// command-failed WARN line carries.
const evidenceLoggedFailedTests = 10

// logEvidenceCommandFailed emits the GH-6035 WARN line for a paste-output
// command that exited non-zero, naming the failing tests so the daemon log is
// not blind when the PR-body block is trimmed.
func (r *Runner) logEvidenceCommandFailed(task *Task, itemIndex int, c AcceptanceCommandResult) {
	if r == nil || r.log == nil {
		return
	}
	r.log.Warn("acceptance evidence command failed",
		slog.String("task_id", task.ID),
		slog.Int("item_index", itemIndex),
		slog.String("command", redactOutputForEvidence(c.Command)),
		slog.Int("exit_code", c.ExitCode),
		slog.Duration("duration", c.Duration),
		slog.String("failed_tests", redactOutputForEvidence(strings.Join(c.FailedTests, ", "))),
	)
}

// logAcceptanceClassification emits the one per-task info line whose counters
// (agreed / overrode / low_confidence / errors) decide the shadow-to-live flip.
// In shadow mode overrode counts would-be overrides.
func (r *Runner) logAcceptanceClassification(task *Task, stats AcceptanceClassifyStats) {
	if r == nil || r.log == nil {
		return
	}
	r.log.Info("Acceptance classification",
		slog.String("task_id", task.ID),
		slog.String("classifier", stats.Classifier),
		slog.Int("items", stats.Items),
		slog.Int("regex_only", stats.RegexOnly),
		slog.Int("agreed", stats.Agreed),
		slog.Int("overrode", stats.Overrode),
		slog.Int("low_confidence", stats.LowConfidence),
		slog.Int("errors", stats.Errors),
		slog.Bool("shadow", stats.Shadow),
		slog.Int64("latency_ms", stats.Latency.Milliseconds()),
	)
	// One info line per item so low_confidence items can be labelled. The text
	// is the redacted, capped text sent to the API, never the raw item.
	for i, d := range stats.Details {
		var reason, wouldBe typesafe.Reason
		if i < len(stats.Reasons) {
			reason = stats.Reasons[i]
		}
		if i < len(stats.WouldBe) {
			wouldBe = stats.WouldBe[i]
		}
		r.log.Info("Acceptance classification item",
			slog.String("task_id", task.ID),
			slog.Int("index", i+1),
			slog.String("regex_kind", string(d.RegexKind)),
			slog.String("jev_choice", d.JevChoice),
			slog.Float64("confidence", d.Confidence),
			slog.String("reason", string(reason)),
			slog.String("would_be", string(wouldBe)),
			slog.String("text", d.Text),
		)
	}
}

// runDiffCoverageCheck runs the GH-5466 diff-coverage check against task's
// issue body and the PR branch's actual diff, returning one synthetic
// AcceptanceEvidenceResult (NotVerifiedReason set, Item.Text the bare path)
// per uncovered path — shaped so RenderAcceptanceEvidenceSections lists
// each one under "## Not verified" exactly like a classified acceptance
// item that couldn't be verified.
//
// Returns nil without any git shellout when task.Description (the queue-time
// snapshot) names no candidate paths at all (ExtractDiffCoveragePaths
// empty) — this keeps the flag-off / no-acceptance-criteria / nil-task
// byte-identical PR-body tests git-free, since workDir there is not always
// even a git repository. The snapshot — not the live body — gates this
// short-circuit deliberately: fetching the live body first would mean
// resolveLiveIssueBody's git-remote-resolution shellout runs even for a
// workDir that was never meant to see git at all.
//
// GH-5469: once that cheap gate passes, the body actually checked against
// the diff is resolved via resolveLiveIssueBody (issue_state.go) — the same
// "live body, fall back to snapshot on fetch failure or empty body"
// resolution the dispatcher's base-presence revalidation uses (GH-5193) —
// rather than task.Description directly. Before this fix, a path an operator
// corrected or removed from the issue body after dispatch was still
// reported as "named in the issue but the PR does not modify it", the same
// class of bug GH-5193 already fixed for base-presence.
//
// Fails open on any git error (unresolvable merge-base, no such branch,
// worktree not yet pushed): a diff-coverage probe failure must never block
// or corrupt PR-body assembly, matching base_presence.go's
// "pipeline availability outranks the guard" stance for this same class of
// git/GitHub probe.
func runDiffCoverageCheck(ctx context.Context, runner *Runner, task *Task, workDir string) []AcceptanceEvidenceResult {
	if task == nil {
		return nil
	}
	paths := ExtractDiffCoveragePaths(task.Description)
	if len(paths) == 0 {
		return nil
	}

	body := task.Description
	if task.SourceAdapter == "" || task.SourceAdapter == "github" {
		resolved, _, source, err := resolveLiveIssueBody(ctx, runner, task, workDir, task.Description)
		body = resolved
		if runner != nil && runner.log != nil {
			runner.log.Debug("diff-coverage check: resolved issue body",
				slog.String("task_id", task.ID),
				slog.String("source", string(source)),
				slog.Any("fetch_error", err),
			)
		}
	}

	baseBranch := task.BaseBranch
	if baseBranch == "" {
		baseBranch = "main"
	}

	git := NewGitOperations(workDir)
	changedFiles, baseSHA, err := git.ChangedFilesAgainstOrigin(ctx, baseBranch)
	if err != nil {
		return nil
	}

	uncovered := CheckDiffCoverage(body, changedFiles, func(path string) bool {
		return git.FileExistsAtRef(ctx, baseSHA, path)
	})

	results := make([]AcceptanceEvidenceResult, 0, len(uncovered))
	for _, path := range uncovered {
		results = append(results, AcceptanceEvidenceResult{
			Item:              AcceptanceItem{Text: path, Kind: AcceptanceItemOther},
			NotVerifiedReason: DiffCoverageNotVerifiedReason(path),
		})
	}
	return results
}

// RunAcceptanceEvidence classifies criteria and runs every evidence-
// requiring item (paste-output and mutation) against dir, returning one
// AcceptanceEvidenceResult per evidence-requiring item in encounter order.
// "Other" (non-evidence-requiring) items are skipped entirely — this
// function's return value is exactly the set RenderAcceptanceEvidenceSections
// and the completion gate need.
func RunAcceptanceEvidence(ctx context.Context, runner AcceptanceCommandRunner, dir string, criteria []string, allowedCommands []string) []AcceptanceEvidenceResult {
	return RunAcceptanceEvidenceItems(ctx, runner, dir, ParseAcceptanceItems(criteria), allowedCommands)
}

// RunAcceptanceEvidenceItems is RunAcceptanceEvidence for items that were
// already classified (by the regex floor or an AcceptanceClassifier). It runs
// every evidence-requiring item against dir in encounter order and skips
// "other" items.
func RunAcceptanceEvidenceItems(ctx context.Context, runner AcceptanceCommandRunner, dir string, items []AcceptanceItem, allowedCommands []string) []AcceptanceEvidenceResult {
	return runAcceptanceEvidenceItemsBudgeted(ctx, runner, dir, items, allowedCommands, evidenceRunOptions{})
}

// evidenceBudgetExhaustedReason is the Not-verified reason rendered for every
// evidence item that did not get to run because the evidence budget (GH-5867)
// ran out.
const evidenceBudgetExhaustedReason = "Not verified: evidence budget exhausted"

var errEvidenceBudgetExhausted = errors.New("evidence budget exhausted")

// Evidence events reported through evidenceRunOptions.onEvent.
const (
	evidenceEventReused          = "quality_gate_reused"
	evidenceEventBudgetExhausted = "budget_exhausted"
)

// evidenceArgvSeparator joins argv fields into a reuse-lookup key; NUL cannot
// appear in a command line, so distinct argv never collide.
const evidenceArgvSeparator = "\x00"

// evidenceGateOutputs maps the argv of every quality gate that passed in this
// run to its captured output (GH-5867).
type evidenceGateOutputs map[string]string

func evidenceArgvKey(command string) (string, bool) {
	argv, err := splitCommandFields(command)
	if err != nil || len(argv) == 0 {
		return "", false
	}
	return strings.Join(argv, evidenceArgvSeparator), true
}

// newEvidenceGateOutputs indexes the passed gates of a quality-gate run by
// argv. Failed gates, gates that never ran a command and a nil result yield
// no entry, so those commands still execute.
func newEvidenceGateOutputs(gates *QualityGatesResult) evidenceGateOutputs {
	if gates == nil {
		return nil
	}
	m := make(evidenceGateOutputs, len(gates.Gates))
	for _, g := range gates.Gates {
		if !g.Passed || g.ExitCode != 0 || g.Command == "" {
			continue
		}
		if key, ok := evidenceArgvKey(g.Command); ok {
			m[key] = g.Output
		}
	}
	return m
}

// lookup returns the captured gate output for command when its argv equals a
// passed gate's. Safe on a nil map.
func (m evidenceGateOutputs) lookup(command string) (string, bool) {
	if len(m) == 0 {
		return "", false
	}
	key, ok := evidenceArgvKey(command)
	if !ok {
		return "", false
	}
	out, ok := m[key]
	return out, ok
}

// evidenceRunOptions tunes runAcceptanceEvidenceItemsBudgeted (GH-5867).
type evidenceRunOptions struct {
	// gateOutputs enables reuse of passed quality-gate output.
	gateOutputs evidenceGateOutputs
	// onEvent is called for each reused command and once at the first item
	// the budget cut off, with the 1-based item index and the time spent in
	// the evidence step so far.
	onEvent func(event string, itemIndex int, elapsed time.Duration)
	// onCommandFailed is called for each paste-output command that ran and
	// exited non-zero (GH-6035), with the 1-based item index.
	onCommandFailed func(itemIndex int, cmd AcceptanceCommandResult)
}

// runAcceptanceEvidenceItemsBudgeted runs evidence-requiring items in order.
// ctx is the evidence budget: once it is done, every remaining item is
// recorded as Not-verified (budget exhausted) without being run, and a
// command the budget killed mid-run is reported the same way instead of as a
// per-command timeout.
func runAcceptanceEvidenceItemsBudgeted(ctx context.Context, runner AcceptanceCommandRunner, dir string, items []AcceptanceItem, allowedCommands []string, opts evidenceRunOptions) []AcceptanceEvidenceResult {
	start := time.Now()
	emit := func(event string, index int) {
		if opts.onEvent != nil {
			opts.onEvent(event, index, time.Since(start))
		}
	}

	results := make([]AcceptanceEvidenceResult, 0, len(items))
	exhaustedReported := false
	for i, item := range items {
		if item.Kind != AcceptanceItemPasteOutput && item.Kind != AcceptanceItemMutation {
			continue
		}

		var res AcceptanceEvidenceResult
		if ctx.Err() != nil {
			res = AcceptanceEvidenceResult{Item: item, NotVerifiedReason: evidenceBudgetExhaustedReason}
		} else if item.Kind == AcceptanceItemPasteOutput {
			res = runPasteOutputItemReusing(ctx, runner, dir, item, allowedCommands, opts.gateOutputs)
		} else {
			res = runMutationItem(ctx, runner, dir, item, allowedCommands)
		}

		// The budget killed a running command: its error reads as a plain
		// timeout or execution failure, which would blame the command.
		if ctx.Err() != nil && res.NotVerifiedReason != "" && res.NotVerifiedReason != evidenceBudgetExhaustedReason &&
			(strings.HasPrefix(res.NotVerifiedReason, "timed out after") ||
				strings.HasPrefix(res.NotVerifiedReason, "execution error running") ||
				strings.HasPrefix(res.NotVerifiedReason, "could not run")) {
			res.NotVerifiedReason = evidenceBudgetExhaustedReason
		}

		res.NotVerifiedReason = relativeToTaskDir(dir, res.NotVerifiedReason)

		for _, c := range res.Commands {
			if c.FromQualityGate {
				emit(evidenceEventReused, i+1)
			}
			if c.Failed && opts.onCommandFailed != nil {
				opts.onCommandFailed(i+1, c)
			}
		}
		if res.NotVerifiedReason == evidenceBudgetExhaustedReason && !exhaustedReported {
			exhaustedReported = true
			emit(evidenceEventBudgetExhausted, i+1)
		}
		results = append(results, res)
		// GH-6606: a file left changed stops the evidence; no later line runs.
		if res.Err != nil {
			break
		}
	}
	return results
}
