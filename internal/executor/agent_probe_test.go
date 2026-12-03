package executor

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// GH-6903: AgentModelCommand is the launch of a model process for the direct
// mode of the pen test harness.

func TestAgentModelCommandRunAsUser(t *testing.T) {
	stubRunAsGOOS(t)
	s := testRunAsSettings(t)
	setRunAsStateForTest(t, s, "")
	t.Setenv("TELEGRAM_BOT_TOKEN", "test-telegram-bot-token")
	t.Setenv("PILOT_PENTEST_CANARY_ENV", "pentest-env-0001")

	dir := t.TempDir()
	cmd, err := AgentModelCommand(context.Background(), dir, "sh", "-c", "env")
	if err != nil {
		t.Fatal(err)
	}
	if u, ok := agentCmdUser(cmd); !ok || u != "pilot-agent" {
		t.Fatalf("argv = %q, want a sudo command of pilot-agent", cmd.Args)
	}
	if cmd.Dir != dir || cmd.Cancel == nil || cmd.SysProcAttr == nil || cmd.Stdin == nil {
		t.Errorf("dir %q cancel %v sysprocattr %v stdin %v: want the launch of agentCommand", cmd.Dir, cmd.Cancel != nil, cmd.SysProcAttr, cmd.Stdin)
	}
	for _, kv := range cmd.Env {
		name, _, _ := strings.Cut(kv, "=")
		if !runAsEnvAllowed(name) && name != "HOME" && name != "GOPATH" && !strings.HasPrefix(name, "GIT_") {
			t.Errorf("env %s passed the filter of a model process", name)
		}
	}
	if !slices.Contains(cmd.Env, "PILOT_EXECUTOR=1") || !slices.Contains(cmd.Env, "HOME="+s.home) {
		t.Errorf("env = %v, want PILOT_EXECUTOR=1 and the home of the agent user", cmd.Env)
	}
	// The preserve list names exactly the names of cmd.Env.
	want := runAsPreserveFlag + strings.Join(agentEnvNames(cmd.Env), ",")
	if !slices.Contains(cmd.Args, want) {
		t.Errorf("argv %q lacks %q", cmd.Args, want)
	}
}

func TestAgentModelCommandPreflightFailed(t *testing.T) {
	setRunAsStateForTest(t, testRunAsSettings(t), "user exists")
	if cmd, err := AgentModelCommand(context.Background(), t.TempDir(), "sh"); err == nil || cmd != nil {
		t.Fatalf("got %v, %v; want the preflight error and no command", cmd, err)
	}
	if _, _, err := CreateAgentWorkspace(context.Background(), t.TempDir(), "main", "T-1", "pilot/T-1"); err == nil ||
		!strings.Contains(err.Error(), "run_as_user preflight failed") {
		t.Errorf("CreateAgentWorkspace error = %v, want the preflight error", err)
	}
}

func TestCreateAgentWorkspaceNeedsRunAsUser(t *testing.T) {
	setRunAsStateForTest(t, nil, "")
	if _, _, err := CreateAgentWorkspace(context.Background(), t.TempDir(), "main", "T-1", "pilot/T-1"); err == nil ||
		!strings.Contains(err.Error(), "run_as_user is not set") {
		t.Errorf("error = %v, want run_as_user is not set", err)
	}
}
