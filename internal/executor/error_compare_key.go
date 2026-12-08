package executor

import (
	"os"
	"path/filepath"
	"strings"
)

// Marks errorCompareKey puts in place of the parts of an error text that
// change from run to run (GH-6961).
const (
	compareKeyPathMark  = "<path>"
	compareKeyHexMark   = "<hex>"
	compareKeyDigitMark = "<n>"
)

// compareKeyMinHexRun is the shortest run of hexadecimal characters
// errorCompareKey reads as an ID (a short commit ID has 7).
const compareKeyMinHexRun = 7

// errorCompareKey returns the compare key of an error text: two runs that
// fail on one rule seldom leave the same text, because commit IDs, a
// workspace path and a time differ (GH-6961). The key keeps the words and
// replaces
//   - a path below the temporary directory or below a workspace directory
//     with compareKeyPathMark,
//   - each run of compareKeyMinHexRun or more hexadecimal characters with
//     compareKeyHexMark,
//   - each run of digits with compareKeyDigitMark.
func errorCompareKey(errText string) string {
	var b strings.Builder
	for i := 0; i < len(errText); {
		c := errText[i]
		switch {
		case c == '/' && (i == 0 || !isPathByte(errText[i-1])):
			end := i
			for end < len(errText) && isPathByte(errText[end]) {
				end++
			}
			if isRunScopedPath(errText[i:end]) {
				b.WriteString(compareKeyPathMark)
				i = end
				continue
			}
			b.WriteByte(c)
			i++
		case isHexByte(c):
			end := i
			for end < len(errText) && isHexByte(errText[end]) {
				end++
			}
			switch {
			case end-i >= compareKeyMinHexRun:
				b.WriteString(compareKeyHexMark)
				i = end
			case isDigitByte(c):
				for i < len(errText) && isDigitByte(errText[i]) {
					i++
				}
				b.WriteString(compareKeyDigitMark)
			default:
				b.WriteByte(c)
				i++
			}
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String()
}

// isRunScopedPath reports whether the absolute path p belongs to one run: it
// lies below the temporary directory, or one of its parts is a workspace
// directory (an agent workspace, a git worktree, or the root of the
// workspaces).
func isRunScopedPath(p string) bool {
	for _, tmp := range []string{filepath.Clean(os.TempDir()), "/tmp", "/private/tmp"} {
		if strings.HasPrefix(p, tmp+"/") {
			return true
		}
	}
	for _, part := range strings.Split(p, "/") {
		if part == "workspaces" || strings.HasPrefix(part, agentWorkspacePrefix) || strings.HasPrefix(part, "pilot-worktree-") {
			return true
		}
	}
	return false
}

// isPathByte reports whether c may be part of a path in an error text: a
// blank, a quote, a colon, a comma or a parenthesis ends it.
func isPathByte(c byte) bool {
	return c > ' ' && !strings.ContainsRune(`'"():,`, rune(c))
}

func isDigitByte(c byte) bool { return c >= '0' && c <= '9' }

func isHexByte(c byte) bool {
	return isDigitByte(c) || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}
