package executor

import (
	"context"
	"os"
	"os/exec"
)

// GH-6903: the direct mode of the pen test harness (tests/pentest) runs fixed
// probe commands as the agent user, with no model. The two helpers below are
// the smallest part of the executor it needs: the agent workspace of a task
// run and the launch of a model process. Neither is a second launcher; both
// call the code a task run with run_as_user calls.

// modelProcessEnv is the environment a model process starts from before the
// backend adds its own names: the scrubbed daemon environment
// (modelSubprocessEnvFor) and PILOT_EXECUTOR=1 (GH-2328).
func modelProcessEnv(ctx context.Context) []string {
	return append(modelSubprocessEnvFor(ctx, os.Environ()), "PILOT_EXECUTOR=1")
}

// CreateAgentWorkspace creates a fresh agent workspace of the repository at
// repoPath for taskID on branch, based on baseBranch, exactly as a task run
// with run_as_user does (createAgentWorkspace). It returns the path and the
// cleanup of the workspace. With run_as_user not set, or its preflight
// failed, it returns an error.
func CreateAgentWorkspace(ctx context.Context, repoPath, baseBranch, taskID, branch string) (string, func(), error) {
	m := NewWorktreeManager(repoPath)
	m.SetBaseBranch(baseBranch)
	return m.createAgentWorkspace(ctx, taskID, branch, baseBranch)
}

// AgentModelCommand builds name args in dir the way the Claude Code backend
// builds a model process: agentCommand (with run_as_user set: sudo as the
// agent user, its own session, the kill through sudo) and the environment
// filter of a model process (modelProcessEnv, setAgentEnv). The caller may set
// Stdin, Stdout and Stderr before Start.
func AgentModelCommand(ctx context.Context, dir, name string, args ...string) (*exec.Cmd, error) {
	cmd, err := agentCommand(ctx, name, args...)
	if err != nil {
		return nil, err
	}
	cmd.Dir = dir
	setAgentEnv(cmd, modelProcessEnv(ctx))
	return cmd, nil
}
