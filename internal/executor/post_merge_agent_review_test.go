package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// GH-7157: the review checkout on a host with run_as_user. The fixture is the
// one of the agent file helpers (agentFilesFixture): the workspace root is not
// writable for the test process, and the mock sudo makes it writable only
// while its command runs, so a file the daemon writes into the root with a
// direct os call fails as it fails for the daemon user.

const agentReviewVerdict = "VERDICT: APPROVE-WITH-NOTES\nDEFECTS:\n[minor] server/handler.go:3 - no doc comment - read it\nNOT-VERIFIED:\nnone\nNOTES:\n"

// agentReviewFakeLogin is the CLI login file of the agent user in the fixture.
const agentReviewFakeLogin = `{"fake":"agent-login"}`

// initAgentWorkspaceRepo makes the workspace of the fixture a git repository
// with one commit (before lock) and returns the commit.
func initAgentWorkspaceRepo(t *testing.T, ws string) string {
	t.Helper()
	wsGit(t, ws, "init", "-q")
	writeTestFile(t, filepath.Join(ws, "server", "handler.go"), "package server\n\nfunc Handle() {}\n")
	wsGit(t, ws, "add", ".")
	if err := gitTestCommitIn(ws, "-q", "-m", "init"); err != nil {
		t.Fatal(err)
	}
	return wsGit(t, ws, "rev-parse", "HEAD")
}

// writeAgentLogin puts the fake CLI login file into the home of the agent
// user of the current settings.
func writeAgentLogin(t *testing.T) {
	t.Helper()
	writeTestFile(t, filepath.Join(runAsSettingsNow().home, ".claude", postMergeCredentialsFile), agentReviewFakeLogin)
}

// reviewDirs lists the review directories in root.
func reviewDirs(t *testing.T, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), postMergeAgentReviewPrefix) {
			out = append(out, e.Name())
		}
	}
	return out
}

// sudoCallNames reports whether a sudo call of the log names path.
func sudoCallNames(calls []string, path string) bool {
	for _, c := range calls {
		if strings.Contains(c, path) {
			return true
		}
	}
	return false
}

// TestPostMergeCheckoutAgentRoute is GH-7157 items 1 to 3: with the agent
// user the review directory is made below the workspace root by the agent
// route, the confine files are made there by it, the reviewer gets the
// checkout as its directory, the review HOME and the tools Read, Grep and
// Glob, and the cleanup leaves no file.
func TestPostMergeCheckoutAgentRoute(t *testing.T) {
	tests := []struct {
		name string
		// repo returns the repository and commit of the review.
		repo func(t *testing.T, f *agentFilesFixture, sha string) (string, string)
		// agentCheckout: the checkout is in the review directory (made by
		// git as the agent user), else in the temp root.
		agentCheckout bool
	}{
		{
			name:          "agent workspace of a pre-PR review",
			repo:          func(_ *testing.T, f *agentFilesFixture, sha string) (string, string) { return f.ws, sha },
			agentCheckout: true,
		},
		{
			name: "daemon repository of a post-merge review",
			repo: func(t *testing.T, _ *agentFilesFixture, _ string) (string, string) {
				return initCheckoutRepo(t)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newAgentFilesFixture(t, "")
			wsSHA := initAgentWorkspaceRepo(t, f.ws)
			writeAgentLogin(t)
			f.lock(t)
			repo, sha := tt.repo(t, f, wsSHA)

			var gotDir, gotHome string
			var gotArgs []string
			var inRun []string // problems seen while the reviewer runs
			r := newPostMergeReviewerWithHomeRunner(func(_ context.Context, dir, home string, args ...string) ([]byte, error) {
				gotDir, gotHome, gotArgs = dir, home, args
				dirs := reviewDirs(t, f.root)
				if len(dirs) != 1 {
					inRun = append(inRun, fmt.Sprintf("review directories in the root = %v, want one", dirs))
					return []byte(agentReviewVerdict), nil
				}
				reviewDir := filepath.Join(f.root, dirs[0])
				env := filepath.Join(reviewDir, postMergeAgentEnvName)
				script := filepath.Join(env, "hooks", postMergeConfineScript)
				if fi, err := os.Stat(script); err != nil || fi.Mode().Perm()&0o100 == 0 {
					inRun = append(inRun, fmt.Sprintf("hook script %s: %v, want an executable file", script, err))
				}
				if _, err := os.Stat(filepath.Join(env, "denied.log")); err != nil {
					inRun = append(inRun, fmt.Sprintf("deny log: %v", err))
				}
				for _, p := range []string{filepath.Join(dir, ".claude", "settings.json"), filepath.Join(home, ".claude", "settings.json")} {
					raw, err := os.ReadFile(p)
					if err != nil || !strings.Contains(string(raw), script) || !strings.Contains(string(raw), dir) {
						inRun = append(inRun, fmt.Sprintf("settings %s: %v, want the hook %s on the root %s: %s", p, err, script, dir, raw))
					}
				}
				if got, err := os.ReadFile(filepath.Join(home, ".claude", postMergeCredentialsFile)); err != nil || string(got) != agentReviewFakeLogin {
					inRun = append(inRun, fmt.Sprintf("login file in the review HOME = %q, %v, want the agent user's own", got, err))
				}
				if want := filepath.Join(env, "home"); home != want {
					inRun = append(inRun, fmt.Sprintf("home = %q, want %q", home, want))
				}
				if want := filepath.Join(reviewDir, postMergeAgentCheckoutName); tt.agentCheckout && dir != want {
					inRun = append(inRun, fmt.Sprintf("checkout = %q, want %q", dir, want))
				}
				if !tt.agentCheckout && (filepath.Dir(dir) != filepath.Clean(os.TempDir()) || !strings.HasPrefix(filepath.Base(dir), postMergeCheckoutPrefix)) {
					inRun = append(inRun, fmt.Sprintf("checkout = %q, want a %s directory of the temp root", dir, postMergeCheckoutPrefix))
				}
				return []byte(agentReviewVerdict), nil
			})

			before := ReviewsDiffOnlyTotal()
			in := checkoutInput(repo, sha)
			in.PreMerge = tt.agentCheckout
			got, err := r.Review(context.Background(), in)
			if err != nil {
				t.Fatalf("Review: %v", err)
			}
			for _, p := range inRun {
				t.Error(p)
			}
			if !got.Checkout || got.NoCheckoutReason != "" || got.CheckoutNoneLine() != "" {
				t.Fatalf("Checkout=%v reason=%q, want a checkout review", got.Checkout, got.NoCheckoutReason)
			}
			if gotDir == "" || gotHome == "" {
				t.Fatalf("reviewer dir=%q home=%q, want both", gotDir, gotHome)
			}
			if v, _ := flagValue(gotArgs, "--tools"); v != "Read,Grep,Glob" {
				t.Errorf("--tools = %q, want Read,Grep,Glob", v)
			}
			if v, _ := flagValue(gotArgs, "--allowedTools"); v != "Read,Grep,Glob" {
				t.Errorf("--allowedTools = %q, want Read,Grep,Glob", v)
			}
			if strings.Contains(got.Notes, postMergeCheckoutNoneText) {
				t.Errorf("notes carry %q on a checkout review: %q", postMergeCheckoutNoneText, got.Notes)
			}

			// The files of the review are made and removed by the agent route.
			calls := f.calls(t)
			for _, p := range []string{filepath.Join(gotHome, ".claude", "settings.json"), filepath.Join(filepath.Dir(gotHome), "denied.log")} {
				if !sudoCallNames(calls, p) {
					t.Errorf("no sudo call names %s: the file was not made by the agent route; calls:\n%s", p, strings.Join(calls, "\n"))
				}
			}
			if tt.agentCheckout && !sudoCallNames(calls, filepath.Join(gotDir, ".claude", "settings.json")) {
				t.Errorf("the settings file of the checkout was not written by the agent route; calls:\n%s", strings.Join(calls, "\n"))
			}

			// The cleanup leaves no file of the review.
			if dirs := reviewDirs(t, f.root); len(dirs) != 0 {
				t.Errorf("review directories left in the root: %v", dirs)
			}
			assertNoPath(t, gotDir)
			if n := worktreeCount(t, repo); n != 1 {
				t.Errorf("worktrees of %s = %d, want 1 after the cleanup", repo, n)
			}
			if st := wsGit(t, f.ws, "status", "--porcelain", "--ignored"); st != "" {
				t.Errorf("the workspace of the run changed: %q", st)
			}
			if after := ReviewsDiffOnlyTotal(); after[ReviewKindPreMerge] != before[ReviewKindPreMerge] || after[ReviewKindPostMerge] != before[ReviewKindPostMerge] {
				t.Errorf("pilot_reviews_diff_only_total moved on a checkout review: %v -> %v", before, after)
			}
		})
	}
}

// TestPostMergeReviewDiffOnlyReason is GH-7157 item 5 and item 2: a review
// with no checkout carries the reason, the line "Checkout: none" on top of its
// notes and one count of pilot_reviews_diff_only_total under its kind; when
// the confine files fail the reviewer runs with no tool and no directory.
func TestPostMergeReviewDiffOnlyReason(t *testing.T) {
	repo, sha := initCheckoutRepo(t)
	type diffOnlyCase struct {
		name string
		// setup prepares the reviewer and returns the input of the review
		// and the checks to run once the review returned (nil for none).
		setup      func(t *testing.T, r *PostMergeReviewer) (PostMergeReviewInput, func(t *testing.T))
		wantReason string
		wantKind   string
	}
	tests := []diffOnlyCase{
		{
			name: "no project path",
			setup: func(_ *testing.T, _ *PostMergeReviewer) (PostMergeReviewInput, func(t *testing.T)) {
				return PostMergeReviewInput{PRNumber: 1, Diff: checkoutDiff, MergeCommitSHA: sha}, nil
			},
			wantReason: postMergeNoCheckoutNoRepo, wantKind: ReviewKindPostMerge,
		},
		{
			name: "commit not in the repository (pre-merge)",
			setup: func(_ *testing.T, _ *PostMergeReviewer) (PostMergeReviewInput, func(t *testing.T)) {
				in := checkoutInput(repo, strings.Repeat("a", 40))
				in.PreMerge = true
				return in, nil
			},
			wantReason: postMergeNoCheckoutFailed, wantKind: ReviewKindPreMerge,
		},
		{
			name: "confine files fail",
			setup: func(t *testing.T, r *PostMergeReviewer) (PostMergeReviewInput, func(t *testing.T)) {
				co := t.TempDir()
				cleaned := false
				r.checkout = func(context.Context, string, string) (*postMergeCheckout, error) {
					return &postMergeCheckout{path: co, cleanup: func() { cleaned = true }}, nil
				}
				r.confine = func(context.Context, *postMergeCheckout) (*postMergeReviewEnv, error) {
					return nil, errors.New("hook not written")
				}
				return checkoutInput(repo, sha), func(t *testing.T) {
					if !cleaned {
						t.Error("the checkout was not removed after the confine files failed")
					}
				}
			},
			wantReason: postMergeNoCheckoutNoConfine, wantKind: ReviewKindPostMerge,
		},
		{
			name: "agent route: the agent user cannot write the settings file",
			setup: func(t *testing.T, _ *PostMergeReviewer) (PostMergeReviewInput, func(t *testing.T)) {
				f := newAgentFilesFixture(t, `case "$*" in *settings.json*) echo "refused" >&2; exit 1 ;; esac`)
				wsSHA := initAgentWorkspaceRepo(t, f.ws)
				f.lock(t)
				in := checkoutInput(f.ws, wsSHA)
				in.PreMerge = true
				return in, func(t *testing.T) {
					if dirs := reviewDirs(t, f.root); len(dirs) != 0 {
						t.Errorf("review directories left in the root: %v", dirs)
					}
					if n := worktreeCount(t, f.ws); n != 1 {
						t.Errorf("worktrees = %d, want 1 after the fall-back", n)
					}
				}
			},
			wantReason: postMergeNoCheckoutNoConfine, wantKind: ReviewKindPreMerge,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotDir, gotHome string
			var gotArgs []string
			calls := 0
			r := newPostMergeReviewerWithHomeRunner(func(_ context.Context, dir, home string, args ...string) ([]byte, error) {
				calls++
				gotDir, gotHome, gotArgs = dir, home, args
				return []byte(agentReviewVerdict), nil
			})
			in, check := tt.setup(t, r)
			before := ReviewsDiffOnlyTotal()

			got, err := r.Review(context.Background(), in)
			if err != nil {
				t.Fatalf("Review: %v", err)
			}
			if calls != 1 {
				t.Fatalf("reviewer ran %d times, want 1", calls)
			}
			if gotDir != "" || gotHome != "" {
				t.Errorf("reviewer dir=%q home=%q, want none for a review of the diff", gotDir, gotHome)
			}
			for _, flag := range []string{"--tools", "--allowedTools", "--max-turns"} {
				if v, ok := flagValue(gotArgs, flag); ok {
					t.Errorf("%s %q on a review of the diff: tools must never run without the checkout and the confine hook", flag, v)
				}
			}
			if got.Checkout || got.NoCheckoutReason != tt.wantReason {
				t.Errorf("Checkout=%v reason=%q, want no checkout with %q", got.Checkout, got.NoCheckoutReason, tt.wantReason)
			}
			wantLine := "Checkout: none, the review read the diff only (" + tt.wantReason + ")"
			if first, _, _ := strings.Cut(got.Notes, "\n"); first != wantLine {
				t.Errorf("first line of the notes = %q, want %q (notes %q)", first, wantLine, got.Notes)
			}
			if got.CheckoutNoneLine() != wantLine {
				t.Errorf("CheckoutNoneLine() = %q, want %q", got.CheckoutNoneLine(), wantLine)
			}
			after := ReviewsDiffOnlyTotal()
			for _, k := range []string{ReviewKindPreMerge, ReviewKindPostMerge} {
				want := before[k]
				if k == tt.wantKind {
					want++
				}
				if after[k] != want {
					t.Errorf("pilot_reviews_diff_only_total{kind=%q} = %d, want %d", k, after[k], want)
				}
			}
			if check != nil {
				check(t)
			}
		})
	}
}

// TestPostMergeCheckoutNoAgentUser is GH-7157 item 4: with no agent user the
// checkout and the confine files are in the temp root as before, removed by
// the os calls, and the reviewer command is the CLI itself with the review
// HOME in its environment.
func TestPostMergeCheckoutNoAgentUser(t *testing.T) {
	setRunAsStateForTest(t, nil, "")
	repo, sha := initCheckoutRepo(t)

	co, err := createPostMergeCheckout(context.Background(), repo, sha)
	if err != nil {
		t.Fatalf("createPostMergeCheckout: %v", err)
	}
	if co.dir != "" {
		t.Errorf("review directory = %q, want none with no agent user", co.dir)
	}
	if filepath.Dir(co.path) != filepath.Clean(os.TempDir()) || !strings.HasPrefix(filepath.Base(co.path), postMergeCheckoutPrefix) {
		t.Errorf("checkout = %q, want a %s directory of the temp root", co.path, postMergeCheckoutPrefix)
	}
	env, err := preparePostMergeReviewEnv(context.Background(), co)
	if err != nil {
		t.Fatalf("preparePostMergeReviewEnv: %v", err)
	}
	if filepath.Dir(env.dir) != filepath.Clean(os.TempDir()) || !strings.HasPrefix(filepath.Base(env.dir), postMergeReviewEnvPrefix) {
		t.Errorf("env = %q, want a %s directory of the temp root", env.dir, postMergeReviewEnvPrefix)
	}
	for _, p := range []string{
		filepath.Join(co.path, ".claude", "settings.json"),
		filepath.Join(env.home, ".claude", "settings.json"),
		filepath.Join(env.dir, "hooks", postMergeConfineScript),
		env.denyLog,
	} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	env.cleanup()
	co.cleanup()
	assertNoPath(t, env.dir)
	assertNoPath(t, co.path)
	if n := worktreeCount(t, repo); n != 1 {
		t.Errorf("worktrees = %d, want 1", n)
	}
}

// fakeReviewCLI writes a CLI script that records its HOME, its config dir
// and its arguments into the returned file, one per line.
func fakeReviewCLI(t *testing.T) (cli, record string) {
	t.Helper()
	dir := t.TempDir()
	record = filepath.Join(dir, "record")
	cli = filepath.Join(dir, "claude")
	body := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n%%s\\n%%s\\n' \"$HOME\" \"$CLAUDE_CONFIG_DIR\" \"$*\" > '%s'\necho ok\n", record)
	if err := os.WriteFile(cli, []byte(body), 0o755); err != nil { //nolint:gosec // the fake CLI must be executable
		t.Fatal(err)
	}
	return cli, record
}

// TestPostMergeReviewCommandHome is GH-7157 items 2 and 4 for the command of
// the reviewer: with no agent user the CLI runs with the review HOME in its
// environment; as the agent user the agent route replaces HOME, so the
// command is `env HOME=<home> CLAUDE_CONFIG_DIR=<home>/.claude <cli> ...` and
// the CLI runs with the review HOME.
func TestPostMergeReviewCommandHome(t *testing.T) {
	tests := []struct {
		name    string
		agent   bool
		wantEnv bool // the sudo argv runs env with the review HOME
	}{
		{name: "no agent user", agent: false},
		{name: "agent user", agent: true, wantEnv: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cli, record := fakeReviewCLI(t)
			home := filepath.Join(t.TempDir(), "home")
			sudoLog := ""
			if tt.agent {
				stubRunAsGOOS(t)
				root, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				sudoLog = mockSudoAgent(t, "", "")
				setRunAsStateForTest(t, gitRouteSettings(t, root), "")
			} else {
				setRunAsStateForTest(t, nil, "")
			}
			dir := t.TempDir()
			out, err := NewIntentJudge(cli).runCmdInHome(context.Background(), dir, home, "--print", "-p", "prompt", "--tools", "Read,Grep,Glob")
			if err != nil {
				t.Fatalf("runCmdInHome: %v", err)
			}
			if strings.TrimSpace(string(out)) != "ok" {
				t.Errorf("output = %q, want ok", out)
			}
			raw, err := os.ReadFile(record)
			if err != nil {
				t.Fatalf("the CLI did not run: %v", err)
			}
			lines := strings.SplitN(string(raw), "\n", 3)
			if len(lines) < 3 || lines[0] != home || lines[1] != filepath.Join(home, ".claude") {
				t.Errorf("CLI HOME and config dir = %q, want %q and %q/.claude", lines, home, home)
			}
			if len(lines) == 3 && !strings.Contains(lines[2], "--tools Read,Grep,Glob") {
				t.Errorf("CLI args = %q, want the tool list", lines[2])
			}
			calls := sudoCalls(t, sudoLog)
			if !tt.agent {
				if len(calls) != 0 && calls[0] != "" {
					t.Errorf("sudo ran with no agent user: %v", calls)
				}
				return
			}
			want := "-- env HOME=" + home + " CLAUDE_CONFIG_DIR=" + filepath.Join(home, ".claude") + " " + cli + " "
			found := false
			for _, c := range calls {
				if strings.Contains(c, want) {
					found = true
				}
			}
			if found != tt.wantEnv {
				t.Errorf("sudo calls %v: want %q", calls, want)
			}
		})
	}
}

// TestPostMergeCheckoutSweepAgentReviewDirs: the sweep at the daemon start
// removes a review directory of the workspace root that a crashed daemon
// left, as the agent user, and keeps a young one and a workspace.
func TestPostMergeCheckoutSweepAgentReviewDirs(t *testing.T) {
	stubRunAsGOOS(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sudoLog := mockSudoAgent(t, "", "")
	setRunAsStateForTest(t, gitRouteSettings(t, root), "")
	old := filepath.Join(root, postMergeAgentReviewPrefix+"abc-1")
	young := filepath.Join(root, postMergeAgentReviewPrefix+"abc-2")
	ws := filepath.Join(root, agentWorkspacePrefix+"0123abcd-GH-1-1")
	for _, d := range []string{old, young, ws} {
		writeTestFile(t, filepath.Join(d, "f"), "x")
	}
	now := mustModTime(t, young)
	past := now.Add(-3 * PostMergeSweepThreshold(0))
	for _, d := range []string{old, ws} {
		if err := os.Chtimes(d, past, past); err != nil {
			t.Fatal(err)
		}
	}

	removed, _ := SweepStalePostMergeCheckouts(context.Background(), t.TempDir(), PostMergeSweepThreshold(0), now, nil)
	if removed != 1 {
		t.Errorf("removed = %d, want 1", removed)
	}
	assertNoPath(t, old)
	for _, d := range []string{young, ws} {
		if _, err := os.Stat(d); err != nil {
			t.Errorf("%s: %v, want it kept", d, err)
		}
	}
	if !sudoCallNames(sudoCalls(t, sudoLog), "rm -rf -- "+old) {
		t.Errorf("the old review directory was not removed as the agent user: %v", sudoCalls(t, sudoLog))
	}
}

func mustModTime(t *testing.T, p string) time.Time {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.ModTime()
}

// TestRunPrePRReview_CheckoutNoneLine is GH-7157 item 5 for the PR body:
// runPrePRReview with the real reviewer puts the line "Checkout: none" with
// its reason into the Pre-PR review section when the review read the diff
// only, and no such line when it had a checkout; the section still parses.
func TestRunPrePRReview_CheckoutNoneLine(t *testing.T) {
	tests := []struct {
		name     string
		checkout func(t *testing.T) func(context.Context, string, string) (*postMergeCheckout, error)
		wantLine string // "" means no Checkout line
	}{
		{
			name: "checkout fails",
			checkout: func(*testing.T) func(context.Context, string, string) (*postMergeCheckout, error) {
				return func(context.Context, string, string) (*postMergeCheckout, error) {
					return nil, errors.New("permission denied")
				}
			},
			wantLine: "Checkout: none, the review read the diff only (the checkout could not be made)",
		},
		{
			name: "checkout made",
			checkout: func(*testing.T) func(context.Context, string, string) (*postMergeCheckout, error) {
				return createPostMergeCheckout
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setRunAsStateForTest(t, nil, "")
			dir, _ := prePRRepo(t)
			reviewer := newPostMergeReviewerWithHomeRunner(func(context.Context, string, string, ...string) ([]byte, error) {
				return []byte("VERDICT: APPROVE-WITH-NOTES\nDEFECTS:\n[minor] feature.go:3 - no doc comment - feature.go:3\nNOT-VERIFIED:\nnone\nNOTES:\n"), nil
			})
			reviewer.checkout = tt.checkout(t)
			r := prePRRunner(PrePRReviewModeShadow, reviewer)

			out := r.runPrePRReview(context.Background(), prePRTask(dir), dir, NewGitOperations(dir), &progressState{}, prePRGates(), nil)
			if out == nil || out.Review == nil || out.Verdict == "" {
				t.Fatalf("outcome = %+v, want a verdict", out)
			}
			body := RenderPrePRReviewSection(out)
			if tt.wantLine != "" && !strings.Contains(body, "\n"+tt.wantLine+"\n") {
				t.Errorf("PR body section has no line %q:\n%s", tt.wantLine, body)
			}
			if tt.wantLine == "" && strings.Contains(body, postMergeCheckoutNoneText) {
				t.Errorf("PR body section of a checkout review carries %q:\n%s", postMergeCheckoutNoneText, body)
			}
			if mode, verdict, _, ok := ParsePrePRReviewSection("body" + body); !ok || mode != PrePRReviewModeShadow || verdict != out.Verdict {
				t.Errorf("ParsePrePRReviewSection = %q %q %v, want the section to parse", mode, verdict, ok)
			}
		})
	}
}
