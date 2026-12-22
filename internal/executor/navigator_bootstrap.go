package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/qf-studio/pilot/internal/memory"
)

const (
	// NavigatorBootstrapAuto runs the bootstrap once before the first task
	// whose README still carries a placeholder section.
	NavigatorBootstrapAuto = "auto"
	// NavigatorBootstrapManual never runs the bootstrap automatically; only
	// `pilot navigator bootstrap` does. This is the default.
	NavigatorBootstrapManual = "manual"
	// NavigatorBootstrapOff disables the automatic run.
	NavigatorBootstrapOff = "off"

	navigatorBootstrapMaxTurns = 60
	navigatorBootstrapTimeout  = 10 * time.Minute

	// navigatorBootstrapTaskIDPrefix starts the task id of each bootstrap
	// row: "bootstrap-<date>-<8 hex>" (newNavigatorBootstrapTaskID). Rows of
	// before TASK-693 have "bootstrap-<date>". memory.BootstrapTaskIDPrefix
	// holds the same text for the daily ticket cap.
	navigatorBootstrapTaskIDPrefix = "bootstrap-"
)

// newNavigatorBootstrapTaskID returns the task id of one bootstrap run:
// "bootstrap-<date>-<8 hex>", the date of now in the form 2006-01-02 and the
// first 8 hex characters of a new random UUID.
//
// Decision (TASK-693): one id per run, not per day. The readers that key on
// the task id alone (the dashboard history, the task routes of the gateway,
// the worktree tripwire) merged two runs of one day into one entry.
func newNavigatorBootstrapTaskID(now time.Time) string {
	return navigatorBootstrapTaskIDPrefix + now.Format("2006-01-02") + "-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
}

// IsBootstrapTaskID reports whether id is the task id of a Navigator
// bootstrap row, from `pilot navigator bootstrap` or from the automatic run
// of navigator.bootstrap auto (GH-7121). It is true for both shapes:
// "bootstrap-<date>-<8 hex>" and the older "bootstrap-<date>".
func IsBootstrapTaskID(id string) bool {
	return strings.HasPrefix(id, navigatorBootstrapTaskIDPrefix)
}

// NavigatorBootstrapTimeLimit is the time limit of one bootstrap session.
// The self-upgrade counts a bootstrap row as live within it (GH-7121).
func NavigatorBootstrapTimeLimit() time.Duration {
	return navigatorBootstrapTimeout
}

// BootstrapMode returns the normalized navigator.bootstrap value: auto,
// manual or off. Empty, nil or unknown values mean manual.
func (c *NavigatorConfig) BootstrapMode() string {
	if c == nil {
		return NavigatorBootstrapManual
	}
	switch m := strings.ToLower(strings.TrimSpace(c.Bootstrap)); m {
	case NavigatorBootstrapAuto, NavigatorBootstrapOff:
		return m
	default:
		return NavigatorBootstrapManual
	}
}

// NavigatorBootstrapTools is the tool allowlist of the bootstrap session: the
// chat read-only tools plus Write and Edit restricted to the Navigator
// directory. A bare "Write" or "Edit" entry would let the session change
// tracked files and must never appear here.
func NavigatorBootstrapTools() []string {
	tools := append([]string(nil), ChatReadOnlyTools...)
	scope := "(" + navigatorDirName + "/**)"
	return append(tools, "Write"+scope, "Edit"+scope)
}

// NavigatorBootstrapResult is the outcome of ExecuteNavigatorBootstrap.
type NavigatorBootstrapResult struct {
	// TaskID is "bootstrap-<date>-<8 hex>", one per run; ExecutionID the
	// executions row (empty without a log store).
	TaskID      string
	ExecutionID string
	SessionID   string
	Model       string

	TokensInput              int64
	TokensOutput             int64
	CacheCreationInputTokens int64
	CacheReadInputTokens     int64
	// CostUSD is the token-based estimate; ReportedCostUSD the CLI-reported
	// figure when the backend carried one.
	CostUSD         float64
	ReportedCostUSD *float64
	KeySource       string
	Duration        time.Duration

	// FilesWritten are paths relative to the project of the files under the
	// Navigator directory whose content changed in the project between the
	// start of the run (after the scaffold) and its end (after the copy-back
	// of a work place). A file no write changed is not listed (GH-7096).
	FilesWritten []string
	// NoEffectWrites counts the write tool calls (Write, Edit, MultiEdit)
	// whose file is not in FilesWritten: refused, reverted or not copied back.
	NoEffectWrites int
	// Partial is true when the session stopped on max turns or the timeout.
	Partial bool
	// PlaceholdersRemain is true when a context section still carries
	// placeholder text after the session.
	PlaceholdersRemain bool
	// StrayWrites are paths relative to the project that the session changed
	// outside the Navigator directory and that were reverted or deleted
	// after the session.
	StrayWrites []string
}

// ExecuteNavigatorBootstrap runs one bootstrap session on projectPath through
// the backend chokepoint and records it as an executions row with its own task
// id bootstrap-<date>-<8 hex>. It scaffolds the Navigator directory first when
// missing.
//
// GH-7096: with claude_code.run_as_user set the model runs as the agent user,
// who cannot write the project clone of the daemon user. The session then runs
// in an agent workspace (prepareNavigatorBootstrapWorkspace) and its .agent
// results come back to the project through the no-follow copy-back; the
// workspace is removed before the terminal write of the row, also after an
// error. Without the option the
// session runs in projectPath as before.
func (r *Runner) ExecuteNavigatorBootstrap(ctx context.Context, projectPath string) (*NavigatorBootstrapResult, error) {
	return r.executeNavigatorBootstrap(ctx, projectPath, runAsSettingsNow() != nil)
}

// executeNavigatorBootstrap is ExecuteNavigatorBootstrap; inWorkspace runs the
// session in a new agent workspace instead of projectPath. The automatic run
// of a task passes false: its projectPath is already the workspace of the task.
func (r *Runner) executeNavigatorBootstrap(ctx context.Context, projectPath string, inWorkspace bool) (*NavigatorBootstrapResult, error) {
	if r.backend == nil {
		return nil, errors.New("navigator bootstrap: no backend configured")
	}
	now := time.Now()
	date := now.Format("2006-01-02")
	out := &NavigatorBootstrapResult{
		TaskID:    newNavigatorBootstrapTaskID(now),
		KeySource: KeySourceFromEnv(),
	}

	// GH-6050: the scaffold needs no model, so it exists even when the key
	// below fails closed. A scaffold error still returns before any spawn.
	if err := ensureNavigatorScaffold(ctx, r, projectPath); err != nil {
		return nil, err
	}
	// GH-7096: the report compares the project before and after the run.
	before := snapshotNavigatorFiles(ctx, projectPath)

	// GH-7096: the work place exists before any spawn; when it cannot be made
	// the run stops here and no token is spent.
	sessionPath := projectPath
	removeWS := func() {}
	if inWorkspace {
		ws, remove, err := prepareNavigatorBootstrapWorkspace(ctx, projectPath, out.TaskID)
		if err != nil {
			return nil, err
		}
		// The defer covers each early return; the removal runs once.
		defer remove()
		removeWS = remove
		sessionPath = ws
	}

	// GH-6022: the session is a model spawn like any execution. Inside a task
	// ctx already carries the credential; the standalone CLI resolves here and
	// in api_key mode fails closed (with the billing key alert) before any
	// spawn rather than billing the subscription.
	ctx, cred, release, billErr := r.billingContext(ctx, out.TaskID, projectPath, "bootstrap")
	if billErr != nil {
		return nil, billErr
	}
	defer release()

	lifecycle := NewExecutionLifecycle(r.logStore)
	lifecycle.SetAlertProcessor(r.AlertProcessor())
	task := &Task{ID: out.TaskID, Title: "Navigator bootstrap", ProjectPath: projectPath, billingMode: cred.MemoryMode()}
	out.ExecutionID = r.beginBootstrapExecution(lifecycle, task)

	tctx, cancel := context.WithTimeout(ctx, navigatorBootstrapTimeout)
	defer cancel()

	var (
		mu          sync.Mutex
		touched     []string
		maxTurnsHit bool
	)
	handler := func(ev BackendEvent) {
		mu.Lock()
		defer mu.Unlock()
		switch ev.Type {
		case EventTypeToolUse:
			switch ev.ToolName {
			case "Write", "Edit", "MultiEdit":
				if p, ok := ev.ToolInput["file_path"].(string); ok {
					touched = append(touched, p)
				}
			}
		case EventTypeResult:
			if strings.Contains(ev.Raw, "error_max_turns") {
				maxTurnsHit = true
			}
		}
	}

	opts := ExecuteOptions{
		Prompt:       BuildNavigatorBootstrapPrompt(date),
		TaskID:       out.TaskID,
		ProjectPath:  sessionPath,
		AllowedTools: NavigatorBootstrapTools(),
		// GH-5688: AllowedTools is inert under --dangerously-skip-permissions;
		// the guard hook and the post-session sweep are the real boundary.
		WriteBoundary: navigatorDirName,
		MaxTurns:      navigatorBootstrapMaxTurns,
		Model:         r.chatTurnModel(),
		EventHandler:  handler,
	}
	baseline := snapshotStrayBaseline(tctx, sessionPath)

	type outcome struct {
		res *BackendResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := r.backendExecute(tctx, nil, sessionPath, opts)
		done <- outcome{res, err}
	}()
	var (
		res *BackendResult
		err error
	)
	select {
	case o := <-done:
		res, err = o.res, o.err
	case <-tctx.Done():
		// A backend that ignores ctx must not hold the bootstrap open.
		err = tctx.Err()
	}
	out.Duration = time.Since(now)

	// Sweep on a fresh context: tctx may already be expired on a timeout.
	sweepCtx, sweepCancel := context.WithTimeout(context.Background(), 30*time.Second)
	out.StrayWrites = baseline.sweepStrayWrites(sweepCtx, r.log)
	sweepCancel()

	timedOut := errors.Is(tctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
	mu.Lock()
	out.Partial = timedOut || maxTurnsHit
	paths := append([]string(nil), touched...)
	mu.Unlock()

	var model string
	var cacheCreation1h int64

	if res != nil {
		out.SessionID = res.SessionID
		out.TokensInput = res.TokensInput
		out.TokensOutput = res.TokensOutput
		out.CacheCreationInputTokens = res.CacheCreationInputTokens
		cacheCreation1h = res.CacheCreation1hInputTokens
		out.CacheReadInputTokens = res.CacheReadInputTokens
		out.ReportedCostUSD = res.ReportedCostUSD
		if res.Model != "" {
			model = res.Model
		}
	}
	if model == "" {
		model = r.sessionModel()
	}
	if model == "" {
		model = r.fallbackModelName()
	}
	out.Model = model
	out.CostUSD = estimateCostWithCacheTTL(out.TokensInput, out.TokensOutput, out.CacheCreationInputTokens, cacheCreation1h, out.CacheReadInputTokens, model)

	var runErr error
	switch {
	case out.Partial:
		// Partial work is kept; the flag tells the caller.
	case err != nil:
		runErr = err
	case res != nil && !res.Success && res.Error != "":
		runErr = errors.New(res.Error)
	}

	// GH-7096: the results of a work place reach the project through the
	// copy-back of a task run (tracked paths are never written, a filled
	// README is never replaced, nothing is deleted). A failed session brings
	// nothing back.
	if sessionPath != projectPath && runErr == nil {
		if _, cbErr := copyNavigatorBackNoFollow(sessionPath, projectPath); cbErr != nil {
			r.log.Warn("Navigator bootstrap: copy-back from the agent workspace failed",
				slog.String("workspace", sessionPath), slog.Any("error", cbErr))
			runErr = fmt.Errorf("navigator bootstrap: copy-back from the agent workspace: %w", cbErr)
		}
	}

	// The report and the placeholder check read the project, never the work
	// place.
	out.FilesWritten = navigatorFilesChanged(before, snapshotNavigatorFiles(context.Background(), projectPath))
	out.NoEffectWrites = navigatorNoEffectWrites(sessionPath, paths, out.FilesWritten)
	out.PlaceholdersRemain = navigatorReadmeHasPlaceholder(projectPath)

	// TASK-693: the work place is gone before the terminal write. Persist runs
	// the finish tripwires, and the worktree tripwire reports an agent
	// workspace of the task that is still on the disk.
	removeWS()

	execResult := &ExecutionResult{
		TaskID:                   out.TaskID,
		Success:                  runErr == nil,
		TokensInput:              out.TokensInput,
		TokensOutput:             out.TokensOutput,
		TokensTotal:              out.TokensInput + out.TokensOutput,
		CacheCreationInputTokens: out.CacheCreationInputTokens,
		CacheReadInputTokens:     out.CacheReadInputTokens,
		EstimatedCostUSD:         out.CostUSD,
		ReportedCostUSD:          out.ReportedCostUSD,
		ModelName:                out.Model,
		FilesChanged:             len(out.FilesWritten),
		Duration:                 out.Duration,
	}
	if runErr != nil {
		execResult.Error = runErr.Error()
	}
	if out.ExecutionID != "" {
		// GH-7108: the order of the dispatcher (GH-4259): Classify, the end
		// event, then Persist, so a reader that sees the terminal status finds
		// the event. The event follows the row: a row a different writer
		// already ended (the reconcile of a daemon start set it to stalled)
		// gets no end event from here, and a Persist error (a failed metrics
		// write after the status landed) no longer drops it.
		outcome := lifecycle.Classify(execResult, runErr)
		if row, gerr := r.logStore.GetExecution(out.ExecutionID); gerr == nil && !IsTerminalStatus(row.Status) {
			stage, detail := bootstrapEndEvent(runErr, out.Partial, projectPath)
			r.recordExecutionEvent(out.ExecutionID, stage, detail)
		}
		if perr := lifecycle.Persist(out.ExecutionID, outcome, execResult, out.Duration); perr != nil {
			r.log.Warn("Failed to persist navigator bootstrap execution", slog.String("execution_id", out.ExecutionID), slog.Any("error", perr))
		}
	}
	return out, runErr
}

// bootstrapEndEvent returns the stage and the detail of the end event of a
// bootstrap run: failed for an error, completed otherwise. A session the time
// limit or the turn limit cut (partial, no error) says so in its detail.
func bootstrapEndEvent(runErr error, partial bool, projectPath string) (memory.Stage, string) {
	switch {
	case runErr != nil:
		return memory.StageFailed, "navigator bootstrap failed: " + projectPath
	case partial:
		return memory.StageCompleted, "navigator bootstrap partial (time limit or turn limit): " + projectPath
	default:
		return memory.StageCompleted, "navigator bootstrap completed: " + projectPath
	}
}

// beginBootstrapExecution creates the executions row (running) with key_source
// like any execution. Each run has its own task id (TASK-693), so the claim is
// generation 0; the lookup stays for a row of the same id that already exists. Returns "" when there is no store or the claim was lost.
//
// GH-7097: the row gets a bootstrap_started event at once, its heartbeat for
// the orphan-running sweep of a daemon (whose dispatcher never holds this
// task id) and the first line of its run story.
func (r *Runner) beginBootstrapExecution(lifecycle *ExecutionLifecycle, task *Task) string {
	if r.logStore == nil {
		return ""
	}
	gen := 0
	if last, _, found, err := r.logStore.LatestClaimGeneration(task.ID, task.ProjectPath); err == nil && found {
		gen = last + 1
	}
	id, err := lifecycle.Begin(task, ExecStatusRunning, gen)
	if err != nil {
		r.log.Warn("Failed to record navigator bootstrap execution", slog.Any("error", err))
		return ""
	}
	r.recordExecutionEvent(id, memory.StageBootstrapStarted, "navigator bootstrap started: "+task.ProjectPath)
	return id
}

// ensureNavigatorScaffold creates the Navigator directory when missing so the
// README sections the session fills exist. TASK-690: a project that does not
// track the directory gets it in the info/exclude file of its git directory.
func ensureNavigatorScaffold(ctx context.Context, r *Runner, projectPath string) error {
	initializer, err := NewNavigatorInitializer(r.log)
	if err != nil {
		return fmt.Errorf("navigator bootstrap: %w", err)
	}
	if !initializer.IsInitialized(projectPath) {
		if err := initializer.Initialize(projectPath); err != nil {
			// A scaffold that failed in the middle left files: they stay
			// out of git too.
			excludeNavigatorFromGit(ctx, r.log, projectPath, projectPath, "")
			return fmt.Errorf("navigator bootstrap: scaffold: %w", err)
		}
	}
	// No task here: the default branch of origin of the project decides.
	excludeNavigatorFromGit(ctx, r.log, projectPath, projectPath, "")
	return nil
}

// navigatorBootstrapBranchPrefix starts the branch of a bootstrap workspace.
// The branch lives in the workspace only: a bootstrap commits nothing and
// pushes nothing.
const navigatorBootstrapBranchPrefix = "pilot/"

// prepareNavigatorBootstrapWorkspace makes the work place of a bootstrap
// session with run_as_user set: an agent workspace of projectPath at its HEAD
// commit (createAgentWorkspace, the clone a task run gets, owned by the agent
// user) with the .agent directory of the project copied in
// (copyNavigatorToAgentWorkspace, the untracked scaffold included). It returns
// the path and the removal of the workspace; on an error nothing is left.
//
// Decision: the agent workspace of a task run, not a plain copy of the tree.
// It reads only what git tracks plus .agent, the daemon writes no file inside
// the workspace root, the name is one the workspace sweep knows, and the
// copy-back (copyNavigatorBackNoFollow) needs a git repository in the
// workspace to list its tracked paths. Its one need a bootstrap lacks is a
// branch: a branch of the workspace alone, pilot/bootstrap-<date>-<8 hex>, on HEAD.
func prepareNavigatorBootstrapWorkspace(ctx context.Context, projectPath, taskID string) (string, func(), error) {
	m := NewWorktreeManager(projectPath)
	ws, _, err := m.createAgentWorkspace(ctx, taskID, navigatorBootstrapBranchPrefix+taskID, "HEAD")
	if err != nil {
		return "", nil, fmt.Errorf("navigator bootstrap: run_as_user is set and the agent workspace could not be made: %w", err)
	}
	var once sync.Once
	remove := func() { once.Do(func() { removeNavigatorBootstrapWorkspace(ws) }) }
	if err := copyNavigatorToAgentWorkspace(projectPath, ws); err != nil {
		remove()
		return "", nil, fmt.Errorf("navigator bootstrap: run_as_user is set and the Navigator files could not be copied into the agent workspace: %w", err)
	}
	// TASK-690: the copied folder stays out of git when the project does
	// not track it.
	excludeNavigatorFromGit(ctx, nil, ws, projectPath, "")
	return ws, remove, nil
}

// removeNavigatorBootstrapWorkspace stops the processes of the agent user
// still in the workspace and removes it (removeAgentWorkspace).
//
// Decision: not finishAgentWorkspace, which keeps a workspace with commits
// above its base. Nothing of a bootstrap leaves the workspace but the .agent
// files of the copy-back, so a commit there is never work to keep.
func removeNavigatorBootstrapWorkspace(ws string) {
	defer agentWorkspaceBases.Delete(ws)
	s := runAsSettingsNow()
	if n, err := sweepAgentRunProcessesFunc(s, ws); err != nil || n > 0 {
		slog.Warn("navigator bootstrap: processes of the session were stopped, or the sweep failed",
			slog.String("workspace", ws), slog.Int("count", n), slog.Any("error", err))
	}
	if err := removeAgentWorkspace(s, ws); err != nil {
		slog.Error("navigator bootstrap: the agent workspace was not removed",
			slog.String("workspace", ws), slog.Any("error", err))
	}
}

// navigatorFileSums maps the slash path (relative to the project) of each
// regular file under the Navigator directory to a checksum of its content.
type navigatorFileSums map[string]string

// navigatorSnapshotScript lists the regular files under .agent of $1 with
// their checksum and size (`cksum`: "CRC SIZE PATH"); find follows no link.
const navigatorSnapshotScript = `cd -- "$1" || exit 1; [ -d .agent ] || exit 0; exec find .agent -type f -exec cksum {} +`

// snapshotNavigatorFiles reads the checksums of the files under the Navigator
// directory of dir. Inside the workspace root (the automatic bootstrap of a
// task with run_as_user set) the list is made as the agent user. A failure
// gives an empty map: the report then lists every file present at the end.
func snapshotNavigatorFiles(ctx context.Context, dir string) navigatorFileSums {
	sums := navigatorFileSums{}
	agentDir := filepath.Join(dir, navigatorDirName)
	if agent, err := agentFileRoute(agentDir); err != nil || agent {
		if err != nil {
			return sums
		}
		raw, err := runAgentFileScript(ctx, "list", agentDir, navigatorSnapshotScript, nil, dir)
		if err != nil {
			return sums
		}
		for _, line := range strings.Split(string(raw), "\n") {
			f := strings.SplitN(line, " ", 3)
			if len(f) != 3 || !strings.HasPrefix(f[2], navigatorDirName+"/") {
				continue
			}
			sums[f[2]] = f[0] + " " + f[1]
		}
		return sums
	}
	_ = filepath.WalkDir(agentDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(p) // #nosec G304 -- a file under the project's .agent, outside the workspace root.
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return nil
		}
		sum := sha256.Sum256(data)
		sums[filepath.ToSlash(rel)] = hex.EncodeToString(sum[:])
		return nil
	})
	return sums
}

// navigatorFilesChanged lists, sorted, the files of after that are new or
// whose checksum differs from before.
func navigatorFilesChanged(before, after navigatorFileSums) []string {
	var files []string
	for rel, sum := range after {
		if old, ok := before[rel]; !ok || old != sum {
			files = append(files, rel)
		}
	}
	sort.Strings(files)
	return files
}

// navigatorNoEffectWrites counts the write tool calls whose path (absolute or
// relative to sessionPath, the working directory of the session) names no
// file of changed. A call the CLI refused, a write outside the Navigator
// directory that the sweep reverted and a file the copy-back does not carry
// all count.
func navigatorNoEffectWrites(sessionPath string, touched, changed []string) int {
	set := make(map[string]bool, len(changed))
	for _, f := range changed {
		set[f] = true
	}
	n := 0
	for _, p := range touched {
		rel := p
		if filepath.IsAbs(p) {
			var err error
			if rel, err = filepath.Rel(sessionPath, p); err != nil {
				n++
				continue
			}
		}
		if !set[filepath.ToSlash(filepath.Clean(rel))] {
			n++
		}
	}
	return n
}

// navigatorPlaceholderPhrases are the skeleton phrases the scaffold writes into
// the three context sections (contextInjectionSections). Compared lowercase
// with whitespace collapsed.
var navigatorPlaceholderPhrases = []string{
	"fill in during the first task session",
	"fill in as the project grows",
	"fill in the real source tree",
}

// navigatorReadmeHasPlaceholder reports whether any of the three context
// sections of the scaffold's DEVELOPMENT-README.md still carries skeleton text
// or is empty. A missing README or a missing section header is not a
// placeholder: only a scaffolded README is bootstrapped automatically.
func navigatorReadmeHasPlaceholder(projectPath string) bool {
	content, err := agentReadFile(context.Background(), filepath.Join(projectPath, navigatorDirName, "DEVELOPMENT-README.md"))
	if err != nil {
		return false
	}
	return navigatorReadmeTextHasPlaceholder(string(content))
}

// navigatorReadmeTextHasPlaceholder is navigatorReadmeHasPlaceholder for the
// text of a README already read. The copy-back of the README uses it on both
// sides (mergeNavigatorReadmeBack).
func navigatorReadmeTextHasPlaceholder(text string) bool {
	for _, section := range contextInjectionSections {
		body, ok := readmeSectionBody(text, section.header)
		if !ok {
			continue
		}
		if strings.TrimSpace(body) == "" {
			return true
		}
		flat := strings.ToLower(strings.Join(strings.Fields(body), " "))
		for _, phrase := range navigatorPlaceholderPhrases {
			if strings.Contains(flat, phrase) {
				return true
			}
		}
	}
	return false
}

// readmeSectionBody returns the text under header up to the next heading of the
// same or a higher level.
func readmeSectionBody(text, header string) (string, bool) {
	level := len(header) - len(strings.TrimLeft(header, "#"))
	loc := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(header) + `[ \t]*$`).FindStringIndex(text)
	if loc == nil {
		return "", false
	}
	rest := text[loc[1]:]
	next := regexp.MustCompile(`(?m)^#{1,` + fmt.Sprint(level) + `} `).FindStringIndex(rest)
	if next != nil {
		rest = rest[:next[0]]
	}
	return rest, true
}

// maybeBootstrapNavigator runs the bootstrap once per project path before the
// first task when navigator.bootstrap is auto and the README still carries a
// placeholder section. Failures degrade gracefully: the task continues.
//
// GH-5739: the `navigator: false` lookup is keyed on projectPath (the clone the
// config registers), never executionPath — under worktree isolation the latter
// matches no project and the gate would be inert. The once-per-process attempt
// guard is keyed the same way: worktree paths are unique per task, so keying
// on executionPath would re-run a paid session on every task of the project.
func (r *Runner) maybeBootstrapNavigator(ctx context.Context, executionPath, projectPath string) {
	if r.config == nil || r.config.Navigator.BootstrapMode() != NavigatorBootstrapAuto {
		return
	}
	// GH-5732: `navigator: false` projects never get a bootstrap session.
	if r.navigatorEnabledLookup != nil && !r.navigatorEnabledLookup(projectPath) {
		r.log.Debug("Navigator bootstrap skipped: navigator disabled for project",
			slog.String("project_path", projectPath),
			slog.String("execution_path", executionPath),
		)
		return
	}
	if !navigatorReadmeHasPlaceholder(executionPath) {
		return
	}
	// A failed or partial run must not retry on every task of this daemon.
	if _, loaded := r.navBootstrapAttempted.LoadOrStore(projectPath, struct{}{}); loaded {
		return
	}
	// GH-7096: executionPath is already the place of the task (with
	// run_as_user its agent workspace); the session runs there.
	//
	// Decision (TASK-690): the scaffold step inside asks the git exclude with
	// executionPath and no base branch. Passing the clone and the base branch
	// of the task needs two more arguments in this chain, so the call stays;
	// maybeInitNavigator wrote the line from the clone and the base branch of
	// the task just before this call, and the helper never removes a line.
	res, err := r.executeNavigatorBootstrap(ctx, executionPath, false)
	if err != nil {
		r.log.Warn("Navigator bootstrap failed", slog.String("path", executionPath), slog.Any("error", err))
		return
	}
	r.log.Info("Navigator bootstrap finished",
		slog.String("path", executionPath),
		slog.Int("files_written", len(res.FilesWritten)),
		slog.Int("no_effect_writes", res.NoEffectWrites),
		slog.Bool("partial", res.Partial),
		slog.Float64("cost_usd", res.CostUSD),
	)
}
