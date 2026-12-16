package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/qf-studio/pilot/internal/executor/secretpatterns"
)

// TASK-651 (design: .agent/system/agent-isolation-design.md, 4.2): with
// claude_code.run_as_user set, a task run gets an agent workspace instead of a
// git worktree: a clone that the agent user creates and owns, a direct child
// of the workspace root, named pilot-ws-PROJECT-TASK-NANOSECONDS. It shares no
// .git directory, no alternates file and no object file with the daemon's
// repository, and the agent user never reads that repository: the daemon
// sends the base commit as a bundle on standard input. Every command that
// creates or changes a file in the workspace runs as the agent user (gitCmd,
// agentCommand). With the option empty nothing here runs.

const (
	// agentWorkspacePrefix starts the name of every workspace and of its
	// bundle file.
	agentWorkspacePrefix = "pilot-ws-"
	// agentWorkspaceBundleSuffix ends the name of the bundle file of a
	// workspace: <workspace name>.bundle, next to the workspace.
	agentWorkspaceBundleSuffix = ".bundle"
	// agentWorkspaceBaseRefPrefix holds the temporary ref in the daemon's
	// repository that names the base commit for git bundle create.
	agentWorkspaceBaseRefPrefix = "refs/pilot/ws-base/"
	// agentWorkspaceRemoveTimeout bounds the rm -rf of a workspace.
	agentWorkspaceRemoveTimeout = 60 * time.Second
	// agentWorkspaceProjectLen is the length of PROJECT in a workspace name.
	agentWorkspaceProjectLen = 8
	// agentWorkspaceLostAge is the age after which a sweep removes a
	// workspace whose commits are not safe outside it.
	agentWorkspaceLostAge = 7 * 24 * time.Hour
	// agentWorkspaceTipUnsafe is the reason a workspace stays when
	// agentWorkspaceTipSafe is false.
	agentWorkspaceTipUnsafe = "a commit of the workspace is in no ref of the daemon's repository"
)

// agentWorkspaceAge is the age of the workspace at path, from the NANOSECONDS
// of its name; false when the name holds none. A seam: tests replace it.
var agentWorkspaceAge = func(path string) (time.Duration, bool) {
	name := strings.TrimSuffix(filepath.Base(path), agentWorkspaceBundleSuffix)
	ns, err := strconv.ParseInt(name[strings.LastIndexByte(name, '-')+1:], 10, 64)
	if err != nil {
		return 0, false
	}
	return time.Since(time.Unix(0, ns)), true
}

// agentWorkspaceStoreScript stores standard input as the file $1, which must
// not exist, readable by the agent user only.
const agentWorkspaceStoreScript = `set -C; umask 077; exec cat > "$1"`

// agentWorkspaceAfterTransport, when set, runs between the transport and the
// checks of createAgentWorkspace. Tests only.
var agentWorkspaceAfterTransport func(wsPath string)

// agentWorkspaceCreationSectionHook is a test seam: when non-nil it is called
// inside the section of createAgentWorkspace on the daemon's repository (with
// the repository creation lock held). It is nil in production.
var agentWorkspaceCreationSectionHook func()

// workspaceProjectID is PROJECT of a workspace name: the first 8 hex
// characters of the SHA-256 of the canonical path of the daemon's repository.
func workspaceProjectID(repoPath string) (string, error) {
	canon, err := resolveGitRoutePath(repoPath)
	if err != nil {
		return "", fmt.Errorf("agent workspace: resolve repository %q: %w", repoPath, err)
	}
	sum := sha256.Sum256([]byte(canon))
	return hex.EncodeToString(sum[:])[:agentWorkspaceProjectLen], nil
}

// parseAgentWorkspaceName returns PROJECT and TASK of a workspace name or of
// the name of its bundle file. The project of a workspace is read from its
// name only, never from a file inside it.
func parseAgentWorkspaceName(name string) (project, task string, ok bool) {
	rest, ok := strings.CutPrefix(name, agentWorkspacePrefix)
	if !ok {
		return "", "", false
	}
	rest = strings.TrimSuffix(rest, agentWorkspaceBundleSuffix)
	if len(rest) < agentWorkspaceProjectLen+2 || rest[agentWorkspaceProjectLen] != '-' {
		return "", "", false
	}
	project, rest = rest[:agentWorkspaceProjectLen], rest[agentWorkspaceProjectLen+1:]
	if !isLowerHex(project) {
		return "", "", false
	}
	i := strings.LastIndexByte(rest, '-')
	if i <= 0 || !isDigits(rest[i+1:]) {
		return "", "", false
	}
	return project, rest[:i], true
}

func isLowerHex(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return s != ""
}

func isDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}

// agentWorkspaceRoot is the resolved workspace root of s.
func agentWorkspaceRoot(s *runAsSettings) (string, error) {
	if s == nil || s.workspaceRoot == "" {
		return "", errors.New("agent workspace: run_as_user is not set")
	}
	root, err := resolveGitRoutePath(s.workspaceRoot)
	if err != nil {
		return "", fmt.Errorf("agent workspace: resolve run_as_workspace_dir %q: %w", s.workspaceRoot, err)
	}
	return root, nil
}

// createAgentWorkspace creates the agent workspace of a task run and returns
// its path and a cleanup function with the contract of the worktree cleanup
// (safe to call more than once; it removes the workspace through
// removeAgentWorkspace when its commits are safe, finishAgentWorkspace, and
// deletes no branch of the daemon's repository).
//
// baseRef has the meaning of the baseBranch of CreateWorktreeWithBranch: an
// explicit ref (origin/BRANCH, a commit SHA, FETCH_HEAD) or "" for a fresh
// fetch of the base branch of m. The daemon resolves it to a commit SHA in its
// own repository. Before it returns, the daemon checks the result
// (verifyAgentWorkspace); a failed check removes the workspace.
//
// Decision: a method of WorktreeManager, not a function of the repository
// path: an empty baseRef needs the configured base branch (SetBaseBranch)
// exactly as CreateWorktreeWithBranch does.
func (m *WorktreeManager) createAgentWorkspace(ctx context.Context, taskID, branch, baseRef string) (string, func(), error) {
	if err := runAsSpawnError(); err != nil {
		return "", nil, err
	}
	s := runAsSettingsNow()
	root, err := agentWorkspaceRoot(s)
	if err != nil {
		return "", nil, err
	}
	// The preflight result lives as long as the process; the daemon creates
	// data entries at run time, so the modes are read again for each run.
	if failed := checkRunAsDataDirModes(s); failed != "" {
		return "", nil, fmt.Errorf("agent workspace: %s", failed)
	}
	if taskID == "" {
		// A name without TASK is never parsed, so no sweep would remove it.
		return "", nil, errors.New("agent workspace: no task ID")
	}
	if branch == "" {
		return "", nil, errors.New("agent workspace: no task branch")
	}
	project, err := workspaceProjectID(m.repoPath)
	if err != nil {
		return "", nil, err
	}
	// GH-6810: the steps on the daemon's repository (the identity, the base
	// branch, the fetch and its FETCH_HEAD, the SHA, the temporary base ref
	// and the bundle of the transport, the hard-link check) run under the
	// creation lock of the repository, so two runs of one repository never
	// race on a ref lock or read each other's FETCH_HEAD. The removal of a
	// failed workspace and the steps after the check work only in the clone
	// and run without it.
	m.createMu.Lock()
	locked := true
	unlock := func() {
		if locked {
			locked = false
			m.createMu.Unlock()
		}
	}
	defer unlock()
	if agentWorkspaceCreationSectionHook != nil {
		agentWorkspaceCreationSectionHook()
	}

	// Before the first git command of the agent user in the workspace.
	rememberAgentGitIdentity(ctx, project, m.repoPath)

	base := m.resolveBaseBranch(ctx)
	ref := baseRef
	if ref == "" {
		if ref, err = fetchOriginBranchForWorktree(ctx, m.repoPath, base); err != nil {
			return "", nil, err
		}
	}
	sha, err := resolveCommitSHA(ctx, m.repoPath, ref)
	if err != nil {
		return "", nil, err
	}

	name := fmt.Sprintf("%s%s-%s-%d", agentWorkspacePrefix, project, sanitizeBranchName(taskID), time.Now().UnixNano())
	wsPath := filepath.Join(root, name)
	remove := func() {
		agentWorkspaceBases.Delete(wsPath)
		_ = removeAgentWorkspace(s, wsPath)
	}

	if err := transportWorkspaceBase(ctx, m.repoPath, wsPath, sha, branch, base); err != nil {
		unlock()
		remove()
		return "", nil, err
	}
	if agentWorkspaceAfterTransport != nil {
		agentWorkspaceAfterTransport(wsPath)
	}
	// The last step on the daemon's repository: hardLinkedObject in the check
	// reads its object directory (git rev-parse --git-common-dir and a walk).
	err = verifyAgentWorkspace(ctx, m.repoPath, wsPath, sha, branch, base)
	unlock()
	if err != nil {
		remove()
		return "", nil, err
	}

	rec := &agentWorkspaceRecord{base: sha, branch: branch, taskID: taskID, daemonRepo: m.repoPath}
	agentWorkspaceBases.Store(wsPath, rec)

	slog.Info("Created agent workspace with branch",
		slog.String("task_id", taskID),
		slog.String("branch", branch),
		slog.String("base_ref", ref),
		slog.String("base_sha", sha),
		slog.String("workspace", wsPath),
	)
	var once sync.Once
	return wsPath, func() { once.Do(func() { finishAgentWorkspace(s, wsPath, rec) }) }, nil
}

// agentWorkspaceBases holds the record of each live agent workspace by its
// path (agentWorkspaceRecord). The daemon records it: the refs of the
// workspace are the agent's. Stored when createAgentWorkspace returns,
// deleted by its cleanup.
var agentWorkspaceBases sync.Map

// agentWorkspaceRecord is what the daemon knows of a live agent workspace:
// the base commit (the ^BASE of the hand-over, handOverBranch), the task
// branch, the task, the daemon's repository, and what became of the commits:
// the head of the last hand-over, whether the last push of a hand-over
// succeeded, and the commit a recovery ref of this run pins.
type agentWorkspaceRecord struct {
	base, branch, taskID, daemonRepo string

	mu          sync.Mutex
	handOverSHA string
	pushed      bool
	recoverySHA string
}

func (r *agentWorkspaceRecord) setHandOver(sha string, pushed bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.handOverSHA, r.pushed = sha, pushed
}

func (r *agentWorkspaceRecord) setRecovery(sha string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recoverySHA = sha
}

func (r *agentWorkspaceRecord) state() (handOverSHA string, pushed bool, recoverySHA string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.handOverSHA, r.pushed, r.recoverySHA
}

// agentWorkspaceRecordOf is the record of the workspace at path, nil when
// none is on record.
func agentWorkspaceRecordOf(path string) *agentWorkspaceRecord {
	if v, ok := agentWorkspaceBases.Load(filepath.Clean(path)); ok {
		rec, _ := v.(*agentWorkspaceRecord)
		return rec
	}
	return nil
}

// agentWorkspaceBase is the base commit of the workspace at path, "" when
// none is on record.
func agentWorkspaceBase(path string) string {
	if rec := agentWorkspaceRecordOf(path); rec != nil {
		return rec.base
	}
	return ""
}

// finishAgentWorkspace is the cleanup of the agent workspace of a run. The
// workspace is removed only when its commits are safe outside it: the last
// push of a hand-over succeeded or a recovery ref of this run holds them in
// the daemon's repository, and in both cases agentWorkspaceTipSafe holds; or
// the workspace has no commit above the base. In any
// other case it stays and one Error line names its path; the sweep at the
// daemon start (sweepAgentWorkspaces) removes it later. Once the workspace is
// removed, the hand-over ref of the task is deleted (removeHandOverRef).
func finishAgentWorkspace(s *runAsSettings, wsPath string, rec *agentWorkspaceRecord) {
	// The record stays until the decision: agentWorkspaceTipSafe reads the
	// base from it.
	defer agentWorkspaceBases.Delete(wsPath)
	// TASK-656: before the workspace is removed or kept, stop each process of
	// the agent user that still works in it (a setsid shell is outside the
	// group of the kill). A failure never changes the result of the run.
	if n, err := sweepAgentRunProcessesFunc(s, wsPath); err != nil || n > 0 {
		slog.Warn("agent workspace process sweep: processes of the run were stopped, or the sweep failed",
			slog.String("task_id", rec.taskID),
			slog.String("workspace", wsPath),
			slog.Int("count", n),
			slog.Any("error", err),
		)
	}
	ctx, cancel := context.WithTimeout(context.Background(), agentWorkspaceRemoveTimeout)
	defer cancel()
	if why := agentWorkspaceKeepReason(ctx, wsPath, rec); why != "" {
		slog.Error("agent workspace kept: its commits are not safe outside it",
			slog.String("task_id", rec.taskID),
			slog.String("branch", rec.branch),
			slog.String("path", wsPath),
			slog.String("reason", why),
		)
		return
	}
	if removeAgentWorkspace(s, wsPath) != nil {
		return
	}
	if err := removeHandOverRef(rec.daemonRepo, rec.taskID); err != nil {
		slog.Warn("agent workspace removed, its hand-over ref was not",
			slog.String("task_id", rec.taskID), slog.String("repo", rec.daemonRepo), slog.Any("error", err))
	}
}

// agentWorkspaceKeepReason is "" when the workspace at wsPath may be removed
// (finishAgentWorkspace), else why it stays. Decision: the count of the
// commits above the base runs in the workspace as the agent user, so the agent
// can make it read 0; that only loses the agent's own work, and every commit
// that left the workspace is checked by the daemon in its own repository.
func agentWorkspaceKeepReason(ctx context.Context, wsPath string, rec *agentWorkspaceRecord) string {
	if _, err := os.Lstat(wsPath); errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	_, pushed, recoverySHA := rec.state()
	if pushed || (recoverySHA != "" && daemonRefSHA(ctx, rec.daemonRepo, recoveryRefName(rec.taskID)) == recoverySHA) {
		if !agentWorkspaceTipSafe(ctx, wsPath, rec.daemonRepo) {
			return agentWorkspaceTipUnsafe
		}
		return ""
	}
	cmd := gitCommandIn(ctx, wsPath, append(secretpatterns.HooksOffArgs(),
		"rev-list", "--count", "HEAD", "--branches", "^"+rec.base)...)
	appendGitEnv(cmd, "GIT_NO_REPLACE_OBJECTS=1")
	out, err := cmd.Output()
	if err != nil {
		return fmt.Sprintf("the commits above the base %s could not be counted: %v", rec.base, err)
	}
	if n := strings.TrimSpace(string(out)); n != "0" {
		return fmt.Sprintf("%s commit(s) above the base %s were not pushed and no recovery ref holds them", n, rec.base)
	}
	return ""
}

// agentWorkspaceTipSafe reports whether the commits of HEAD and of every ref
// of the workspace at wsPath (refs/heads/, refs/stash, tags and any other ref)
// are safe in the daemon's repository daemonRepo: each exists there and a ref
// of refs/remotes/, refs/pilot-recovery/ or refs/pilot/handover/ contains it,
// or it is the base of the workspace (agentWorkspaceBase) or an ancestor of
// the base. With no base on record (the sweep after a daemon start), a local
// branch of the daemon's repository counts as well: the base of the run may be
// only there. The commits are read as the agent user in the workspace (hooks
// off, replace refs off). A read error, a value that is not a full hex object
// name, or a commit the daemon's repository does not have gives false.
//
// Decision: one rev-list in the daemon's repository, as the daemon user
// (handOverDaemonGit), checks all commits at once: a commit is contained in a
// ref of the globs, or is an ancestor of the base, exactly when the walk from
// it with those refs and the base excluded lists nothing; a commit it does not
// have fails the walk. That is for-each-ref --contains of each commit in one
// process. The base is the daemon's record; the sweep has none.
//
// Decision: refs/heads/ of the daemon's repository is excluded only with no
// record. With a record the base is known, and a local branch of the daemon
// is no place the commits of the run were taken to.
func agentWorkspaceTipSafe(ctx context.Context, wsPath, daemonRepo string) bool {
	// git would search the parents of a workspace with no .git directory.
	if fi, err := os.Lstat(filepath.Join(wsPath, ".git")); err != nil || !fi.IsDir() {
		return false
	}
	read := gitCommandIn(ctx, wsPath, append(secretpatterns.HooksOffArgs(), "rev-parse", "HEAD", "--all")...)
	appendGitEnv(read, "GIT_NO_REPLACE_OBJECTS=1")
	out, err := read.Output()
	if err != nil {
		return false
	}
	tips := strings.Fields(string(out))
	if len(tips) == 0 {
		return false
	}
	for _, sha := range tips {
		if (len(sha) != 40 && len(sha) != 64) || !isLowerHex(sha) {
			return false
		}
	}
	args := append(append([]string{"rev-list"}, tips...),
		"--not", "--glob=refs/remotes/", "--glob=refs/pilot-recovery/", "--glob=refs/pilot/handover/")
	if base := agentWorkspaceBase(wsPath); base != "" {
		args = append(args, base)
	} else {
		args = append(args, "--glob=refs/heads/")
	}
	walk := handOverDaemonGit(ctx, daemonRepo, handOverGitArgs(args...)...)
	appendGitEnv(walk, "GIT_NO_REPLACE_OBJECTS=1")
	out, err = walk.Output()
	return err == nil && strings.TrimSpace(string(out)) == ""
}

// daemonRefSHA is the commit ref holds in the daemon's repository, "" when it
// does not resolve.
func daemonRefSHA(ctx context.Context, daemonRepo, ref string) string {
	cmd := handOverDaemonGit(ctx, daemonRepo, handOverGitArgs("rev-parse", "--verify", "-q", ref+"^{commit}")...)
	appendGitEnv(cmd, "GIT_NO_REPLACE_OBJECTS=1")
	out, err := cmd.Output()
	sha := strings.TrimSpace(string(out))
	if err != nil || !isLowerHex(sha) {
		return ""
	}
	return sha
}

// resolveCommitSHA resolves ref to a commit SHA in the daemon's repository.
func resolveCommitSHA(ctx context.Context, repoPath, ref string) (string, error) {
	out, err := gitCommandIn(ctx, repoPath, "rev-parse", "--verify", "-q", ref+"^{commit}").Output()
	sha := strings.TrimSpace(string(out))
	if err != nil || sha == "" || !isLowerHex(sha) {
		return "", fmt.Errorf("agent workspace: base %q is not a commit in %s: %v", ref, repoPath, err)
	}
	return sha, nil
}

// transportWorkspaceBase is the whole transport of the base commit from the
// daemon's repository into a new workspace. The daemon names sha with a
// temporary ref, runs git bundle create with the output on standard output
// and pipes it into a process of the agent user that stores it as the bundle
// file next to wsPath. Then, as the agent user: git init wsPath, for a
// shallow daemon's repository its shallow boundary as the shallow file of the
// workspace (shallowBoundary), one fetch from the bundle file, the task branch at sha, refs/remotes/origin/BASE at
// sha (base is the base branch of the run), the origin URL of the daemon's
// repository without a user or password part, and the removal of the bundle
// file. The temporary ref and the bundle file are removed in every outcome.
// The agent user never reads the daemon's repository and the daemon writes no
// file into the workspace root.
//
// Decision: origin/BASE is at the base commit, also for an explicit base (a
// fix continuation): the commit count and the merge-base of a run compare
// against origin/BASE (CountNewCommitsAgainstOrigin, resolveMergeBaseSHA), and
// the agent user gets no credential to fetch it; at the base commit they
// count the commits of this run.
func transportWorkspaceBase(ctx context.Context, repoPath, wsPath, sha, branch, base string) error {
	root := filepath.Dir(wsPath)
	bundlePath := wsPath + agentWorkspaceBundleSuffix
	tmpRef := agentWorkspaceBaseRefPrefix + filepath.Base(wsPath)
	// Cleanup runs even when ctx is done.
	cleanupCtx := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.WithoutCancel(ctx), agentWorkspaceRemoveTimeout)
	}

	if out, err := gitCommandIn(ctx, repoPath, "update-ref", tmpRef, sha).CombinedOutput(); err != nil {
		return fmt.Errorf("agent workspace: name the base commit: %w: %s", err, out)
	}
	defer func() {
		cctx, cancel := cleanupCtx()
		defer cancel()
		if out, err := gitCommandIn(cctx, repoPath, "update-ref", "-d", tmpRef).CombinedOutput(); err != nil {
			slog.Warn("agent workspace: delete of the temporary base ref failed",
				slog.String("ref", tmpRef), slog.Any("error", err), slog.String("output", strings.TrimSpace(string(out))))
		}
	}()

	// Removal of the bundle file, as the agent user, in every outcome after
	// the store started.
	defer func() {
		cctx, cancel := cleanupCtx()
		defer cancel()
		cmd, err := agentCommand(cctx, "rm", "-f", "--", bundlePath)
		if err == nil {
			setAgentToolEnv(cmd, gitAgentBaseEnv())
			var out []byte
			if out, err = cmd.CombinedOutput(); err != nil {
				err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
			}
		}
		if err != nil {
			slog.Warn("agent workspace: removal of the bundle file failed",
				slog.String("path", bundlePath), slog.Any("error", err))
		}
	}()

	shallow, err := shallowBoundary(ctx, repoPath)
	if err != nil {
		return err
	}

	pr, pw, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("agent workspace: pipe: %w", err)
	}
	bundle := gitCommandIn(ctx, repoPath, "bundle", "create", "-", tmpRef)
	var bundleErr bytes.Buffer
	bundle.Stdout, bundle.Stderr = pw, &bundleErr
	store, err := agentCommand(ctx, "sh", "-c", agentWorkspaceStoreScript, "sh", bundlePath)
	if err != nil {
		_ = pr.Close()
		_ = pw.Close()
		return fmt.Errorf("agent workspace: store the bundle: %w", err)
	}
	setAgentToolEnv(store, gitAgentBaseEnv())
	var storeOut bytes.Buffer
	store.Stdin, store.Stdout, store.Stderr = pr, &storeOut, &storeOut
	if err := bundle.Start(); err != nil {
		_ = pr.Close()
		_ = pw.Close()
		return fmt.Errorf("agent workspace: git bundle create: %w", err)
	}
	storeStartErr := store.Start()
	// The children hold their own copies; closed here, the store sees the end
	// of the stream and a store that died gives git bundle a broken pipe.
	_ = pr.Close()
	_ = pw.Close()
	var storeErr error
	if storeStartErr != nil {
		storeErr = storeStartErr
	} else {
		storeErr = store.Wait()
	}
	bundleWaitErr := bundle.Wait()
	// A store that failed breaks the pipe of git bundle: its error is the cause.
	if storeErr != nil {
		return fmt.Errorf("agent workspace: store the bundle as the agent user: %w: %s", storeErr, strings.TrimSpace(storeOut.String()))
	}
	if bundleWaitErr != nil {
		return fmt.Errorf("agent workspace: git bundle create: %w: %s", bundleWaitErr, strings.TrimSpace(bundleErr.String()))
	}

	steps := []struct {
		what string
		dir  string
		args []string
	}{
		{what: "git init", dir: root, args: []string{"init", "-q", wsPath}},
		{what: "fetch from the bundle", dir: wsPath, args: []string{"fetch", "-q", "--no-tags", bundlePath, tmpRef}},
		{what: "task branch", dir: wsPath, args: []string{"checkout", "-q", "-B", branch, sha}},
		{what: "origin/" + base, dir: wsPath, args: []string{"update-ref", "refs/remotes/origin/" + base, sha}},
	}
	for i, st := range steps {
		if out, err := gitCommandIn(ctx, st.dir, st.args...).CombinedOutput(); err != nil {
			return fmt.Errorf("agent workspace: %s: %w: %s", st.what, err, strings.TrimSpace(string(out)))
		}
		if i == 0 && shallow != "" {
			if err := storeWorkspaceShallow(ctx, wsPath, shallow); err != nil {
				return err
			}
		}
	}

	// The origin URL is the daemon's, read in the daemon's repository; a
	// repository without one gives a workspace without one.
	if out, err := gitCommandIn(ctx, repoPath, "remote", "get-url", "origin").Output(); err == nil {
		originURL, err := stripURLCredentials(strings.TrimSpace(string(out)))
		if err != nil {
			return err
		}
		if out, err := gitCommandIn(ctx, wsPath, "remote", "add", "origin", originURL).CombinedOutput(); err != nil {
			return fmt.Errorf("agent workspace: origin URL: %w: %s", err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// shallowBoundary returns the shallow file of the daemon's repository (the
// commit ids of its shallow boundary, one for each line) when the repository
// is shallow, "" when it is not.
//
// GH-7138: the bundle of a shallow clone holds the base commit, which names a
// parent the clone does not have. A workspace that is not shallow walks to that
// parent in the fetch from the bundle and fails ("did not send all necessary
// objects"). Decision: the workspace gets the boundary of the daemon's
// repository before the fetch (storeWorkspaceShallow); git fetch
// --update-shallow and --depth=1 from a bundle fail with the same error.
func shallowBoundary(ctx context.Context, repoPath string) (string, error) {
	out, err := gitCommandIn(ctx, repoPath, "rev-parse", "--is-shallow-repository").Output()
	if err != nil {
		return "", fmt.Errorf("agent workspace: read whether %s is shallow: %w", repoPath, err)
	}
	if strings.TrimSpace(string(out)) != "true" {
		return "", nil
	}
	out, err = gitCommandIn(ctx, repoPath, "rev-parse", "--git-path", "shallow").Output()
	if err != nil {
		return "", fmt.Errorf("agent workspace: find the shallow file of %s: %w", repoPath, err)
	}
	path := strings.TrimSpace(string(out))
	if !filepath.IsAbs(path) {
		path = filepath.Join(repoPath, path)
	}
	raw, err := os.ReadFile(path) //nolint:gosec // the shallow file of the daemon's own repository
	if err != nil {
		return "", fmt.Errorf("agent workspace: read the shallow file of %s: %w", repoPath, err)
	}
	var ids strings.Builder
	for _, line := range strings.Split(string(raw), "\n") {
		id := strings.TrimSpace(line)
		if id == "" {
			continue
		}
		if !isLowerHex(id) {
			return "", fmt.Errorf("agent workspace: the shallow file of %s holds %q, not a commit id", repoPath, id)
		}
		ids.WriteString(id + "\n")
	}
	if ids.Len() == 0 {
		return "", fmt.Errorf("agent workspace: %s is shallow and its shallow file %s holds no commit id", repoPath, path)
	}
	return ids.String(), nil
}

// storeWorkspaceShallow writes ids as the shallow file of the git directory of
// the new workspace wsPath, as the agent user (agentWorkspaceStoreScript), so
// the fetch from the bundle stops at the boundary of the daemon's repository.
func storeWorkspaceShallow(ctx context.Context, wsPath, ids string) error {
	cmd, err := agentCommand(ctx, "sh", "-c", agentWorkspaceStoreScript, "sh", filepath.Join(wsPath, ".git", "shallow"))
	if err != nil {
		return fmt.Errorf("agent workspace: shallow boundary: %w", err)
	}
	setAgentToolEnv(cmd, gitAgentBaseEnv())
	cmd.Stdin = strings.NewReader(ids)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("agent workspace: shallow boundary: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// stripURLCredentials removes the user and password part of a remote URL: the
// userinfo of a URL with a scheme, the user@ of the scp form user@host:path.
// The error never holds the URL, which may carry a credential.
func stripURLCredentials(raw string) (string, error) {
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil {
			return "", errors.New("agent workspace: the origin URL of the repository does not parse")
		}
		u.User = nil
		return u.String(), nil
	}
	colon := strings.IndexByte(raw, ':')
	slash := strings.IndexByte(raw, '/')
	if colon > 0 && (slash < 0 || colon < slash) {
		if at := strings.LastIndexByte(raw[:colon], '@'); at >= 0 {
			return raw[at+1:], nil
		}
	}
	return raw, nil
}

// verifyAgentWorkspace is the check of the daemon before createAgentWorkspace
// returns: the daemon user can list the workspace; the task branch is at sha;
// the objects directory is a directory, not a symbolic link; the repository
// has no alternates file and no object file that is a hard link into the
// daemon's repository; it holds no ref other than the task branch and
// refs/remotes/origin/BASE, both at sha (the fetched base is FETCH_HEAD); no
// bundle file is left in the workspace root. The git commands run in the
// workspace, so as the agent user.
func verifyAgentWorkspace(ctx context.Context, repoPath, wsPath, sha, branch, base string) error {
	fail := func(format string, args ...any) error {
		return fmt.Errorf("agent workspace check failed: "+format, args...)
	}
	if _, err := os.ReadDir(wsPath); err != nil {
		return fail("the daemon user cannot list %s: %v", wsPath, err)
	}
	head, err := gitCommandIn(ctx, wsPath, "rev-parse", "--verify", "-q", "refs/heads/"+branch).Output()
	if got := strings.TrimSpace(string(head)); err != nil || got != sha {
		return fail("head of %s is %q, want the base commit %s (%v)", branch, got, sha, err)
	}
	gitDir := filepath.Join(wsPath, ".git")
	if fi, err := os.Lstat(gitDir); err != nil || !fi.IsDir() {
		return fail(".git of %s is not a directory", wsPath)
	}
	objects := filepath.Join(gitDir, "objects")
	if fi, err := os.Lstat(objects); err != nil || !fi.IsDir() {
		return fail("the objects directory of %s is not a directory (a symbolic link?)", wsPath)
	}
	for _, name := range []string{"alternates", "http-alternates"} {
		if _, err := os.Lstat(filepath.Join(gitDir, "objects", "info", name)); !errors.Is(err, fs.ErrNotExist) {
			return fail("%s has an objects/info/%s file", wsPath, name)
		}
	}
	if linked, err := hardLinkedObject(ctx, repoPath, objects); err != nil || linked != "" {
		return fail("object file %q is a hard link into the daemon's repository (%v)", linked, err)
	}
	refs, err := gitCommandIn(ctx, wsPath, "for-each-ref", "--format=%(refname) %(objectname)").Output()
	if err != nil {
		return fail("list the refs: %v", err)
	}
	want := map[string]bool{"refs/heads/" + branch + " " + sha: true, "refs/remotes/origin/" + base + " " + sha: true}
	got := strings.Split(strings.TrimSpace(string(refs)), "\n")
	ok := len(got) == len(want)
	for _, line := range got {
		ok = ok && want[line]
	}
	if !ok {
		return fail("refs are %q, want only refs/heads/%s and refs/remotes/origin/%s at %s", got, branch, base, sha)
	}
	if _, err := os.Lstat(wsPath + agentWorkspaceBundleSuffix); !errors.Is(err, fs.ErrNotExist) {
		return fail("the bundle file %s is still in the workspace root", wsPath+agentWorkspaceBundleSuffix)
	}
	return nil
}

// hardLinkedObject returns an object file below objectsDir that is a hard link
// of a file in the objects directory of the daemon's repository, "" when there
// is none. Only files with more than one link are compared.
func hardLinkedObject(ctx context.Context, repoPath, objectsDir string) (string, error) {
	type fileID struct{ dev, ino uint64 }
	linked := map[fileID]string{}
	err := filepath.WalkDir(objectsDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		if dev, ino, nlink, ok := fileLinkID(fi); ok && nlink > 1 {
			linked[fileID{dev, ino}] = p
		}
		return nil
	})
	if err != nil || len(linked) == 0 {
		return "", err
	}
	out, err := gitCommandIn(ctx, repoPath, "rev-parse", "--git-common-dir").Output()
	if err != nil {
		return "", err
	}
	common := strings.TrimSpace(string(out))
	if !filepath.IsAbs(common) {
		common = filepath.Join(repoPath, common)
	}
	var found string
	err = filepath.WalkDir(filepath.Join(common, "objects"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || found != "" || !d.Type().IsRegular() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		if dev, ino, _, ok := fileLinkID(fi); ok {
			if ws, hit := linked[fileID{dev, ino}]; hit {
				found = ws
				return filepath.SkipAll
			}
		}
		return nil
	})
	return found, err
}

// checkAgentWorkspacePath checks a path before its removal as the agent
// user: a direct child of the resolved workspace root, a name that starts with
// pilot-ws-, and no symbolic-link component (filepath.EvalSymlinks equals the
// path). A path that does not exist gives an error that wraps fs.ErrNotExist.
func checkAgentWorkspacePath(s *runAsSettings, path string) error {
	root, err := agentWorkspaceRoot(s)
	if err != nil {
		return err
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return fmt.Errorf("agent workspace %q: not a clean absolute path", path)
	}
	if filepath.Dir(path) != root {
		return fmt.Errorf("agent workspace %q: not a direct child of the workspace root %q", path, root)
	}
	if !strings.HasPrefix(filepath.Base(path), agentWorkspacePrefix) {
		return fmt.Errorf("agent workspace %q: the name does not start with %s", path, agentWorkspacePrefix)
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("agent workspace %q: %w", path, err)
	}
	if real != path {
		return fmt.Errorf("agent workspace %q: has a symbolic-link component (resolves to %q)", path, real)
	}
	return nil
}

// removeAgentWorkspace removes a workspace (or its bundle file) with `rm -rf`
// as the agent user of s, bounded by 60 seconds. A path that fails
// checkAgentWorkspacePath is not removed: one Error line. A path that does not
// exist is nothing to remove. No branch of the daemon's repository is
// deleted: the daemon's repository never got the task branch, and a local
// branch with the same name belongs to another flow. While the preflight
// flag is set it starts no process and logs one Warn line: the settings then
// hold names the preflight did not check (the gateway port check fails before
// the name check).
func removeAgentWorkspace(s *runAsSettings, path string) error {
	if err := runAsSpawnError(); err != nil {
		slog.Warn("agent workspace not removed: the run_as_user preflight did not pass",
			slog.Int("directories", 1), slog.String("path", path), slog.Any("error", err))
		return err
	}
	if err := checkAgentWorkspacePath(s, path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		slog.Error("agent workspace not removed: the path failed the check",
			slog.String("path", path), slog.Any("error", err))
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), agentWorkspaceRemoveTimeout)
	defer cancel()
	cmd, err := agentCommandAs(ctx, s, "rm", "-rf", "--", path)
	if err == nil {
		setAgentToolEnv(cmd, gitAgentBaseEnv())
		var out []byte
		if out, err = cmd.CombinedOutput(); err != nil {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
		}
	}
	if err != nil {
		slog.Error("agent workspace removal as the agent user failed",
			slog.String("path", path), slog.Any("error", err))
		return err
	}
	return nil
}

// agentWorkspaceOrphans returns the direct children of the workspace root
// whose name is a workspace (or bundle file) of the project of repoPath and,
// when taskID is not empty, of that task. Nil when the option is empty. A
// workspace of another project is never returned.
func agentWorkspaceOrphans(repoPath, taskID string) (*runAsSettings, []string, error) {
	s := runAsSettingsNow()
	if s == nil {
		return nil, nil, nil
	}
	root, err := agentWorkspaceRoot(s)
	if err != nil {
		return s, nil, err
	}
	project, err := workspaceProjectID(repoPath)
	if err != nil {
		return s, nil, err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return s, nil, fmt.Errorf("agent workspace: read the workspace root %s: %w", root, err)
	}
	task := sanitizeBranchName(taskID)
	var found []string
	for _, e := range entries {
		p, t, ok := parseAgentWorkspaceName(e.Name())
		if !ok || p != project || (taskID != "" && t != task) {
			continue
		}
		found = append(found, filepath.Join(root, e.Name()))
	}
	return s, found, nil
}

// agentWorkspaceSweeping holds the path of each workspace (or bundle file) a
// sweep of this process handles at the moment: two sweeps at once handle a
// path once.
var agentWorkspaceSweeping sync.Map

// sweepAgentWorkspaces removes the orphan workspaces of the project of
// repoPath (of one task when taskID is set) through removeAgentWorkspace and
// logs one Info line per removed workspace. A workspace with a record of a
// live run (agentWorkspaceBases) is skipped with one Debug line: its cleanup
// decides. A workspace that is not safe (agentWorkspaceTipSafe in repoPath)
// stays with one Error line that names the task, the path and the age (from
// the name, else the modification time of the directory; no age when neither
// is known); one older than agentWorkspaceLostAge is removed with one Error
// line that says its commits are lost. A bundle file is removed as it is. A
// path that is gone right before the removal is skipped. It returns the count
// of the removals it made and the bytes freed. Nothing happens with the option
// empty. While the preflight flag is set it removes nothing, starts no process
// and logs one Warn line with the count of the workspaces it found.
func sweepAgentWorkspaces(repoPath, taskID string) (int, int64) {
	s, orphans, err := agentWorkspaceOrphans(repoPath, taskID)
	if err != nil {
		slog.Warn("agent workspace sweep skipped", slog.String("repo", repoPath), slog.Any("error", err))
		return 0, 0
	}
	if s == nil {
		return 0, 0
	}
	if err := runAsSpawnError(); err != nil {
		slog.Warn("agent workspace sweep skipped: the run_as_user preflight did not pass",
			slog.String("repo", repoPath), slog.Int("directories", len(orphans)), slog.Any("error", err))
		return 0, 0
	}
	removed := 0
	var freed int64
	for _, p := range orphans {
		if size, ok := sweepAgentWorkspace(s, repoPath, p); ok {
			removed++
			freed += size
		}
	}
	return removed, freed
}

// sweepAgentWorkspace is the sweep of one orphan path p: true with the bytes
// freed when it removed p.
func sweepAgentWorkspace(s *runAsSettings, repoPath, p string) (int64, bool) {
	_, task, _ := parseAgentWorkspaceName(filepath.Base(p))
	if agentWorkspaceRecordOf(p) != nil {
		slog.Debug("agent workspace sweep: skipped the workspace of a live run",
			slog.String("task_id", task), slog.String("path", p))
		return 0, false
	}
	if _, busy := agentWorkspaceSweeping.LoadOrStore(p, struct{}{}); busy {
		return 0, false
	}
	defer agentWorkspaceSweeping.Delete(p)

	unsafe := !strings.HasSuffix(p, agentWorkspaceBundleSuffix) && !agentWorkspaceSweepSafe(p, repoPath)
	// Right before the removal: a path another sweep removed is not counted
	// and not logged again.
	fi, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, false
	}
	var lost []any
	if unsafe {
		age, known := agentWorkspaceAge(p)
		if !known && err == nil {
			age, known = time.Since(fi.ModTime()), true
		}
		attrs := []any{slog.String("task_id", task), slog.String("path", p)}
		if known {
			attrs = append(attrs, slog.Duration("age", age))
		}
		if !known || age <= agentWorkspaceLostAge {
			slog.Error("agent workspace kept: "+agentWorkspaceTipUnsafe, attrs...)
			return 0, false
		}
		lost = attrs
	}
	size := dirSizeBytes(p)
	if removeAgentWorkspace(s, p) != nil {
		return 0, false
	}
	if lost != nil {
		slog.Error("Removed orphaned agent workspace older than 7 days: its commits are lost", lost...)
		return size, true
	}
	slog.Info("Removed orphaned agent workspace",
		slog.String("task_id", task),
		slog.String("path", p),
		slog.String("size_mb", fmt.Sprintf("%.1f", float64(size)/(1024*1024))),
	)
	return size, true
}

// agentWorkspaceSweepSafe is agentWorkspaceTipSafe of an orphan workspace,
// bounded by agentWorkspaceRemoveTimeout.
func agentWorkspaceSweepSafe(wsPath, repoPath string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), agentWorkspaceRemoveTimeout)
	defer cancel()
	return agentWorkspaceTipSafe(ctx, wsPath, repoPath)
}
