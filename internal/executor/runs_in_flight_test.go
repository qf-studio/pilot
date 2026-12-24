package executor

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"
)

// The counter of RunsInFlight is for the whole process, so each test reads
// the number before its run and asserts the difference; no test assumes 0.

// inFlightBackend blocks each Execute call until release is closed, after it
// sent the task id on started; with panicMsg set it panics instead.
type inFlightBackend struct {
	started  chan string
	release  chan struct{}
	panicMsg string
}

func newInFlightBackend() *inFlightBackend {
	return &inFlightBackend{started: make(chan string, 64), release: make(chan struct{})}
}

func (b *inFlightBackend) Name() string      { return "in-flight" }
func (b *inFlightBackend) IsAvailable() bool { return true }
func (b *inFlightBackend) Execute(ctx context.Context, opts ExecuteOptions) (*BackendResult, error) {
	select {
	case b.started <- opts.TaskID:
	default:
	}
	if b.panicMsg != "" {
		panic(b.panicMsg)
	}
	select {
	case <-b.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return &BackendResult{Success: true, Output: "done"}, nil
}

// waitStarted waits for the first backend call and returns its task id.
func waitStarted(t *testing.T, started <-chan string) string {
	t.Helper()
	select {
	case id := <-started:
		return id
	case <-time.After(30 * time.Second):
		t.Fatal("the backend call did not start")
		return ""
	}
}

// inFlightProjectDir returns a fresh git repo for a run.
func inFlightProjectDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	initGitRepo(t, dir)
	return dir
}

func newInFlightRunner(b Backend) *Runner {
	r := NewRunnerWithBackend(b)
	r.log = slog.New(slog.NewTextHandler(io.Discard, nil))
	r.SetRecordingEnabled(false)
	r.skipPreflightChecks = true
	r.config = &BackendConfig{UseWorktree: boolPtr(false), SkipSelfReview: true}
	return r
}

// runCounted runs fn in a goroutine, recovers a panic and returns a channel
// that is closed when fn has returned.
func runCounted(fn func()) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { _ = recover() }()
		fn()
	}()
	return done
}

func waitDone(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("the run did not return")
	}
}

// TestRunsInFlight_Execute covers GH-7148: Execute adds one run while the
// backend call is open and takes it off on each way out — a return, an error
// before the backend call, and a panic of the backend.
func TestRunsInFlight_Execute(t *testing.T) {
	tests := []struct {
		name string
		// setup changes the runner and backend; blocks reports whether the
		// backend call stays open until release.
		setup  func(r *Runner, b *inFlightBackend)
		blocks bool
	}{
		{name: "a backend call that blocks", setup: func(*Runner, *inFlightBackend) {}, blocks: true},
		{
			name: "an error before the backend call",
			setup: func(r *Runner, _ *inFlightBackend) {
				// GH-6022: an api_key mode key that does not resolve fails
				// Execute before any backend call.
				r.config = &BackendConfig{Type: BackendTypeClaudeCode, UseWorktree: boolPtr(false), ClaudeCode: &ClaudeCodeConfig{
					Billing: &BillingConfig{Mode: BillingModeAPIKey, APIKeyEnv: "PILOT_TEST_RUNS_IN_FLIGHT_NO_KEY"},
				}}
			},
		},
		{name: "a backend that panics", setup: func(_ *Runner, b *inFlightBackend) { b.panicMsg = "in-flight backend panic" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := newInFlightBackend()
			r := newInFlightRunner(b)
			tt.setup(r, b)
			task := &Task{ID: "GH-7148-EXEC", Title: "count the run", Description: "count the run", ProjectPath: inFlightProjectDir(t)}

			before := RunsInFlight()
			var execErr error
			done := runCounted(func() { _, execErr = r.Execute(context.Background(), task) })
			if tt.blocks {
				waitStarted(t, b.started)
				if got := RunsInFlight() - before; got != 1 {
					t.Errorf("while the backend call is open: RunsInFlight() - before = %d, want 1", got)
				}
				close(b.release)
			}
			waitDone(t, done)
			if got := RunsInFlight() - before; got != 0 {
				t.Errorf("after the return: RunsInFlight() - before = %d, want 0", got)
			}
			if tt.name == "an error before the backend call" {
				if execErr == nil {
					t.Error("Execute returned no error, want the billing error")
				}
				if len(b.started) != 0 {
					t.Error("the backend was called, want no call")
				}
			}
		})
	}
}

// TestRunsInFlight_ExecuteNested covers GH-7148: a split task whose subtask
// runs in a nested executeWithOptions is ONE run, not two, while the nested
// backend call is open.
func TestRunsInFlight_ExecuteNested(t *testing.T) {
	b := newInFlightBackend()
	r := newInFlightRunner(b)
	r.EnableDecomposition(&DecomposeConfig{Enabled: true, MinComplexity: "complex", MaxSubtasks: 5, MinDescriptionWords: 10})
	r.planEpicFn = func(context.Context, *Task, string) (*EpicPlan, error) {
		t.Error("the epic planner ran; the test wants the split task path")
		return nil, context.Canceled
	}
	parent := &Task{
		ID:    "GH-7148-SPLIT",
		Title: "Refactor authentication system",
		Description: `This task requires refactoring the entire authentication system with multiple changes.

## Task 1: Update the user model

Add new fields for MFA.

## Task 2: Refactor the login endpoint

Support the MFA flow.

## Task 3: Add middleware

Add new middleware for session validation.`,
		ProjectPath: inFlightProjectDir(t),
	}
	if res := r.decomposer.Decompose(parent); !res.Decomposed || len(res.Subtasks) < 2 {
		t.Fatalf("the parent does not split: %+v", res)
	}

	before := RunsInFlight()
	done := runCounted(func() { _, _ = r.Execute(context.Background(), parent) })
	if id := waitStarted(t, b.started); id == parent.ID {
		t.Fatalf("the backend call has the parent id %q, want a subtask id", id)
	}
	if got := RunsInFlight() - before; got != 1 {
		t.Errorf("while the nested call is open: RunsInFlight() - before = %d, want 1", got)
	}
	close(b.release)
	waitDone(t, done)
	if got := RunsInFlight() - before; got != 0 {
		t.Errorf("after the return: RunsInFlight() - before = %d, want 0", got)
	}
}

// startSignalBackend closes started at the first Execute call and then hands
// the call to the wrapped backend.
type startSignalBackend struct {
	Backend
	once    sync.Once
	started chan struct{}
}

func (b *startSignalBackend) Execute(ctx context.Context, opts ExecuteOptions) (*BackendResult, error) {
	b.once.Do(func() { close(b.started) })
	return b.Backend.Execute(ctx, opts)
}

// TestRunsInFlight_ChatTurn covers GH-7148: a web chat turn adds one run
// while its backend call is open and takes it off after the return.
func TestRunsInFlight_ChatTurn(t *testing.T) {
	b := &startSignalBackend{Backend: &chatWaitBackend{}, started: make(chan struct{})}
	r := newChatRunner(b)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	before, mergesBefore := RunsInFlight(), CloneMergesInFlight()
	done := runCounted(func() {
		_, _ = r.ExecuteChatTurn(ctx, ChatTurn{ProjectPath: t.TempDir(), Text: "q"}, nil)
	})
	select {
	case <-b.started:
	case <-time.After(30 * time.Second):
		t.Fatal("the chat turn did not reach the backend")
	}
	if got := RunsInFlight() - before; got != 1 {
		t.Errorf("while the chat turn is open: RunsInFlight() - before = %d, want 1", got)
	}
	if got := CloneMergesInFlight() - mergesBefore; got != 0 {
		t.Errorf("while the chat turn is open: CloneMergesInFlight() - before = %d, want 0", got)
	}
	cancel()
	waitDone(t, done)
	if got := RunsInFlight() - before; got != 0 {
		t.Errorf("after the return: RunsInFlight() - before = %d, want 0", got)
	}
}

// TestRunsInFlight_PostMergeReview covers GH-7148: a review of a merged pull
// request adds one run while its model call is open; the pre-PR review runs
// inside Execute, which already counts it, so it adds none.
func TestRunsInFlight_PostMergeReview(t *testing.T) {
	tests := []struct {
		name     string
		preMerge bool
		want     int
	}{
		{name: "a review of a merged pull request", want: 1},
		{name: "a pre-PR review inside a ticket", preMerge: true, want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			started := make(chan struct{})
			release := make(chan struct{})
			r := newPostMergeReviewerWithRunner(func(ctx context.Context, _ ...string) ([]byte, error) {
				close(started)
				<-release
				return []byte("VERDICT: APPROVE\nDEFECTS:\nnone\nNOT-VERIFIED:\nnone\nNOTES:\n"), nil
			})
			r.log = slog.New(slog.NewTextHandler(io.Discard, nil))

			before := RunsInFlight()
			done := runCounted(func() {
				_, _ = r.Review(context.Background(), PostMergeReviewInput{PRNumber: 1, PreMerge: tt.preMerge, Diff: "diff --git a/x b/x\n+x\n"})
			})
			select {
			case <-started:
			case <-time.After(30 * time.Second):
				t.Fatal("the review did not reach its model call")
			}
			if got := RunsInFlight() - before; got != tt.want {
				t.Errorf("while the model call is open: RunsInFlight() - before = %d, want %d", got, tt.want)
			}
			close(release)
			waitDone(t, done)
			if got := RunsInFlight() - before; got != 0 {
				t.Errorf("after the return: RunsInFlight() - before = %d, want 0", got)
			}
		})
	}
}

// TestRunsInFlight_CloneMerge covers GH-7216: a merge of the project clone
// counts until it has ended, also after the return of its caller.
// mutation pin: fastForwardClone without beginCloneMerge -> this test fails
func TestRunsInFlight_CloneMerge(t *testing.T) {
	for name, tt := range map[string]struct {
		start, wait func(t *testing.T, f *chatCloneFixture)
	}{
		"chat turn": {
			start: func(t *testing.T, f *chatCloneFixture) { f.turn(t) },
			wait:  func(t *testing.T, f *chatCloneFixture) { f.waitIdle(t) },
		},
		"syncMainBranch": {
			start: func(t *testing.T, f *chatCloneFixture) { f.startSync(t, context.Background()) },
			wait:  func(t *testing.T, f *chatCloneFixture) { f.waitSynced(t) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			before, mergesBefore := RunsInFlight(), CloneMergesInFlight()
			f := newChatCloneFixture(t, "main")
			f.push(t, "new.txt", "one")
			held, release := f.holdMerge(t)
			t.Cleanup(func() { release(); tt.wait(t, f) })
			f.runner.chatClones.timeout = time.Second
			f.runner.chatClones.mergeWarnAfter = time.Second

			tt.start(t, f)
			waitDone(t, held)
			if got := RunsInFlight() - before; got != 1 {
				t.Errorf("while the merge runs: RunsInFlight() - before = %d, want 1", got)
			}
			if got := CloneMergesInFlight() - mergesBefore; got != 1 {
				t.Errorf("while the merge runs: CloneMergesInFlight() - before = %d, want 1", got)
			}
			release()
			tt.wait(t, f)
			if got := RunsInFlight() - before; got != 0 {
				t.Errorf("after the merge: RunsInFlight() - before = %d, want 0", got)
			}
			if got := CloneMergesInFlight() - mergesBefore; got != 0 {
				t.Errorf("after the merge: CloneMergesInFlight() - before = %d, want 0", got)
			}
			f.wantMerged(t)
		})
	}
}

// TestRunsInFlight_EndTakesOffOnce covers GH-7148: a second call of the
// returned function takes nothing off, so the number never drops below the
// runs that are open.
func TestRunsInFlight_EndTakesOffOnce(t *testing.T) {
	before := RunsInFlight()
	end := beginRunInFlight()
	if got := RunsInFlight() - before; got != 1 {
		t.Fatalf("after begin: RunsInFlight() - before = %d, want 1", got)
	}
	end()
	end()
	if got := RunsInFlight() - before; got != 0 {
		t.Fatalf("after two calls of end: RunsInFlight() - before = %d, want 0", got)
	}
}
