package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/qf-studio/pilot/internal/config"
	"github.com/qf-studio/pilot/internal/executor"
	"github.com/qf-studio/pilot/internal/memory"
)

func newNavigatorCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "navigator",
		Short: "Manage the project's Navigator knowledge base",
	}
	cmd.AddCommand(newNavigatorBootstrapCmd())
	return cmd
}

func newNavigatorBootstrapCmd() *cobra.Command {
	var projectPath string

	cmd := &cobra.Command{
		Use:   "bootstrap",
		Short: "Fill the Navigator scaffold's context sections with one agent session",
		Long: `Run the one-time bootstrap session on a project: Claude reads the repository
and writes the Key Components, Key Files and Project Structure sections of
.agent/DEVELOPMENT-README.md, an architecture note, pattern memories and the
knowledge graph. Writes are restricted to the .agent/ directory; no tracked
file is touched and no PR is opened. Each run is recorded as an execution with
its own task id bootstrap-<date>-<8 hex>; a bootstrap run does not count
toward the daily ticket cap.

With claude_code.run_as_user set the session runs as the agent user in an
agent workspace of the project, and its .agent results are copied back into
the project. The summary lists only files whose content changed in the
project; the command ends with exit code 1 when the session ran and no file
changed.

The same session runs automatically before the first task when
executor.navigator.bootstrap is "auto".`,
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := filepath.Abs(projectPath)
			if err != nil {
				return fmt.Errorf("invalid project path: %w", err)
			}
			if info, err := os.Stat(path); err != nil || !info.IsDir() {
				return fmt.Errorf("project path %s is not a directory", path)
			}

			configPath := cfgFile
			if configPath == "" {
				configPath = config.DefaultConfigPath()
			}
			cfg, err := loadConfigRegisteringSecrets(configPath) // GH-6266
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}
			runner, err := executor.NewRunnerWithConfig(cfg.Executor)
			if err != nil {
				return fmt.Errorf("failed to create executor runner: %w", err)
			}
			// GH-6050: a fail-closed bootstrap in api_key mode must alert.
			defer installCLIAlertProcessor(runner, cfg)()
			if store, err := memory.NewStore(cfg.Memory.Path); err != nil {
				fmt.Fprintf(os.Stderr, "warning: execution will not be recorded: %v\n", err)
			} else {
				defer func() { _ = store.Close() }()
				runner.SetLogStore(store)
			}

			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			return runNavigatorBootstrap(ctx, runner, path, os.Stdout)
		},
	}

	cmd.Flags().StringVar(&projectPath, "project", ".", "Project path to bootstrap")
	return cmd
}

// errNavigatorBootstrapNoChange ends a bootstrap whose session ran and changed
// no file of the project with exit code 1 (GH-7096).
var errNavigatorBootstrapNoChange = errors.New("navigator bootstrap: the session ran and no file changed")

// runNavigatorBootstrap runs the bootstrap of path and writes its summary to w.
func runNavigatorBootstrap(ctx context.Context, runner *executor.Runner, path string, w io.Writer) error {
	_, _ = fmt.Fprintf(w, "Bootstrapping Navigator for %s (up to 10 minutes)...\n", path)
	res, err := runner.ExecuteNavigatorBootstrap(ctx, path)
	if res != nil {
		printNavigatorBootstrapSummary(w, res)
	}
	if err == nil && res != nil && len(res.FilesWritten) == 0 {
		return errNavigatorBootstrapNoChange
	}
	return err
}

func printNavigatorBootstrapSummary(w io.Writer, res *executor.NavigatorBootstrapResult) {
	p := func(format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }
	p("\n")
	p("Task:      %s\n", res.TaskID)
	p("Model:     %s\n", res.Model)
	p("Duration:  %s\n", res.Duration.Round(100*1e6))
	p("Tokens:    %s in / %s out\n", formatTokens(res.TokensInput), formatTokens(res.TokensOutput))
	p("Cost:      $%.4f (estimated)", res.CostUSD)
	if res.ReportedCostUSD != nil {
		p(", $%.4f (reported)", *res.ReportedCostUSD)
	}
	p("\nKey:       %s\n", res.KeySource)
	// GH-7096: only files whose content changed in the project are listed.
	if len(res.FilesWritten) == 0 {
		p("No file changed\n")
	} else {
		p("Files written (%d):\n", len(res.FilesWritten))
		for _, f := range res.FilesWritten {
			p("  %s\n", f)
		}
	}
	if res.NoEffectWrites > 0 {
		p("%d write calls had no effect\n", res.NoEffectWrites)
	}
	if res.Partial {
		p("Session stopped on its turn or time limit; the output may be partial.\n")
	}
	if res.PlaceholdersRemain {
		p("Placeholder text remains in the README context sections; rerun to finish.\n")
	}
}
