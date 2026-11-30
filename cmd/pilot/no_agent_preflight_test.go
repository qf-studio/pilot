package main

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qf-studio/pilot/internal/executor"
	"github.com/spf13/cobra"
)

// runAsUserConfigFile writes a config file with run_as_user set to a user
// that does not exist, so the real preflight fails, and extra appended to the
// claude_code block.
func runAsUserConfigFile(t *testing.T, extra string) string {
	t.Helper()
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	body := "version: \"1.0\"\ngateway:\n  host: \"127.0.0.1\"\n  port: 9345\n" +
		"executor:\n  claude_code:\n    run_as_user: pilot-no-such-user-6794\n    run_as_group: pilot\n" + extra
	if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return cfgPath
}

// runRootCmd runs a root command with the real root pre-run, the commands
// cmds and the arguments args against the config file cfgPath, and returns
// the log.
func runRootCmd(t *testing.T, cfgPath string, cmds []*cobra.Command, args ...string) string {
	t.Helper()
	var buf bytes.Buffer
	prevLog := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	prevCfgFile := cfgFile
	t.Cleanup(func() {
		slog.SetDefault(prevLog)
		cfgFile = prevCfgFile
		executor.SetReadGuardConfig(nil)
		executor.PreflightRunAsUser(nil, "", true, 0)
	})
	executor.PreflightRunAsUser(nil, "", true, 0)

	root := &cobra.Command{Use: "pilot", SilenceErrors: true, SilenceUsage: true}
	root.PersistentPreRun = rootPersistentPreRun
	root.PersistentFlags().StringVar(&cfgFile, "config", "", "config file")
	root.AddCommand(cmds...)
	root.SetArgs(append(args, "--config", cfgPath))
	if err := root.Execute(); err != nil {
		t.Fatalf("execute %v: %v", args, err)
	}
	return buf.String()
}

// GH-6794: pilot version starts no agent, so it logs no failed run_as_user
// check.
// mutation pin: take the name version out of startsNoAgent -> this test
// fails.
func TestVersionLogsNoRunAsUserError(t *testing.T) {
	cfgPath := runAsUserConfigFile(t, "")
	out := runRootCmd(t, cfgPath, []*cobra.Command{newVersionCmd()}, "version")
	if n := strings.Count(out, "run_as_user preflight failed"); n != 0 {
		t.Errorf("pilot version logged the failed check %d time(s), want none:\n%s", n, out)
	}
}

// GH-6794: a subcommand of the completion command starts no agent either.
func TestCompletionLogsNoRunAsUserError(t *testing.T) {
	cfgPath := runAsUserConfigFile(t, "")
	completion := &cobra.Command{Use: "completion"}
	completion.AddCommand(&cobra.Command{Use: "bash", Run: func(*cobra.Command, []string) {}})
	out := runRootCmd(t, cfgPath, []*cobra.Command{completion}, "completion", "bash")
	if n := strings.Count(out, "run_as_user preflight failed"); n != 0 {
		t.Errorf("pilot completion bash logged the failed check %d time(s), want none:\n%s", n, out)
	}
}

// GH-6794: every other command keeps the run_as_user preflight.
// mutation pin: make startsNoAgent return true for every command -> this
// test fails.
func TestOtherCommandStillRunsPreflight(t *testing.T) {
	_, calls := capturePreflightArgs(t)
	cfgPath := runAsUserConfigFile(t, "")
	runRootCmd(t, cfgPath, []*cobra.Command{{Use: "other", Run: func(*cobra.Command, []string) {}}}, "other")
	if *calls != 1 {
		t.Errorf("the preflight ran %d time(s) for a plain command, want 1", *calls)
	}
}

// GH-6794: pilot version skips only the preflight: the read guard config of
// the file is still in effect.
func TestReadGuardConfigStillSetForVersion(t *testing.T) {
	cfgPath := runAsUserConfigFile(t, "    read_guard: false\n")
	executor.SetReadGuardConfig(nil)
	runRootCmd(t, cfgPath, []*cobra.Command{newVersionCmd()}, "version")
	got := executor.ReadGuardConfig()
	if got == nil || got.ConfigPath != cfgPath || got.ReadGuardEnabled() || got.RunAsUser != "pilot-no-such-user-6794" {
		t.Errorf("ReadGuardConfig() = %+v after pilot version, want ConfigPath %q, guard off and the run_as_user of the file", got, cfgPath)
	}
}
