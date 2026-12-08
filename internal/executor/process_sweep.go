package executor

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// TASK-656 (run process clean-up): with run_as_user the only kill of a run is
// the kill of the process group of its sudo process (killAgentProcessGroup).
// A process the agent starts in a session of its own (setsid) is not in that
// group and outlives the run with parent 1. The daemon user cannot signal a
// process of the agent user, so the sweep runs as the agent user through sudo
// and stops each process whose working directory is the workspace of the run
// or a directory below it. The full path of a workspace is unique for the run
// (createAgentWorkspace), so a process of another run is never matched.

// agentRunSweepTimeout bounds one sweep: the scan, the 2 second wait between
// TERM and KILL, and the start of sudo.
const agentRunSweepTimeout = 15 * time.Second

// agentRunSweepScript is the sh script of the sweep. Its first argument is the
// workspace path; the path never enters the script text. It skips process 1,
// the shell itself and its parent (sudo), reads the cwd link of each other
// process (one it cannot read is skipped), cuts a trailing " (deleted)" (the
// workspace may be gone already) and matches the path itself or a path below
// it: "$ws"/ keeps a sibling such as ws-10 of ws-1 out. Each match gets TERM;
// 2 seconds later each match that still has its cwd in the workspace gets
// KILL. It prints the count of the processes that took the TERM.
const agentRunSweepScript = `ws=$1
[ -n "$ws" ] || exit 2
in_ws() {
  cwd=$(readlink "/proc/$1/cwd" 2>/dev/null) || return 1
  cwd=${cwd% (deleted)}
  case $cwd in
  "$ws"|"$ws"/*) return 0 ;;
  esac
  return 1
}
pids=
for d in /proc/[0-9]*; do
  pid=${d#/proc/}
  case $pid in *[!0-9]*) continue ;; esac
  if [ "$pid" = 1 ] || [ "$pid" = "$$" ] || [ "$pid" = "$PPID" ]; then
    continue
  fi
  in_ws "$pid" && pids="$pids $pid"
done
n=0
for pid in $pids; do
  kill -s TERM "$pid" 2>/dev/null && n=$((n+1))
done
if [ "$n" -gt 0 ]; then
  sleep 2
  for pid in $pids; do
    in_ws "$pid" && kill -s KILL "$pid" 2>/dev/null
  done
fi
echo "$n"
`

// sweepAgentRunProcessesFunc is sweepAgentRunProcesses; tests replace it to
// see the calls of finishAgentWorkspace.
var sweepAgentRunProcessesFunc = sweepAgentRunProcesses

// sweepAgentRunProcesses stops, as the agent user of s, each process whose
// working directory is wsPath or below it, and returns how many it stopped.
// With s nil, wsPath empty or not absolute, or off Linux it builds no command
// and returns 0, nil.
//
// Decision: the shell runs in "/", so neither it nor a readlink it starts has
// its cwd in the workspace.
func sweepAgentRunProcesses(s *runAsSettings, wsPath string) (stopped int, err error) {
	if s == nil || wsPath == "" || !filepath.IsAbs(wsPath) || runAsGOOS != "linux" {
		return 0, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), agentRunSweepTimeout)
	defer cancel()
	cmd, err := agentCommandAs(ctx, s, "sh", "-c", agentRunSweepScript, "sh", filepath.Clean(wsPath))
	if err != nil {
		return 0, err
	}
	cmd.Dir = "/"
	setAgentToolEnv(cmd, gitAgentBaseEnv())
	out, err := cmd.Output()
	if err != nil {
		return 0, fmt.Errorf("process sweep of %s as %s: %w", wsPath, s.user, err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return 0, fmt.Errorf("process sweep of %s: unexpected output %q", wsPath, strings.TrimSpace(string(out)))
	}
	return n, nil
}
