package secretpatterns

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// ErrPushRefused is matched (errors.Is) by every *PushRangeError and
// *PushScanError, and by the executor's WorkflowPushError. A retry loop must
// treat it as final: the same commits are refused on every attempt.
var ErrPushRefused = errors.New("push refused")

// PushRangeError is the CheckPushRange verdict for a range that holds a secret.
// It names the commit and the file, never the value.
type PushRangeError struct {
	Commit string // short SHA of the commit that adds the secret
	File   string // path of the file, CommitMessageFile or a CommitHeaderFile
	Kind   string // Match.Kind of the hit: KindConfiguredValue or a pattern prefix
}

// CommitMessageFile is PushRangeError.File when the secret is in a commit message.
const CommitMessageFile = "the commit message"

func (e *PushRangeError) Error() string {
	return fmt.Sprintf("push refused: commit %s adds a secret value in %s", e.Commit, printableText(e.File))
}

// newPushRangeError builds the verdict with the file path masked: a path can
// hold the secret itself, and the error, the log line and the alert print it.
// Control bytes of the path are not kept raw (TASK-651), and a long path is
// cut to its last maxPrintedPath characters (GH-6535).
func newPushRangeError(commit, file, kind string) *PushRangeError {
	return &PushRangeError{Commit: commit, File: PrintablePath(file), Kind: kind}
}

// Is makes errors.Is(err, ErrPushRefused) true for a *PushRangeError.
func (e *PushRangeError) Is(target error) bool { return target == ErrPushRefused }

// PushScanError is the verdict for a push the gate cannot clear for a reason
// other than a secret: the push base could not be computed, or a commit's diff
// is too large to scan. It is a refusal (errors.Is ErrPushRefused) but not a
// secret alert: nothing was found, so nothing was leaked.
type PushScanError struct {
	Reason string
}

func (e *PushScanError) Error() string { return "push refused: " + e.Reason }

// Is makes errors.Is(err, ErrPushRefused) true for a *PushScanError.
func (e *PushScanError) Is(target error) bool { return target == ErrPushRefused }

// DefaultMaxCommitScanBytes caps the message and diff output the gate reads
// for one commit. A commit above it is refused rather than scanned in part.
const DefaultMaxCommitScanBytes = 20 << 20

// maxCommitScanBytes is the per-commit cap in force; a var so a test can lower it.
var maxCommitScanBytes = DefaultMaxCommitScanBytes

// netDiffScanFactor sizes the cap of the net diff of the whole range, which
// spans many commits, against the per-commit cap.
const netDiffScanFactor = 5

// PushOptions are the per-project settings of the gate.
type PushOptions struct {
	// DefaultBranch is the project's configured default branch; PushBase tries
	// origin/<DefaultBranch> first. Empty means detect it.
	DefaultBranch string
	// AllowPaths are globs of files that show secret shapes on purpose, on top
	// of the built-in list. A registered value is still refused in them.
	AllowPaths []string
}

// patternAllowlist lists the files that show secret shapes on purpose. It
// mirrors ALLOWLIST in scripts/check-secret-patterns.sh, so a Pilot PR that
// edits them is not refused for its own fixtures. It never excuses a
// registered value.
var patternAllowlist = map[string]bool{
	"CLAUDE.md":                                            true,
	"CONTRIBUTING.md":                                      true,
	"internal/testutil/tokens.go":                          true,
	"scripts/check-secret-patterns.sh":                     true,
	"internal/executor/acceptance_evidence_run_test.go":    true,
	".agent/tasks/archive/TASK-41-test-secret-patterns.md": true,
	"internal/executor/secretpatterns/patterns.txt":        true,
	"internal/executor/secretpatterns/patterns_test.go":    true,
}

// shapesAllowed reports whether file may show secret shapes: it is on the
// built-in list or matches one of the project's allow_paths globs.
func (o PushOptions) shapesAllowed(file string) bool {
	if patternAllowlist[file] {
		return true
	}
	for _, g := range o.AllowPaths {
		if MatchPathGlob(g, file) {
			return true
		}
	}
	return false
}

// MatchPathGlob matches a slash-separated path against a glob. "*" and "?"
// stay inside one path segment, "**" matches any number of segments, and a
// pattern without a slash matches the file name at any depth.
func MatchPathGlob(pattern, file string) bool {
	pattern = strings.TrimPrefix(strings.TrimSpace(pattern), "./")
	if pattern == "" {
		return false
	}
	if !strings.Contains(pattern, "/") {
		return matchSegments([]string{pattern}, []string{path.Base(file)})
	}
	return matchSegments(strings.Split(pattern, "/"), strings.Split(file, "/"))
}

func matchSegments(pat, segs []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			for len(pat) > 0 && pat[0] == "**" {
				pat = pat[1:]
			}
			if len(pat) == 0 {
				return true
			}
			for i := 0; i <= len(segs); i++ {
				if matchSegments(pat, segs[i:]) {
					return true
				}
			}
			return false
		}
		if len(segs) == 0 {
			return false
		}
		if ok, err := path.Match(pat[0], segs[0]); err != nil || !ok {
			return false
		}
		pat, segs = pat[1:], segs[1:]
	}
	return len(segs) == 0
}

// emptyTree is git's well-known empty tree, the diff base for a range with no
// base commit.
const emptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

// PushBase returns the commit a push of head is measured from: the merge base
// of head and the remote default branch. defaultBranch is the project's
// configured default branch and is tried first (origin/<defaultBranch>), then
// origin/HEAD, origin/main and origin/master. It returns "" when none resolves;
// CheckPush then scans only the commits that are on no remote ref.
func PushBase(ctx context.Context, dir, head, defaultBranch string) string {
	base, _ := pushBase(ctx, dir, head, defaultBranch)
	return base
}

// QualifyBranchRef returns the full ref name of a branch under refs/heads. A
// short name is resolved by git through $GIT_DIR/<name> before refs/heads/<name>,
// so a file the session writes in the git dir can stand in for the branch while
// git push sends refs/heads/<name> (GH-6334). HEAD and a name that already
// starts with "refs/" are returned as they are.
func QualifyBranchRef(head string) string {
	if head == "" || head == "HEAD" || strings.HasPrefix(head, "refs/") {
		return head
	}
	return "refs/heads/" + head
}

// isFullCommitID reports whether s is a full commit SHA (40 or 64 lowercase
// hex digits): CheckPush scans it as it is, never as refs/heads/<s>. The
// hand-over push of an agent workspace scans the commit it pushes by its SHA.
func isFullCommitID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// pushBase is PushBase that also returns the context error. git failures stay
// swallowed (a candidate that does not resolve is the normal case), so the
// context is checked after every call: a context that ended must not look like
// "no base" and turn into a scan refusal (GH-6318).
func pushBase(ctx context.Context, dir, head, defaultBranch string) (string, error) {
	var candidates []string
	if b := strings.TrimPrefix(strings.TrimSpace(defaultBranch), "origin/"); b != "" {
		candidates = append(candidates, "origin/"+b)
	}
	out, err := gitOutput(ctx, dir, "symbolic-ref", "--short", "refs/remotes/origin/HEAD")
	if cerr := ctxError(ctx); cerr != nil {
		return "", cerr
	}
	if err == nil {
		if ref := strings.TrimSpace(string(out)); ref != "" {
			candidates = append(candidates, ref)
		}
	}
	candidates = append(candidates, "origin/main", "origin/master")
	for _, ref := range candidates {
		out, err := gitOutput(ctx, dir, "merge-base", head, ref)
		if cerr := ctxError(ctx); cerr != nil {
			return "", cerr
		}
		if err == nil {
			if sha := strings.TrimSpace(string(out)); sha != "" {
				return sha, nil
			}
		}
	}
	return "", nil
}

// ctxError is the context error of ctx as the gate reports it, or nil.
func ctxError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("secret gate: %w", err)
	}
	return nil
}

// CheckPush is CheckPushRange for the commits a push of head would publish,
// measured from PushBase. When no base resolves (a default branch with another
// name and no origin/HEAD, a shallow clone) it scans only the commits that are
// on no remote ref, and refuses with a *PushScanError when it cannot list them.
//
// A cancelled or expired ctx is returned as the context error, never as a
// refusal: git failed because the caller gave up, not because the push cannot be
// cleared (GH-6284). The context is checked after every git call of the no-base
// path, so no further git call starts once it has ended (GH-6318).
func CheckPush(ctx context.Context, dir, head string, opts PushOptions) error {
	if err := ctxError(ctx); err != nil {
		return err
	}
	if !isFullCommitID(head) {
		head = QualifyBranchRef(head)
	}
	base, err := pushBase(ctx, dir, head, opts.DefaultBranch)
	if err != nil {
		return err
	}
	if base != "" {
		return checkRange(ctx, dir, base, []string{base + ".." + head}, head, opts)
	}
	out, err := gitOutput(ctx, dir, "rev-list", "--reverse", head, "--not", "--remotes")
	if cerr := ctxError(ctx); cerr != nil {
		return cerr
	}
	if err != nil {
		return &PushScanError{Reason: "the push base could not be computed: no merge base with the default branch and the commits not on a remote could not be listed"}
	}
	oldest, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	if oldest == "" {
		return nil // every commit is already on a remote ref: nothing to publish
	}
	diffBase, logArgs := emptyTree, []string{head, "--not", "--remotes"}
	parent, perr := gitOutput(ctx, dir, "rev-parse", "--verify", "--quiet", oldest+"^")
	if cerr := ctxError(ctx); cerr != nil {
		return cerr
	}
	if perr == nil {
		diffBase = strings.TrimSpace(string(parent))
	} else {
		boundary, berr := isShallowBoundary(ctx, dir, oldest)
		if berr != nil {
			return berr
		}
		if boundary {
			// Decision: the oldest unpushed commit is the shallow boundary of a clone
			// whose remote branch moved on, so it came from the remote and its parent
			// is only missing because of the depth. Measuring from the empty tree (or
			// scanning it as a root commit) would show every file it holds as added
			// and raise a false alert on old published content. Diff against the
			// boundary commit itself and leave it out of the per-commit scan (GH-6284).
			diffBase = oldest
			logArgs = append(logArgs, oldest) // after --not: excluded (a "^" would flip it back)
		}
	}
	// Decision: a merge in the unpushed range may bring in a branch that is
	// already on a remote, and the net diff from the oldest unpushed commit's
	// parent would then hold that branch's old changes and refuse them as new.
	// With a merge in the range the net diff is skipped; the per-commit pass
	// reads every merge as a combined diff (--cc), which shows only what the
	// merge itself introduced.
	merges, merr := gitOutput(ctx, dir, "rev-list", "--merges", "-n", "1", head, "--not", "--remotes")
	if cerr := ctxError(ctx); cerr != nil {
		return cerr
	}
	if merr != nil {
		return &PushScanError{Reason: "the push base could not be computed: the merge commits not on a remote could not be listed"}
	}
	if strings.TrimSpace(string(merges)) != "" {
		diffBase = ""
	}
	return checkRange(ctx, dir, diffBase, logArgs, head, opts)
}

// isShallowBoundary reports whether sha is a shallow boundary of the repository
// at dir: a commit whose parents were cut off by a shallow fetch, listed in
// git's shallow file. A genuine root commit is not. The error is the context
// error, when the context ended during a git call.
func isShallowBoundary(ctx context.Context, dir, sha string) (bool, error) {
	out, err := gitOutput(ctx, dir, "rev-parse", "--is-shallow-repository")
	if cerr := ctxError(ctx); cerr != nil {
		return false, cerr
	}
	if err != nil || strings.TrimSpace(string(out)) != "true" {
		return false, nil
	}
	out, err = gitOutput(ctx, dir, "rev-parse", "--path-format=absolute", "--git-path", "shallow")
	if cerr := ctxError(ctx); cerr != nil {
		return false, cerr
	}
	// Decision: a git before 2.31 does not fail on --path-format. rev-parse prints
	// an option it does not know back as output and exits 0, so the answer is
	// told apart by its shape: a path that is not absolute means the option was
	// not understood and the boundary check is off on this host.
	shallowPath := strings.TrimSpace(string(out))
	if err != nil || !filepath.IsAbs(shallowPath) {
		warnOldGit(ctx, dir)
		return false, ctxError(ctx)
	}
	data, err := os.ReadFile(shallowPath)
	if err != nil {
		return false, nil
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == sha {
			return true, nil
		}
	}
	return false, nil
}

// minAbsolutePathGit is the first git release with rev-parse --path-format and
// git log --diff-merges.
const minAbsolutePathGit = "2.31"

var (
	warnOldGitMu   sync.Mutex
	warnOldGitDone bool
)

// gitVersionOutput is `git --version`; a var so a test can stand in an old git.
var gitVersionOutput = func(ctx context.Context, dir string) (string, error) {
	out, err := gitOutput(ctx, dir, "--version")
	return string(out), err
}

// warnOldGit logs once per process when the host's git predates --path-format
// and --diff-merges (2.31). The shallow-boundary check needs the first to find
// the shallow file and is silently off without it, so a depth-limited clone is
// refused for its old published content instead of recognised. The read of a
// binary file of a merge commit needs the second, so such a merge is refused.
// The once-guard is spent only by a version that was read: a failed call or an
// ended context leaves it for the next push.
func warnOldGit(ctx context.Context, dir string) {
	warnOldGitMu.Lock()
	defer warnOldGitMu.Unlock()
	if warnOldGitDone {
		return
	}
	out, err := gitVersionOutput(ctx, dir)
	if err != nil || ctx.Err() != nil {
		return
	}
	warnOldGitDone = true
	if v, ok := parseGitVersion(out); ok && versionLess(v, minAbsolutePathGit) {
		slog.Warn("git is older than 2.31: the push secret gate cannot recognise the boundary of a shallow clone and scans its published history as new, and refuses a merge commit with a binary file",
			slog.String("git_version", v), slog.String("minimum", minAbsolutePathGit))
	}
}

// parseGitVersion extracts "2.39.5" from "git version 2.39.5 (Apple Git-154)".
func parseGitVersion(out string) (string, bool) {
	f := strings.Fields(out)
	if len(f) < 3 || f[0] != "git" || f[1] != "version" {
		return "", false
	}
	return f[2], true
}

// versionLess reports whether the dotted version v is below min, comparing the
// numeric parts; a non-numeric part ends the comparison as "not less".
func versionLess(v, min string) bool {
	vp, mp := strings.Split(v, "."), strings.Split(min, ".")
	for i := range mp {
		if i >= len(vp) {
			return true
		}
		a, aerr := strconv.Atoi(vp[i])
		b, _ := strconv.Atoi(mp[i])
		if aerr != nil {
			return false
		}
		if a != b {
			return a < b
		}
	}
	return false
}

// CheckPushRange refuses the commits in base..head when their diff or messages
// hold a registered secret value or a known secret shape. base "" means every
// commit reachable from head. The returned *PushRangeError names the commit and
// the file, never the value. Only added lines count: a secret already in base
// is not this push's doing.
//
// A failure to run git is returned as a plain error (fail closed): the caller
// must not push on it.
func CheckPushRange(ctx context.Context, dir, base, head string) error {
	if base == "" {
		return checkRange(ctx, dir, emptyTree, []string{head}, head, PushOptions{})
	}
	return checkRange(ctx, dir, base, []string{base + ".." + head}, head, PushOptions{})
}

// checkRange scans the net diff diffBase..head, the messages and every commit
// selected by logArgs (git log revision arguments). diffBase "" skips the net
// diff.
//
// Decision: besides the net diff and the messages, every commit is scanned on
// its own. A token committed and removed again by a later commit is gone from
// the net diff but still reaches the remote, which is exactly how the
// 2026-04-07 token was published.
func checkRange(ctx context.Context, dir, diffBase string, logArgs []string, head string, opts PushOptions) error {
	var diff []byte
	if diffBase != "" {
		var err error
		diff, err = gitOutputMax(ctx, dir, int64(netDiffScanFactor*maxCommitScanBytes), "diff", "--no-color", "--text", "--no-textconv", "--no-ext-diff", "--submodule=short", "--ignore-submodules=none", "--src-prefix=a/", "--dst-prefix=b/", diffBase+".."+head)
		if cerr := ctxError(ctx); cerr != nil {
			return cerr
		}
		if errors.Is(err, errScanTooLarge) {
			return &PushScanError{Reason: fmt.Sprintf("the diff of the push is larger than %d bytes, too large to scan", netDiffScanFactor*maxCommitScanBytes)}
		}
		if err != nil {
			return fmt.Errorf("secret gate: git diff: %w", err)
		}
	}
	if err := checkCommitEncodings(ctx, dir, logArgs); err != nil {
		return err
	}
	if err := checkCommitObjects(ctx, dir, logArgs); err != nil {
		return err
	}
	if cerr := ctxError(ctx); cerr != nil {
		return cerr
	}
	msgs, err := gitOutput(ctx, dir, append([]string{"log", "--no-show-signature", "--no-textconv", "--no-ext-diff", "--format=%B"}, logArgs...)...)
	if cerr := ctxError(ctx); cerr != nil {
		return cerr
	}
	if err != nil {
		return fmt.Errorf("secret gate: git log: %w", err)
	}
	netFile, netKind, netHit := scanPatch(diff, opts)
	msgKind, msgHit := firstHit(msgs, false)

	// Per-commit pass: oldest first, so the error names the first offender.
	if err := scanCommits(ctx, dir, logArgs, opts); err != nil {
		// A hit stays a hit; any other failure of a context that ended is the context's.
		if cerr := ctxError(ctx); cerr != nil && !errors.Is(err, ErrPushRefused) {
			return cerr
		}
		return err
	}

	// Hits the per-commit pass cannot see (a merge's conflict resolution).
	if netHit || msgHit {
		// The hit stands even when the context has ended; the commit is then named
		// by the ref, since no further git call may start.
		commit := head
		if ctx.Err() == nil {
			if sha, serr := gitOutput(ctx, dir, "rev-parse", "--short=12", head); serr == nil {
				commit = strings.TrimSpace(string(sha))
			}
		}
		e := newPushRangeError(commit, netFile, netKind)
		if !netHit {
			e.File, e.Kind = CommitMessageFile, msgKind
		}
		return e
	}
	return ctxError(ctx)
}

// checkCommitEncodings refuses a range that holds a commit whose encoding header
// (%e) is set and is not UTF-8. git re-encodes such a message for every reading
// command, so the scan would read other text than the bytes the remote receives;
// the gate does not try to decode it (GH-6343). The records are NUL-terminated
// (-z): no header value holds a NUL, so a value cannot forge another record.
// Oldest commit first (--reverse --topo-order), so the error names the first
// offender whatever the commit dates say.
func checkCommitEncodings(ctx context.Context, dir string, logArgs []string) error {
	out, err := gitOutput(ctx, dir, append([]string{"log", "--no-show-signature", "--reverse", "--topo-order", "-z", "--format=%H%n%e"}, logArgs...)...)
	if cerr := ctxError(ctx); cerr != nil {
		return cerr
	}
	if err != nil {
		return fmt.Errorf("secret gate: git log: %w", err)
	}
	for _, rec := range bytes.Split(out, []byte{0}) {
		sha, enc, _ := bytes.Cut(rec, []byte{'\n'})
		enc = bytes.TrimSuffix(enc, []byte{'\n'})
		if len(enc) == 0 || isUTF8Name(string(enc)) {
			continue
		}
		return &PushScanError{Reason: fmt.Sprintf("commit %s has %s; only UTF-8 commit messages are pushed",
			shortSHA(sha), describeEncoding(string(enc)))}
	}
	return nil
}

// describeEncoding is the refusal text for an encoding header that is not
// UTF-8. The value is printed whole or not at all: only a charset name
// (letters, digits, "-", "_", "." and ":", at most 40 characters) that the
// redaction leaves unchanged; any other value is attacker-chosen and can be
// the secret, so it gets a fixed text (TASK-651).
func describeEncoding(enc string) string {
	const charsetChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_.:"
	if enc == "" || len(enc) > 40 || strings.Trim(enc, charsetChars) != "" || Redact(enc) != enc {
		return "an encoding header that is not UTF-8"
	}
	return "the encoding " + enc
}

// checkCommitObjects reads the raw object of every commit of the range, in one
// cat-file --batch call over the commit list, through the gate's exec helper (no
// replace refs, the gate's config). It refuses a commit whose object has a 0
// byte: git prints a message only up to its first NUL, so the scan would read
// the first part while the push sends the whole object (GH-6353). It scans the
// header of each object (author, committer, encoding and every other header
// line) with the patterns and registered values of the message: the message
// scan (%B) does not read them, and the push sends them (TASK-651). Oldest
// commit first, so the error names the first offender: --topo-order keeps a
// parent before its child across a merge whatever the commit dates say.
//
// Tags are not checked: every push the gate clears sends refs/heads refspecs with
// --no-follow-tags and push.followTags=false, so no annotated tag object leaves
// with it.
func checkCommitObjects(ctx context.Context, dir string, logArgs []string) error {
	list, err := gitOutput(ctx, dir, append([]string{"rev-list", "--reverse", "--topo-order"}, logArgs...)...)
	if cerr := ctxError(ctx); cerr != nil {
		return cerr
	}
	if err != nil {
		return fmt.Errorf("secret gate: git rev-list: %w", err)
	}
	if len(bytes.TrimSpace(list)) == 0 {
		return nil
	}
	args := append(GitScanConfig(), "cat-file", "--batch")
	defer gitCallDone(args)
	cmd := gitCommand(ctx, dir, args...)
	cmd.Stdin = bytes.NewReader(list)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, perr := cmd.StdoutPipe()
	if perr != nil {
		return fmt.Errorf("secret gate: git cat-file: %w", perr)
	}
	if serr := cmd.Start(); serr != nil {
		return fmt.Errorf("secret gate: git cat-file: %w", serr)
	}
	verdict := readBatchObjects(bufio.NewReader(stdout))
	if verdict != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		var hit *PushRangeError
		if errors.As(verdict, &hit) {
			return verdict // a hit stays a hit
		}
		if cerr := ctxError(ctx); cerr != nil {
			return cerr
		}
		return verdict
	}
	if werr := cmd.Wait(); werr != nil {
		if cerr := ctxError(ctx); cerr != nil {
			return cerr
		}
		return fmt.Errorf("secret gate: git cat-file: %w: %s", werr, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// readBatchObjects reads cat-file --batch output ("<sha> <type> <size>\n",
// the object, "\n" per record). It returns a *PushScanError for the first
// commit that holds a 0 byte or a header above maxCommitScanBytes, and a
// *PushRangeError for the first commit with a secret in a header line. An
// object is streamed; only its header is held.
func readBatchObjects(r *bufio.Reader) error {
	chunk := make([]byte, 64<<10)
	for {
		header, err := r.ReadString('\n')
		if err == io.EOF && header == "" {
			return nil
		}
		if err != nil {
			return fmt.Errorf("secret gate: git cat-file: %w", err)
		}
		f := strings.Fields(header)
		if len(f) != 3 {
			return fmt.Errorf("secret gate: git cat-file: unexpected record %q", printableValue(strings.TrimSpace(header)))
		}
		size, err := strconv.ParseInt(f[2], 10, 64)
		if err != nil || size < 0 {
			return fmt.Errorf("secret gate: git cat-file: unexpected size %q", printableValue(f[2]))
		}
		nul := false
		var head []byte // the object up to the blank line that ends its header
		inHead := true
		for size > 0 {
			n, rerr := r.Read(chunk[:min(int64(len(chunk)), size)])
			if bytes.IndexByte(chunk[:n], 0) >= 0 {
				nul = true
			}
			if inHead {
				from := max(0, len(head)-1)
				head = append(head, chunk[:n]...)
				if i := bytes.Index(head[from:], []byte("\n\n")); i >= 0 {
					head, inHead = head[:from+i+1], false
				} else if len(head) > maxCommitScanBytes {
					return &PushScanError{Reason: fmt.Sprintf("commit %s has a header of more than %d bytes, too large to scan", shortSHA([]byte(f[0])), maxCommitScanBytes)}
				}
			}
			size -= int64(n)
			if rerr != nil && size > 0 {
				return fmt.Errorf("secret gate: git cat-file: %w", rerr)
			}
		}
		if nul {
			return &PushScanError{Reason: fmt.Sprintf("commit %s holds a NUL byte; the commit is not pushed", shortSHA([]byte(f[0])))}
		}
		if name, line, kind, hit := scanCommitHeader(head); hit {
			return newPushRangeError(shortSHA([]byte(f[0])), CommitHeaderFile(name, line), kind)
		}
		if _, err := r.Discard(1); err != nil { // the newline after the object
			return fmt.Errorf("secret gate: git cat-file: %w", err)
		}
	}
}

// CommitHeaderFile is PushRangeError.File when the secret is in a header line
// of a commit object: name is the text of the line up to its first space and
// line its number in the header, from 1. Only a name git writes is printed;
// any other name is chosen by whoever wrote the object and can be the secret
// itself, or a part of it, so the line gets the fixed label "header line N"
// (TASK-651).
func CommitHeaderFile(name string, line int) string {
	switch name {
	case "tree", "parent", "author", "committer", "encoding", "gpgsig", "gpgsig-sha256", "mergetag":
		return "the commit header " + name
	}
	return "the commit header line " + strconv.Itoa(line)
}

// scanCommitHeader scans each header line of a raw commit object, a
// multi-line value (gpgsig, mergetag: lines that start with a space) as one,
// and returns the name and line number of the first line with a hit; a
// continuation line counts under the line it continues. The whole line is
// scanned, the name with it: an extra header can carry the value in its name.
func scanCommitHeader(head []byte) (name string, line int, kind string, hit bool) {
	var (
		curName string
		curLine int
		entry   bytes.Buffer
	)
	flush := func() bool {
		defer entry.Reset()
		if curLine == 0 {
			return false
		}
		if k, ok := firstHit(entry.Bytes(), false); ok {
			name, line, kind = curName, curLine, k
			return true
		}
		return false
	}
	for i, l := range bytes.Split(bytes.TrimSuffix(head, []byte{'\n'}), []byte{'\n'}) {
		if curLine > 0 && len(l) > 0 && l[0] == ' ' {
			entry.WriteByte('\n')
			entry.Write(l[1:])
			continue
		}
		if flush() {
			return name, line, kind, true
		}
		n, _, _ := bytes.Cut(l, []byte{' '})
		curName, curLine = string(n), i+1
		entry.Write(l)
	}
	if flush() {
		return name, line, kind, true
	}
	return "", 0, "", false
}

// isUTF8Name reports whether an encoding header names UTF-8: any case, with or
// without the dash.
func isUTF8Name(name string) bool {
	n := strings.ToLower(name)
	return n == "utf-8" || n == "utf8"
}

// printableValue makes an attacker-chosen value safe to print: it is redacted
// first, then control characters become "?" and a long value is cut. The
// order is the point: a cut secret no longer equals the registered value, so a
// redaction after the cut would find nothing (TASK-651).
func printableValue(v string) string {
	const maxLen = 40
	var b strings.Builder
	n := 0
	for _, r := range printableText(v) {
		if n == maxLen {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// printableText is printableValue without the cut, for a file path (PrintablePath
// cuts a very long one). Redacted first, then each control character becomes "?".
func printableText(v string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '?'
		}
		return r
	}, Redact(v))
}

// maxPrintedPath is the most characters of a path a refusal prints.
const maxPrintedPath = 200

// PrintablePath is printableText cut to the last maxPrintedPath characters,
// with "..." in front when it was cut. The cut comes after the redaction, for
// the reason given at printableValue; the scan itself reads the whole path.
func PrintablePath(v string) string {
	r := []rune(printableText(v))
	if len(r) <= maxPrintedPath {
		return string(r)
	}
	return "..." + string(r[len(r)-maxPrintedPath:])
}

// scanCommits scans every selected commit on its own, streaming git's output so
// a huge commit is cut off at maxCommitScanBytes instead of read whole. Oldest
// commit first: --topo-order keeps a parent before its child across a merge
// whatever the commit dates say.
//
// Decision: records are separated by a random marker drawn per call, not by a
// control byte. With --text a binary file's own bytes reach the stream, and a
// file that carries the separator (or a forged marker) must not be able to split
// a record and move its content out of the added lines.
func scanCommits(ctx context.Context, dir string, logArgs []string, opts PushOptions) error {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return fmt.Errorf("secret gate: marker: %w", err)
	}
	mark := "PILOTGATE" + hex.EncodeToString(raw[:])
	start, msgMark, patchMark := []byte(mark+"S\n"), []byte("\n"+mark+"M\n"), []byte("\n"+mark+"P\n")
	format := "--format=" + mark + "S%n%H%n" + mark + "M%n%B%n" + mark + "P"

	args := append(GitScanConfig(), "log", "--no-show-signature", "-p", "--cc", "--text", "--no-textconv", "--no-ext-diff", "--submodule=short", "--ignore-submodules=none", "--src-prefix=a/", "--dst-prefix=b/", "--reverse", "--topo-order", "--no-color", format)
	args = append(args, logArgs...)
	defer gitCallDone(args)
	cmd := gitCommand(ctx, dir, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, perr := cmd.StdoutPipe()
	if perr != nil {
		return fmt.Errorf("secret gate: git log -p: %w", perr)
	}
	if serr := cmd.Start(); serr != nil {
		return fmt.Errorf("secret gate: git log -p: %w", serr)
	}
	done := false
	defer func() {
		if !done {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()

	var (
		pending []byte
		chunk   = make([]byte, 64<<10)
		eof     bool
	)
	for !eof {
		// Fill until pending holds one full record (or the output ends).
		searchFrom := 0
		var rec []byte
		for {
			if i := bytes.Index(pending[searchFrom:], start); i >= 0 {
				i += searchFrom
				rec = append(rec, pending[:i]...)
				pending = append(pending[:0], pending[i+len(start):]...)
				break
			}
			if len(pending) > maxCommitScanBytes+len(start) {
				return &PushScanError{Reason: fmt.Sprintf("a commit has more than %d bytes of diff, too large to scan", maxCommitScanBytes)}
			}
			searchFrom = max(0, len(pending)-len(start)+1)
			n, rerr := stdout.Read(chunk)
			pending = append(pending, chunk[:n]...)
			if rerr == io.EOF {
				eof = true
				rec = append(rec, pending...)
				pending = nil
				break
			}
			if rerr != nil {
				return fmt.Errorf("secret gate: git log -p: %w", rerr)
			}
		}
		if len(rec) == 0 {
			continue
		}
		// rec: <sha> \n mark M \n <message> \n mark P \n <patch>   (the leading
		// "S\n" was consumed with the separator).
		shaB, rest, ok := bytes.Cut(rec, msgMark)
		if !ok {
			continue
		}
		msg, patch, _ := bytes.Cut(rest, patchMark)
		sha := bytes.TrimSpace(shaB)
		if kind, hit := firstHit(msg, false); hit {
			return newPushRangeError(shortSHA(sha), CommitMessageFile, kind)
		}
		if len(patch) > maxCommitScanBytes {
			return &PushScanError{Reason: fmt.Sprintf("commit %s has more than %d bytes of diff, too large to scan", shortSHA(sha), maxCommitScanBytes)}
		}
		if bin := binaryPaths(patch, true); len(bin) > 0 {
			fp, err := firstParentPatch(ctx, dir, string(sha), bin)
			if err != nil {
				return err
			}
			patch = append(append(patch, '\n'), fp...)
		}
		if file, kind, hit := scanPatch(patch, opts); hit {
			return newPushRangeError(shortSHA(sha), file, kind)
		}
	}
	done = true
	if werr := cmd.Wait(); werr != nil {
		return fmt.Errorf("secret gate: git log -p: %w: %s", werr, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// errMergeBinaryUnread is the refusal for a merge commit whose binary file the
// first-parent scan could not read either.
var errMergeBinaryUnread = &PushScanError{Reason: "a binary file of a merge commit could not be read"}

// errMergeBinaryOldGit is errMergeBinaryUnread for a git that does not know
// --diff-merges.
var errMergeBinaryOldGit = &PushScanError{Reason: "a binary file of a merge commit could not be read: git " + minAbsolutePathGit + " or later is needed (git log --diff-merges)"}

// firstParentPatch is the patch of the merge commit sha against its first
// parent for the paths in bin, read with the arguments of the per-commit scan.
// bin is the set of paths the combined diff printed as "Binary files differ",
// in their plain form.
//
// Decision: git does not apply --text to a combined diff. A file of a merge
// commit with a NUL byte, or with the attribute binary or -diff, prints as
// "Binary files differ" under --cc and no added line of it is read. The net
// diff does not cover it when a later commit deletes the file, or when it is
// skipped (no base and a merge in the range). With --diff-merges=first-parent
// git honours --text, so the commit is read again that way for those paths,
// and the blocks are added to the combined patch (GH-6561).
//
// Decision: the read is limited to the paths of bin, each a :(literal)
// pathspec. The first-parent diff of a merge holds the whole change of the
// other parent: for a merge of the published base it is the delta of the
// base, which the push does not add, and a value or the size of that delta
// refused an honest push (GH-6572). --no-walk keeps git from showing another
// commit when the pathspec prunes this one.
//
// It fails closed: a failed read, a path of bin with no block, or one still
// printed as binary, is a refusal.
func firstParentPatch(ctx context.Context, dir, sha string, bin map[string]bool) ([]byte, error) {
	if !isFullCommitID(sha) {
		return nil, errMergeBinaryUnread
	}
	args := []string{"log", "--no-show-signature", "-1", "--no-walk", "-p", "--diff-merges=first-parent", "--text", "--no-textconv", "--no-ext-diff", "--submodule=short", "--ignore-submodules=none", "--src-prefix=a/", "--dst-prefix=b/", "--no-color", "--format=", sha, "--"}
	for _, p := range slices.Sorted(maps.Keys(bin)) {
		args = append(args, ":(literal)"+p)
	}
	out, err := gitOutputMax(ctx, dir, int64(maxCommitScanBytes), args...)
	if cerr := ctxError(ctx); cerr != nil {
		return nil, cerr
	}
	if errors.Is(err, errScanTooLarge) {
		return nil, &PushScanError{Reason: fmt.Sprintf("commit %s has more than %d bytes of diff, too large to scan", shortSHA([]byte(sha)), maxCommitScanBytes)}
	}
	if err != nil {
		if strings.Contains(err.Error(), "--diff-merges") {
			warnOldGit(ctx, dir)
			return nil, errMergeBinaryOldGit
		}
		return nil, errMergeBinaryUnread
	}
	read := filePaths(out)
	for p := range bin {
		if !read[p] {
			return nil, errMergeBinaryUnread
		}
	}
	for p := range binaryPaths(out, false) {
		if bin[p] {
			return nil, errMergeBinaryUnread
		}
	}
	return out, nil
}

// filePaths returns the new path of every "diff --git" block of patch.
func filePaths(patch []byte) map[string]bool {
	paths := map[string]bool{}
	for _, line := range bytes.Split(patch, []byte{'\n'}) {
		if bytes.HasPrefix(line, []byte("diff --git ")) {
			paths[diffGitNewPath(string(line[len("diff --git "):]))] = true
		}
	}
	return paths
}

// binaryPaths returns the paths of the file blocks of patch that hold a
// "Binary files" line before their first hunk. combinedOnly limits it to the
// blocks of a combined diff (diff --cc, diff --combined).
func binaryPaths(patch []byte, combinedOnly bool) map[string]bool {
	paths := map[string]bool{}
	var (
		cur      string
		inHeader bool
	)
	for _, line := range bytes.Split(patch, []byte{'\n'}) {
		switch {
		case bytes.HasPrefix(line, []byte("diff --cc ")):
			cur, inHeader = unquoteGitPath(string(line[len("diff --cc "):])), true
		case bytes.HasPrefix(line, []byte("diff --combined ")):
			cur, inHeader = unquoteGitPath(string(line[len("diff --combined "):])), true
		case bytes.HasPrefix(line, []byte("diff --git ")):
			cur, inHeader = diffGitNewPath(string(line[len("diff --git "):])), !combinedOnly
		case inHeader && bytes.HasPrefix(line, []byte("@@")):
			inHeader = false
		case inHeader && bytes.HasPrefix(line, []byte("Binary files ")):
			paths[cur] = true
		}
	}
	return paths
}

func shortSHA(sha []byte) string {
	s := strings.TrimSpace(string(sha))
	if len(s) > 12 {
		s = s[:12]
	}
	return s
}

// firstHit reports the Kind of the first secret in text. skipPatterns ignores
// shape matches, so only a registered value counts.
func firstHit(text []byte, skipPatterns bool) (string, bool) {
	for _, m := range FindMatches(text) {
		if skipPatterns && m.Kind != KindConfiguredValue {
			continue
		}
		return m.Kind, true
	}
	return "", false
}

// scanPatch scans the added lines of a unified diff, one file at a time (so a
// value spanning several added lines still matches), and returns the first file
// with a hit. The path of each file the diff adds, changes or renames is scanned
// first, with the same patterns and values as its content (GH-6334). File
// headers (diff --git … +++ b/<path>) are read only in the header block, before
// the first hunk: an added line that starts with "++ " shows up in a hunk as
// "+++ …" and is scanned, not taken for a file name. A path git prints quoted
// (it holds a '"', a '\' or a control byte) is scanned and kept in its plain
// form, the bytes the push sends (TASK-651).
func scanPatch(patch []byte, opts PushOptions) (file, kind string, hit bool) {
	var (
		cur      string
		inHeader bool
		added    bytes.Buffer
	)
	flush := func() bool {
		defer added.Reset()
		skipShapes := opts.shapesAllowed(cur)
		var k string
		ok := false
		if cur != "" && cur != "/dev/null" { // a deleted file has no path to publish
			k, ok = firstHit([]byte(cur), skipShapes)
		}
		if !ok && added.Len() > 0 {
			k, ok = firstHit(added.Bytes(), skipShapes)
		}
		if ok {
			file, kind = cur, k
		}
		return ok
	}
	for _, line := range bytes.Split(patch, []byte{'\n'}) {
		switch {
		case bytes.HasPrefix(line, []byte("diff --git ")):
			if flush() {
				return file, kind, true
			}
			cur, inHeader = diffGitNewPath(string(line[len("diff --git "):])), true
		case bytes.HasPrefix(line, []byte("diff --cc ")):
			if flush() {
				return file, kind, true
			}
			cur, inHeader = unquoteGitPath(string(line[len("diff --cc "):])), true
		case inHeader && bytes.HasPrefix(line, []byte("@@")):
			inHeader = false
		case inHeader:
			switch {
			case bytes.HasPrefix(line, []byte("+++ ")):
				cur = strings.TrimPrefix(unquoteGitPath(strings.TrimSuffix(string(line[4:]), "\t")), "b/")
			case bytes.HasPrefix(line, []byte("rename to ")):
				cur = unquoteGitPath(string(line[len("rename to "):]))
			case bytes.HasPrefix(line, []byte("copy to ")):
				cur = unquoteGitPath(string(line[len("copy to "):]))
			}
		case len(line) > 0 && line[0] == '+':
			added.Write(line[1:])
			added.WriteByte('\n')
		}
	}
	if flush() {
		return file, kind, true
	}
	return "", "", false
}

// diffGitNewPath is the new path of a "diff --git" line, given the text after
// "diff --git ": the second of its two paths, unquoted, without "b/". "+++" or
// "rename to" below replace it when the diff has them. A quoted path starts at
// the last '"' that no backslash escapes; a plain one is the part after the
// last " b/" (a path may hold " b/" itself).
func diffGitNewPath(rest string) string {
	if strings.HasSuffix(rest, `"`) {
		for i := len(rest) - 2; i >= 0; i-- {
			if rest[i] != '"' {
				continue
			}
			n := 0
			for n < i && rest[i-1-n] == '\\' {
				n++
			}
			if n%2 == 0 {
				return strings.TrimPrefix(unquoteGitPath(rest[i:]), "b/")
			}
		}
	}
	if i := strings.LastIndex(rest, " b/"); i >= 0 {
		return rest[i+len(" b/"):]
	}
	return rest
}

// unquoteGitPath returns the plain bytes of a path git prints in quotes: a
// path that holds a '"', a '\' or a control byte is written in double quotes
// with C escapes (\", \\, \a, \b, \f, \n, \r, \t, \v and octal \NNN). Any other
// text, and a quoted text with a broken escape, is returned as it is.
func unquoteGitPath(s string) string {
	if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
		return s
	}
	in := s[1 : len(s)-1]
	var b strings.Builder
	for i := 0; i < len(in); i++ {
		c := in[i]
		if c != '\\' {
			b.WriteByte(c)
			continue
		}
		if i++; i == len(in) {
			return s
		}
		switch c = in[i]; c {
		case '"', '\\':
			b.WriteByte(c)
		case 'a':
			b.WriteByte('\a')
		case 'b':
			b.WriteByte('\b')
		case 'f':
			b.WriteByte('\f')
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case 'v':
			b.WriteByte('\v')
		default:
			if i+3 > len(in) || in[i] < '0' || in[i] > '3' || !isOctalDigit(in[i+1]) || !isOctalDigit(in[i+2]) {
				return s
			}
			b.WriteByte((in[i]-'0')<<6 | (in[i+1]-'0')<<3 | (in[i+2] - '0'))
			i += 2
		}
	}
	return b.String()
}

func isOctalDigit(c byte) bool { return c >= '0' && c <= '7' }

// gitCallDone is called after every git call of the gate with its arguments. A
// test seam: it lets a test end the context between two calls.
var gitCallDone = func(args []string) {}

// gitCommandSeen is called with the full argument list of every git command the
// gate starts. A test seam: it lets a test record what each command carries.
var gitCommandSeen = func(args []string) {}

// gitEnvKey is the context key of WithGitEnv.
type gitEnvKey struct{}

// WithGitEnv returns ctx with env as the environment of every git command the
// gate starts under it, in place of os.Environ(). The hand-over push of an
// agent workspace (TASK-651) passes the daemon environment without the
// variables that name another repository.
func WithGitEnv(ctx context.Context, env []string) context.Context {
	return context.WithValue(ctx, gitEnvKey{}, slices.Clone(env))
}

// GitEnv is the environment WithGitEnv put into ctx; ok is false when none.
func GitEnv(ctx context.Context) (env []string, ok bool) {
	env, ok = ctx.Value(gitEnvKey{}).([]string)
	return slices.Clone(env), ok
}

// gitCommand is the one way the gate starts git. Decision: it runs with
// GIT_NO_REPLACE_OBJECTS=1. A replace ref or a graft made by the session maps a
// commit to another one for every reading command, so the scan would see the
// replacement while git push sends the real objects (GH-6318). The
// environment is os.Environ(), or the one of WithGitEnv.
func gitCommand(ctx context.Context, dir string, args ...string) *exec.Cmd {
	gitCommandSeen(args)
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	env, ok := GitEnv(ctx)
	if !ok {
		env = os.Environ()
	}
	cmd.Env = append(env, "GIT_NO_REPLACE_OBJECTS=1")
	return cmd
}

// GitScanConfig is the -c arguments of every git call of the gate, exported for
// the daemon's other git commands in the same repository (the co-author strip
// before a push). Decision:
// the repository is writable by the session, so the gate states what it needs
// instead of reading the repository's config: log.showRoot=true, or a root
// commit shows no patch when the config says false (GH-6334). The rest closes
// the ways the session's config makes a gate command run a program or read
// re-encoded text: hooks off, no signature display and no gpg program, and
// UTF-8 output whatever i18n.logOutputEncoding says (GH-6343).
func GitScanConfig() []string {
	return append([]string{
		"-c", "core.quotepath=false",
		"-c", "log.showRoot=true",
		"-c", "log.showSignature=false",
		"-c", "i18n.logOutputEncoding=UTF-8",
		"-c", "gpg.program=false",
	}, HooksOffArgs()...)
}

// NoHooksPath is the core.hooksPath of every git command the daemon runs in a
// repository the session can write. Decision: a path below /dev/null, which
// cannot exist, so git finds no hook there and no process can create one. A real
// empty directory in the daemon's temp directory was writable by the session,
// which runs as the same Unix user and reads the path from the argv of git: a
// pre-push script written into it ran inside the daemon's push (GH-6353).
const NoHooksPath = "/dev/null/pilot-empty-hooks"

// HooksOffArgs is the git -c arguments that turn every hook off, and the
// fsmonitor program with them. Decision: core.fsmonitor names a program that
// git runs when it reads the index (a fetch does), the same as a hook: from
// the config of a repository the session can write, it would run with the
// token of a remote command in its environment (TASK-651).
func HooksOffArgs() []string {
	return []string{"-c", "core.hooksPath=" + NoHooksPath, "-c", "core.fsmonitor=false"}
}

func gitOutput(ctx context.Context, dir string, args ...string) ([]byte, error) {
	defer gitCallDone(args)
	cmd := gitCommand(ctx, dir, append(GitScanConfig(), args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// errScanTooLarge is returned by gitOutputMax when git prints more than max bytes.
var errScanTooLarge = errors.New("git output too large to scan")

// gitOutputMax is gitOutput that stops reading, and kills git, past max bytes.
func gitOutputMax(ctx context.Context, dir string, max int64, args ...string) ([]byte, error) {
	defer gitCallDone(args)
	cmd := gitCommand(ctx, dir, append(GitScanConfig(), args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	out, rerr := io.ReadAll(io.LimitReader(stdout, max+1))
	if rerr == nil && int64(len(out)) > max {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, errScanTooLarge
	}
	if werr := cmd.Wait(); werr != nil {
		return nil, fmt.Errorf("%w: %s", werr, strings.TrimSpace(stderr.String()))
	}
	if rerr != nil {
		return nil, rerr
	}
	return out, nil
}
