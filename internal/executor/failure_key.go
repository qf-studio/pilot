package executor

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// GH-6961: two runs that fail on the same rule rarely carry the same error
// text: commit IDs, a workspace path and a time differ. failureCompareKey
// folds those parts into fixed marks so the identical-infra-failure stop
// (priorClaimsHadIdenticalInfraStreak) can see that two texts name one rule.

const (
	failureKeyPathMark  = "<path>"
	failureKeyHexMark   = "<hex>"
	failureKeyDigitMark = "<n>"
)

var (
	// failureKeyPathRe matches an absolute path: a slash at the start of the
	// text or after a character that cannot be part of a path, up to the
	// next blank, colon, quote, comma or closing parenthesis.
	failureKeyPathRe  = regexp.MustCompile(`(?:^|[\s'"(=])/[^\s:'"),]+`)
	failureKeyHexRe   = regexp.MustCompile(`[0-9a-fA-F]{7,}`)
	failureKeyDigitRe = regexp.MustCompile(`[0-9]+`)
)

// failureKeyTempDirs are the temporary directories a path below which
// failureCompareKey folds; os.TempDir() is added at the call.
var failureKeyTempDirs = []string{"/tmp", "/private/tmp", "/var/folders"}

// failureKeyWorkspacePrefixes start the name of a directory of one run: an
// agent workspace (agent_workspace.go) or a git worktree (worktree.go).
var failureKeyWorkspacePrefixes = []string{agentWorkspacePrefix, "pilot-worktree-"}

// failureCompareKey returns the compare key of an error text: a path below
// the temporary directory or below a workspace directory becomes
// failureKeyPathMark, then each run of 7 or more hexadecimal characters
// becomes failureKeyHexMark and each run of digits failureKeyDigitMark.
func failureCompareKey(errText string) string {
	key := failureKeyPathRe.ReplaceAllStringFunc(errText, func(m string) string {
		i := strings.IndexByte(m, '/')
		if isVolatileFailurePath(m[i:]) {
			return m[:i] + failureKeyPathMark
		}
		return m
	})
	key = failureKeyHexRe.ReplaceAllString(key, failureKeyHexMark)
	return failureKeyDigitRe.ReplaceAllString(key, failureKeyDigitMark)
}

// isVolatileFailurePath reports whether the absolute path p lies below a
// temporary directory or below a directory of one run.
func isVolatileFailurePath(p string) bool {
	for _, dir := range append([]string{filepath.Clean(os.TempDir())}, failureKeyTempDirs...) {
		if strings.HasPrefix(p, dir+"/") {
			return true
		}
	}
	for _, seg := range strings.Split(p, "/") {
		for _, prefix := range failureKeyWorkspacePrefixes {
			if strings.HasPrefix(seg, prefix) {
				return true
			}
		}
	}
	return false
}
