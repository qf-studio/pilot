// Secondary CLI command constructors extracted from main.go (GH-1215)
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/spf13/cobra"

	"github.com/qf-studio/pilot/internal/adapters/github"
	"github.com/qf-studio/pilot/internal/adapters/slack"
	"github.com/qf-studio/pilot/internal/adapters/telegram"
	"github.com/qf-studio/pilot/internal/alerts"
	"github.com/qf-studio/pilot/internal/autopilot"
	"github.com/qf-studio/pilot/internal/banner"
	"github.com/qf-studio/pilot/internal/briefs"
	"github.com/qf-studio/pilot/internal/budget"
	"github.com/qf-studio/pilot/internal/config"
	"github.com/qf-studio/pilot/internal/dashboard"
	"github.com/qf-studio/pilot/internal/executor"
	"github.com/qf-studio/pilot/internal/gateway"
	"github.com/qf-studio/pilot/internal/logging"
	"github.com/qf-studio/pilot/internal/memory"
	"github.com/qf-studio/pilot/internal/pilot"
	"github.com/qf-studio/pilot/internal/replay"
	"github.com/qf-studio/pilot/internal/retryladder"
	"github.com/qf-studio/pilot/internal/singleton"
	"github.com/qf-studio/pilot/internal/upgrade"
	githubSDK "github.com/qf-studio/studio-sdk/sdk/integrations/github"
)

// stopDaemonTimeout bounds how long `pilot stop`/`pilot restart` wait for
// the running daemon to release its single-instance lock (GH-4311) after
// SIGTERM before giving up.
const stopDaemonTimeout = 30 * time.Second

func newStopCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "stop",
		Short: "Stop the running Pilot daemon",
		RunE: func(cmd *cobra.Command, args []string) error {
			configPath := cfgFile
			if configPath == "" {
				configPath = config.DefaultConfigPath()
			}
			cfg, err := config.Load(configPath)
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}
			return stopDaemon(cfg, stopDaemonTimeout)
		},
	}
}

// stopDaemonLockDir mirrors main.go's daemonLockDir fallback so `pilot
// stop`/`pilot restart` (a separate process from the daemon) resolve the
// same lock file the daemon acquired in acquireDaemonLock.
func stopDaemonLockDir(cfg *config.Config) string {
	if cfg.Memory != nil && cfg.Memory.Path != "" {
		return cfg.Memory.Path
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".pilot", "data")
}

// stopDaemon reads the pid recorded in the GH-4311 single-instance lock
// file, SIGTERMs it, and polls (bounded by timeout) until the lock is
// released — confirmed by successfully re-acquiring and immediately
// releasing it, rather than just assuming SIGTERM landed.
func stopDaemon(cfg *config.Config, timeout time.Duration) error {
	dir := stopDaemonLockDir(cfg)

	pid, err := singleton.ReadPID(dir)
	if err != nil {
		return fmt.Errorf("failed to read pilot daemon lock: %w", err)
	}
	if pid == 0 {
		fmt.Println("○ Pilot daemon is not running (no lock held)")
		return nil
	}

	fmt.Printf("▸ stopping Pilot daemon (pid %d)...\n", pid)
	if proc, err := os.FindProcess(pid); err == nil {
		if err := proc.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
			fmt.Printf("   ⚠ failed to signal pid %d: %v (continuing to wait for lock release)\n", pid, err)
		}
	}

	fmt.Print("   Waiting for daemon to exit")
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		time.Sleep(300 * time.Millisecond)
		fmt.Print(".")
		lock, err := singleton.Acquire(dir)
		if err == nil {
			_ = lock.Release()
			fmt.Println(" ✓")
			fmt.Println("   ✓ daemon stopped, lock released")
			return nil
		}
	}
	fmt.Println(" ✗")
	return fmt.Errorf("timed out after %s waiting for pilot daemon (pid %d) to release its lock", timeout, pid)
}

func newRestartCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "restart [-- start-flags...]",
		Short: "Restart the Pilot daemon (stop the running instance, then start)",
		Long: `Restart stops the running Pilot daemon (same as "pilot stop") and, once its
single-instance lock is confirmed released, execs into "pilot start" in this
process — taking over the current terminal exactly as a fresh "pilot start"
would (see .agent/sops/operations/safe-daemon-restart.md: the daemon needs a
real TTY, so restart must run in the operator's own terminal, not a
background/assistant shell).

Flags after "restart" (or after "--") are forwarded verbatim to "pilot start",
e.g.:

  pilot restart --dashboard --github --telegram --replace`,
		DisableFlagParsing: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			startArgs := make([]string, 0, len(args))
			for _, a := range args {
				if a == "--" {
					continue
				}
				startArgs = append(startArgs, a)
			}

			configPath := extractConfigFlag(startArgs)
			if configPath == "" {
				configPath = cfgFile
			}
			if configPath == "" {
				configPath = config.DefaultConfigPath()
			}
			cfg, err := config.Load(configPath)
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}

			if err := stopDaemon(cfg, stopDaemonTimeout); err != nil {
				return err
			}

			binPath, err := os.Executable()
			if err != nil {
				return fmt.Errorf("failed to resolve pilot executable: %w", err)
			}

			fmt.Println("▸ starting Pilot...")
			_ = os.Stdout.Sync()
			_ = os.Stderr.Sync()

			execArgs := append([]string{binPath, "start"}, startArgs...)
			return syscall.Exec(binPath, execArgs, os.Environ())
		},
	}
	return cmd
}

// extractConfigFlag scans forwarded "start" args for an explicit --config
// value, so `pilot restart --config foo.yaml ...` resolves the same config
// file for both the stop phase (reading the lock) and the exec'd start.
func extractConfigFlag(args []string) string {
	for i, a := range args {
		if a == "--config" && i+1 < len(args) {
			return args[i+1]
		}
		if strings.HasPrefix(a, "--config=") {
			return strings.TrimPrefix(a, "--config=")
		}
	}
	return ""
}

func newStatusCmd() *cobra.Command {
	var jsonOutput bool

	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show Pilot status and running tasks",
		RunE: func(cmd *cobra.Command, args []string) error {
			// Load config to get gateway address
			configPath := cfgFile
			if configPath == "" {
				configPath = config.DefaultConfigPath()
			}

			cfg, err := config.Load(configPath)
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}

			if jsonOutput {
				status := map[string]interface{}{
					// The address of the config, not of a request: scripts read it.
					"gateway": fmt.Sprintf("http://%s:%d", cfg.Gateway.Host, cfg.Gateway.Port),
					"adapters": map[string]bool{
						"linear":   cfg.Adapters.Linear != nil && cfg.Adapters.Linear.Enabled,
						"slack":    cfg.Adapters.Slack != nil && cfg.Adapters.Slack.Enabled,
						"telegram": cfg.Adapters.Telegram != nil && cfg.Adapters.Telegram.Enabled,
						"github":   cfg.Adapters.GitHub != nil && cfg.Adapters.GitHub.Enabled,
						"jira":     cfg.Adapters.Jira != nil && cfg.Adapters.Jira.Enabled,
					},
					"projects": cfg.Projects,
				}

				data, err := json.MarshalIndent(status, "", "  ")
				if err != nil {
					return fmt.Errorf("failed to marshal status: %w", err)
				}
				fmt.Println(string(data))
				return nil
			}

			fmt.Println("Pilot Status")
			fmt.Println("───────────────────────────────────────")
			gatewayURL := cfg.GatewayURL()
			fmt.Printf("Gateway: %s\n", gatewayURL)
			// GH-5862, GH-6053: best-effort — a stopped daemon just prints nothing.
			if st, ok := fetchStatusBody(gatewayURL, cfg.GatewayAuthConfig()); ok {
				printStatusDaemonLines(os.Stdout, st)
			}
			fmt.Println()

			// Check adapters
			fmt.Println("Adapters:")
			if cfg.Adapters.Linear != nil && cfg.Adapters.Linear.Enabled {
				fmt.Println("  ✓ Linear (enabled)")
			} else {
				fmt.Println("  ○ Linear (disabled)")
			}
			if cfg.Adapters.Slack != nil && cfg.Adapters.Slack.Enabled {
				fmt.Println("  ✓ Slack (enabled)")
			} else {
				fmt.Println("  ○ Slack (disabled)")
			}
			if cfg.Adapters.Telegram != nil && cfg.Adapters.Telegram.Enabled {
				fmt.Println("  ✓ Telegram (enabled)")
			} else {
				fmt.Println("  ○ Telegram (disabled)")
			}
			if cfg.Adapters.GitHub != nil && cfg.Adapters.GitHub.Enabled {
				fmt.Println("  ✓ GitHub (enabled)")
			} else {
				fmt.Println("  ○ GitHub (disabled)")
			}
			fmt.Println()

			// List projects
			fmt.Println("Projects:")
			if len(cfg.Projects) == 0 {
				fmt.Println("  (none configured)")
			} else {
				for _, proj := range cfg.Projects {
					nav := ""
					if proj.Navigator {
						nav = " [Navigator]"
					}
					fmt.Printf("  • %s: %s%s\n", proj.Name, proj.Path, nav)
				}
			}

			return nil
		},
	}

	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Output as JSON")

	return cmd
}

// admissionStatusBody is the admission slice of GET /api/v1/status (GH-5862).
type admissionStatusBody struct {
	AdmissionPaused      bool       `json:"admission_paused"`
	AdmissionPauseOwners []string   `json:"admission_pause_owners"`
	AdmissionResumesAt   *time.Time `json:"admission_resumes_at"`

	// GH-6053: absent on a daemon older than the runtime billing-mode override.
	BillingMode       string `json:"billing_mode"`
	BillingModeSource string `json:"billing_mode_source"`
	BillingModeUntil  string `json:"billing_mode_until"`
	BillingConfigMode string `json:"billing_config_mode"`

	// GH-7137: the runs in progress of the whole daemon; nil on a daemon
	// older than the key, which then prints no line.
	RunsInProgress *int `json:"runs_in_progress"`
}

// printStatusDaemonLines prints the lines pilot status gets from the daemon:
// the admission pause, the billing mode in force, then the runs in progress.
func printStatusDaemonLines(w io.Writer, st admissionStatusBody) {
	if line := admissionPauseLine(st); line != "" {
		_, _ = fmt.Fprintln(w, line)
	}
	if line := billingStatusLine(st); line != "" {
		_, _ = fmt.Fprintln(w, line)
	}
	if st.RunsInProgress != nil {
		_, _ = fmt.Fprintf(w, "Runs in progress: %d\n", *st.RunsInProgress)
	}
}

// admissionPauseLine renders the one status line for an admission pause, or
// "" when admission is not paused. GH-7112: each owner set has its own line.
// A resume time is shown as "resumes at" only when the usage-limit owner is
// the sole owner; with another owner beside it the window end does not end
// the pause.
//
// GH-7125: the resume route ends only the operator pause, so the line asks
// for a resume call only when the operator is one of the owners. The other
// owners (usage limit, billing key, platform breaker, self-upgrade) end their
// pause by themselves.
func admissionPauseLine(st admissionStatusBody) string {
	if !st.AdmissionPaused || len(st.AdmissionPauseOwners) == 0 {
		return ""
	}
	usageLimit, operator := false, false
	var others []string
	for _, o := range st.AdmissionPauseOwners {
		switch o {
		case executor.AdmissionPauseOwnerUsageLimit:
			usageLimit = true
			continue
		case executor.AdmissionPauseOwnerOperator:
			operator = true
		}
		others = append(others, admissionOwnerLabel(o))
	}
	hint := ""
	if operator {
		hint = "; a resume call is necessary for the operator pause"
	}
	switch {
	case !usageLimit && operator && len(others) == 1:
		return "admission paused: operator, until a resume call"
	case usageLimit && st.AdmissionResumesAt != nil && len(others) == 0:
		return fmt.Sprintf("admission paused: usage limit, resumes at %s", st.AdmissionResumesAt.Local().Format(time.RFC1123))
	case usageLimit && st.AdmissionResumesAt != nil:
		return fmt.Sprintf("admission paused: usage limit (window ends at %s) and %s%s",
			st.AdmissionResumesAt.Local().Format(time.RFC1123), strings.Join(others, ", "), hint)
	}
	labels := make([]string, 0, len(st.AdmissionPauseOwners))
	for _, o := range st.AdmissionPauseOwners {
		labels = append(labels, admissionOwnerLabel(o))
	}
	return "admission paused: " + strings.Join(labels, ", ") + hint
}

// admissionOwnerLabel is the text of an admission pause owner on the status
// line; an owner with no label is shown by its key.
func admissionOwnerLabel(owner string) string {
	switch owner {
	case executor.AdmissionPauseOwnerUsageLimit:
		return "usage limit"
	case executor.AdmissionPauseOwnerOperator:
		return "operator"
	}
	return owner
}

// fetchStatusBody asks the running daemon for GET /api/v1/status; ok is false
// when it does not answer.
func fetchStatusBody(baseURL string, auth *gateway.AuthConfig) (st admissionStatusBody, ok bool) {
	req, err := http.NewRequest(http.MethodGet, baseURL+"/api/v1/status", nil)
	if err != nil {
		return st, false
	}
	// /api/v1/status is behind the gateway's auth; send the same token as pilot billing-mode.
	if auth != nil {
		req.Header.Set("Authorization", "Bearer "+auth.Token)
	}
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return st, false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return st, false
	}
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return admissionStatusBody{}, false
	}
	return st, true
}

// fetchAdmissionPauseLine asks the running daemon for its admission state.
func fetchAdmissionPauseLine(baseURL string, auth *gateway.AuthConfig) string {
	st, ok := fetchStatusBody(baseURL, auth)
	if !ok {
		return ""
	}
	return admissionPauseLine(st)
}

func newInitCmd() *cobra.Command {
	var force bool
	var projectMode bool

	cmd := &cobra.Command{
		Use:   "init",
		Short: "Initialize Pilot configuration or scaffold a project",
		Long: `Initialize Pilot configuration or scaffold a project with CLAUDE.md.

Without flags: initialize ~/.pilot/config.yaml (global Pilot config).
With --project: run the interactive project scaffolding wizard in the current directory.

The --project wizard:
  - Detects the project language (Go, TypeScript, Python)
  - Generates CLAUDE.md with coding conventions and quality gates
  - Adds the project to ~/.pilot/config.yaml
  - Optionally creates a .agent/ Navigator structure

Examples:
  pilot init            # Initialize global config
  pilot init --project  # Scaffold project in current directory
  pilot init --force    # Reinitialize global config (backs up existing)`,
		RunE: func(cmd *cobra.Command, args []string) error {
			// Project scaffolding mode
			if projectMode {
				cwd, err := os.Getwd()
				if err != nil {
					return fmt.Errorf("failed to get current directory: %w", err)
				}
				return runInitProject(cwd)
			}

			configPath := config.DefaultConfigPath()

			// Check if config already exists
			if _, err := os.Stat(configPath); err == nil {
				if force {
					// Backup existing config
					backupPath := configPath + ".bak"
					if err := os.Rename(configPath, backupPath); err != nil {
						return fmt.Errorf("failed to backup config: %w", err)
					}
					fmt.Printf("   Backed up existing config to %s\n\n", backupPath)
				} else {
					// Load and display existing config summary
					return showExistingConfigInfo(configPath)
				}
			}

			// Create default config
			cfg := config.DefaultConfig()

			// Save config
			if err := config.Save(cfg, configPath); err != nil {
				return fmt.Errorf("failed to save config: %w", err)
			}

			// Show banner
			banner.PrintWithVersion(version)

			fmt.Println("   ✓ Initialized!")
			fmt.Printf("   Config: %s\n", configPath)
			fmt.Println()
			fmt.Println("   Next steps:")
			fmt.Println("   1. Edit config with your API keys")
			fmt.Println("   2. Add your projects")
			fmt.Println("   3. Run 'pilot start'")

			return nil
		},
	}

	cmd.Flags().BoolVar(&force, "force", false, "Reinitialize config (backs up existing to .bak)")
	cmd.Flags().BoolVar(&projectMode, "project", false, "Scaffold a project in the current directory (generates CLAUDE.md)")

	return cmd
}

// showExistingConfigInfo displays a summary of the existing config and helpful options
func showExistingConfigInfo(configPath string) error {
	// Load existing config
	cfg, err := config.Load(configPath)
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}

	// Use ~ for home directory in display
	displayPath := configPath
	if home, err := os.UserHomeDir(); err == nil {
		displayPath = strings.Replace(configPath, home, "~", 1)
	}

	fmt.Printf("! Config already exists: %s\n\n", displayPath)
	fmt.Println("   Current settings:")

	// Projects count
	switch projectCount := len(cfg.Projects); projectCount {
	case 0:
		fmt.Println("   • Projects: none configured")
	case 1:
		fmt.Println("   • Projects: 1 configured")
	default:
		fmt.Printf("   • Projects: %d configured\n", projectCount)
	}

	// Check enabled adapters
	if cfg.Adapters != nil {
		if cfg.Adapters.Telegram != nil && cfg.Adapters.Telegram.Enabled {
			fmt.Println("   • Telegram: enabled")
		} else {
			fmt.Println("   • Telegram: disabled")
		}

		if cfg.Adapters.GitHub != nil && cfg.Adapters.GitHub.Enabled {
			fmt.Println("   • GitHub: enabled")
		} else {
			fmt.Println("   • GitHub: disabled")
		}

		if cfg.Adapters.Linear != nil && cfg.Adapters.Linear.Enabled {
			fmt.Println("   • Linear: enabled")
		}

		if cfg.Adapters.Slack != nil && cfg.Adapters.Slack.Enabled {
			fmt.Println("   • Slack: enabled")
		}

		if cfg.Adapters.GitLab != nil && cfg.Adapters.GitLab.Enabled {
			fmt.Println("   • GitLab: enabled")
		}

		if cfg.Adapters.Jira != nil && cfg.Adapters.Jira.Enabled {
			fmt.Println("   • Jira: enabled")
		}

		if cfg.Adapters.Asana != nil && cfg.Adapters.Asana.Enabled {
			fmt.Println("   • Asana: enabled")
		}

		if cfg.Adapters.AzureDevOps != nil && cfg.Adapters.AzureDevOps.Enabled {
			fmt.Println("   • Azure DevOps: enabled")
		}
	}

	fmt.Println()
	fmt.Println("   Options:")
	fmt.Printf("   • Edit:   $EDITOR %s\n", displayPath)
	fmt.Println("   • Reset:  pilot init --force")
	fmt.Println("   • Start:  pilot start --help")

	return nil
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Show Pilot version",
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Printf("Pilot %s\n", version)
			if buildTime != "unknown" {
				fmt.Printf("Built: %s\n", buildTime)
			}

			// GH-4569/GH-4393: always show the resolved absolute ledger DB
			// path in diagnostics — path ambiguity (configured path vs.
			// where it actually resolves on disk) was half of the #4393
			// split-brain incident.
			configPath := cfgFile
			if configPath == "" {
				configPath = config.DefaultConfigPath()
			}
			if cfg, err := config.Load(configPath); err == nil {
				dbPath := resolveMemoryDBPath(daemonLockDir(cfg))
				fmt.Printf("Ledger DB: %s\n", dbPath)
			}
		},
	}
}

func newTaskCmd() *cobra.Command {
	var projectPath string
	var dryRun bool
	var verbose bool
	var enableAlerts bool
	var enableBudget bool
	var localMode bool    // GH-2103: problem-solving prompt without PR constraints
	var resultJSON string // Write ExecutionResult as JSON to file
	var teamID string     // GH-635: team project access scoping
	var teamMember string // GH-635: member email for access scoping

	cmd := &cobra.Command{
		Use:   "task [description]",
		Short: "Execute a task using Claude Code",
		Long: `Execute a task using Claude Code with Navigator integration.

PRs are always created to enable autopilot workflow.

Examples:
  pilot task "Add user authentication with JWT"
  pilot task "Fix the login bug in auth.go" --project /path/to/project
  pilot task "Refactor the API handlers" --dry-run
  pilot task "Add index.py with hello world" --verbose
  pilot task "Fix bug" --alerts
  pilot task "Fix bug" --local`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			taskDesc := args[0]

			// Create context with cancellation on SIGINT
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			// Handle Ctrl+C
			sigCh := make(chan os.Signal, 1)
			signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
			go func() {
				<-sigCh
				fmt.Println("\n\n! Cancelling task...")
				cancel()
			}()

			banner.Print()

			// Resolve project path
			if projectPath == "" {
				cwd, _ := os.Getwd()
				projectPath = cwd
			}

			// Generate task ID based on timestamp
			taskID := fmt.Sprintf("TASK-%d", time.Now().Unix()%100000)
			branchName := fmt.Sprintf("pilot/%s", taskID)

			// Check for Navigator
			hasNavigator := false
			if _, err := os.Stat(projectPath + "/.agent"); err == nil {
				hasNavigator = true
			}

			fmt.Println("Pilot Task Execution")
			fmt.Println("───────────────────────────────────────")
			fmt.Printf("   Task ID:   %s\n", taskID)
			fmt.Printf("   Project:   %s\n", projectPath)
			if localMode {
				fmt.Printf("   Mode:      local (no git workflow)\n")
			} else {
				fmt.Printf("   Branch:    %s\n", branchName)
				fmt.Printf("   Create PR: ✓ always enabled\n")
			}
			if hasNavigator {
				fmt.Printf("   Navigator: ✓ enabled\n")
			}
			fmt.Println()
			fmt.Println("Task:")
			fmt.Printf("   %s\n", taskDesc)
			fmt.Println("───────────────────────────────────────")
			fmt.Println()

			// Build the task early so we can show prompt in dry-run
			// Always create branches and PRs - required for autopilot workflow
			task := &executor.Task{
				ID:          taskID,
				Title:       taskDesc,
				Description: taskDesc,
				ProjectPath: projectPath,
				Branch:      branchName,
				Verbose:     verbose,
				CreatePR:    true,
				LocalMode:   localMode, // GH-2103
			}

			// Local mode: skip git workflow (no branch/push/PR)
			if localMode {
				task.CreatePR = false
				task.Branch = ""
				task.DirectCommit = false
				task.LocalMode = true
			}

			// Dry run mode - just show what would happen
			if dryRun {
				// GH-2286: load config to respect executor.type setting
				dryRunCfgPath := cfgFile
				if dryRunCfgPath == "" {
					dryRunCfgPath = config.DefaultConfigPath()
				}
				dryRunCfg, cfgErr := loadConfigRegisteringSecrets(dryRunCfgPath) // GH-6266
				if cfgErr != nil {
					return fmt.Errorf("failed to load config for dry-run: %w", cfgErr)
				}
				dryRunBackendCfg := dryRunCfg.Executor
				if dryRunBackendCfg == nil {
					dryRunBackendCfg = executor.DefaultBackendConfig()
				}

				fmt.Println("DRY RUN - showing what would execute:")
				fmt.Println()
				fmt.Printf("Command: %s -p \"<prompt>\" --verbose --output-format stream-json\n", dryRunBackendCfg.Type)
				fmt.Println("Working directory:", projectPath)
				fmt.Println()
				fmt.Println("Prompt:")
				fmt.Println("─────────────────────────────────────")
				// Build actual prompt using a runner with config
				runner, runnerErr := executor.NewRunnerWithConfig(dryRunBackendCfg)
				if runnerErr != nil {
					return fmt.Errorf("failed to create runner for dry-run: %w", runnerErr)
				}
				// TASK-286 / GH-3027: harmless on the dry-run path (no gh calls),
				// but kept for consistency so the wiring is uniform across sites.
				runner.SetRepoAllowlist(newConfigRepoAllowlist(dryRunCfg))
				prompt := runner.BuildPrompt(task, task.ProjectPath)
				fmt.Println(prompt)
				fmt.Println("─────────────────────────────────────")
				return nil
			}

			// Check budget before task execution if --budget flag is set
			if enableBudget {
				// Load config for budget
				configPath := cfgFile
				if configPath == "" {
					configPath = config.DefaultConfigPath()
				}

				budgetCfg, err := config.Load(configPath)
				if err != nil {
					return fmt.Errorf("failed to load config for budget: %w", err)
				}

				// Get budget config or use defaults
				budgetConfig := budgetCfg.Budget
				if budgetConfig == nil {
					budgetConfig = budget.DefaultConfig()
				}

				// Enable budget check even if not enabled in config (flag overrides)
				budgetConfig.Enabled = true

				// Open memory store for usage data
				store, err := memory.NewStore(budgetCfg.Memory.Path)
				if err != nil {
					return fmt.Errorf("failed to open memory store for budget: %w", err)
				}
				defer func() { _ = store.Close() }()

				// Create budget enforcer and check
				enforcer := budget.NewEnforcer(budgetConfig, store)
				// The config mode is the mode the task runs in (empty when the
				// executor block is absent: treated as API-billed, fail closed).
				var configMode string
				if budgetCfg.Executor != nil && budgetCfg.Executor.ClaudeCode != nil {
					configMode = string(budgetCfg.Executor.ClaudeCode.Billing.EffectiveMode())
				}
				result, err := enforcer.CheckBudgetForMode(ctx, "", "", configMode)
				if err != nil {
					return fmt.Errorf("budget check failed: %w", err)
				}

				if !result.Allowed {
					fmt.Println()
					fmt.Println("✗ Task Blocked by Budget")
					fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
					fmt.Printf("   Reason: %s\n", result.Reason)
					fmt.Println()
					fmt.Println("   Run 'pilot budget status' for details")
					fmt.Println("   Run 'pilot budget reset' to reset daily counters")
					fmt.Println()
					return fmt.Errorf("task blocked by budget: %s", result.Reason)
				}

				// Show budget status
				fmt.Printf("   Budget:    ✓ $%.2f daily / $%.2f monthly remaining\n", result.DailyLeft, result.MonthlyLeft)
			}

			// Initialize alerts engine if --alerts flag is set
			var alertsEngine *alerts.Engine
			if enableAlerts {
				// Load config for alerts
				configPath := cfgFile
				if configPath == "" {
					configPath = config.DefaultConfigPath()
				}

				cfg, err := config.Load(configPath)
				if err != nil {
					return fmt.Errorf("failed to load config for alerts: %w", err)
				}

				// Get alerts config
				alertsCfg := getAlertsConfig(cfg)
				if alertsCfg == nil {
					// Use default config with alerts enabled
					alertsCfg = alerts.DefaultConfig()
					alertsCfg.Enabled = true
				} else {
					alertsCfg.Enabled = true
				}

				// Create dispatcher and register channels
				dispatcher := alerts.NewDispatcher(alertsCfg)

				// Register Slack channel if configured
				if cfg.Adapters.Slack != nil && cfg.Adapters.Slack.Enabled && cfg.Adapters.Slack.BotToken != "" {
					slackClient := slack.NewClient(cfg.Adapters.Slack.BotToken)
					for _, ch := range alertsCfg.Channels {
						if ch.Type == "slack" && ch.Slack != nil {
							slackChannel := alerts.NewSlackChannel(ch.Name, slackClient, ch.Slack.Channel)
							dispatcher.RegisterChannel(slackChannel)
						}
					}
				}

				// Register Telegram channel if configured
				if cfg.Adapters.Telegram != nil && cfg.Adapters.Telegram.Enabled && cfg.Adapters.Telegram.BotToken != "" {
					telegramClient := telegram.NewClient(cfg.Adapters.Telegram.BotToken)
					for _, ch := range alertsCfg.Channels {
						if ch.Type == "telegram" && ch.Telegram != nil {
							telegramChannel := alerts.NewTelegramChannel(ch.Name, telegramClient, ch.Telegram.ChatID, ch.Telegram.MessageThreadID)
							dispatcher.RegisterChannel(telegramChannel)
						}
					}
				}

				alertsEngine = alerts.NewEngine(alertsCfg, alerts.WithDispatcher(dispatcher))
				if err := alertsEngine.Start(ctx); err != nil {
					return fmt.Errorf("failed to start alerts engine: %w", err)
				}
				defer alertsEngine.Stop()

				fmt.Printf("   Alerts:    ✓ enabled (%d channels)\n", len(dispatcher.ListChannels()))

				// Send task started event
				alertsEngine.ProcessEvent(alerts.Event{
					Type:      alerts.EventTypeTaskStarted,
					TaskID:    taskID,
					TaskTitle: taskDesc,
					Project:   projectPath,
					Timestamp: time.Now(),
				})
			}

			// Load config for runner setup
			configPath := cfgFile
			if configPath == "" {
				configPath = config.DefaultConfigPath()
			}
			cfg, cfgErr := loadConfigRegisteringSecrets(configPath) // GH-6266
			if cfgErr != nil {
				return fmt.Errorf("failed to load config: %w", cfgErr)
			}

			// Apply team flag overrides (GH-635)
			applyTeamOverrides(cfg, cmd, teamID, teamMember)

			// GH-4648: mirror handler_common.go's handleIssueGeneric — stamp
			// the canary marker from the registered project config, now that
			// cfg is loaded, so this direct-execute CLI path doesn't leak a
			// canary-sandbox run into live metrics. cfg.GetProject returns nil
			// for an unregistered path (e.g. the cwd fallback above), which
			// correctly resolves to non-canary.
			if proj := cfg.GetProject(projectPath); proj != nil {
				task.IsCanary = proj.Canary
			}

			// Create the executor runner with config (GH-956: enables worktree isolation, decomposer, model routing)
			runner, runnerErr := executor.NewRunnerWithConfig(cfg.Executor)
			if runnerErr != nil {
				return fmt.Errorf("failed to create executor runner: %w", runnerErr)
			}
			// TASK-286 / GH-3027: refuse sub-issue creation on unmanaged repos.
			runner.SetRepoAllowlist(newConfigRepoAllowlist(cfg))
			// GH-4670: post-run GitHub side-effect audit — see GH-4649 incident.
			runner.SetGithubSideEffectSearcher(executor.NewGithubSideEffectSearcher())

			// GH-962: Clean up orphaned worktree directories from previous crashed executions.
			// TASK-651: a one-shot command keeps the agent workspaces; only the daemon sweeps them.
			if cfg.Executor != nil && cfg.Executor.EffectiveUseWorktree() {
				removed, freedBytes, err := executor.CleanupOrphanedWorktreesKeepAgentWorkspaces(ctx, projectPath)
				if err != nil {
					// Real failure (e.g. temp dir unreadable) — don't fail startup.
					fmt.Printf("   Worktree:  ! cleanup error (%s)\n", err.Error())
				} else if removed > 0 {
					fmt.Printf("   Worktree:  ✓ cleaned up %d orphaned worktrees (freed %.1f MB)\n", removed, float64(freedBytes)/(1024*1024))
				}
			}

			// Quality gates (GH-207). GH-3716: resolved per-project, falling
			// back to the global config, then auto-detection.
			runner.SetQualityCheckerFactory(newProjectQualityCheckerFactory(cfg))
			fmt.Println("   Quality:   ✓ gates enabled")

			// GH-5013: wire the Contract Evidence gate's dependency lookup,
			// mirroring the quality gate wiring above.
			runner.SetContractDependencyLookup(newProjectContractDependencyLookup(cfg))

			// GH-5022: wire the Contract Evidence gate's content fetcher,
			// mirroring the dependency lookup wiring above.
			runner.SetContractContentFetcher(newProjectContractContentFetcher(cfg))
			runner.SetNavigatorEnabledLookup(newProjectNavigatorEnabledLookup(cfg))
			runner.SetAgentTokenRepoLookup(newProjectAgentTokenRepoLookup(cfg)) // TASK-651
			installAgentReadTokenProvider(cfg)
			installDaemonGitHubCredentials(cfg)

			// Decomposer status (GH-218) - wired via NewRunnerWithConfig
			if cfg.Executor != nil && cfg.Executor.Decompose != nil && cfg.Executor.Decompose.Enabled {
				fmt.Println("   Decompose: ✓ enabled")
			}

			// GH-539: Wire per-task budget limits if configured
			// GH-1019: Debug logging for budget state visibility
			if cfg.Budget != nil && cfg.Budget.Enabled {
				maxTokens := cfg.Budget.PerTask.MaxTokens
				maxDuration := cfg.Budget.PerTask.MaxDuration
				if maxTokens > 0 || maxDuration > 0 {
					limiter := budget.NewTaskLimiter(maxTokens, maxDuration)
					runner.SetTokenLimitCheck(func(_ string, deltaInput, deltaOutput int64) bool {
						totalDelta := deltaInput + deltaOutput
						if totalDelta > 0 {
							if !limiter.AddTokens(totalDelta) {
								return false
							}
						}
						if !limiter.CheckDuration() {
							return false
						}
						return true
					})
					fmt.Printf("   Per-task:  ✓ max %d tokens, %v duration\n", maxTokens, maxDuration)
				}
				logging.WithComponent("execute").Debug("budget enforcement enabled",
					slog.Int64("max_tokens", cfg.Budget.PerTask.MaxTokens),
					slog.Duration("max_duration", cfg.Budget.PerTask.MaxDuration),
				)
			} else {
				// GH-1019: Log why budget is disabled for debugging
				logging.WithComponent("execute").Debug("budget enforcement disabled",
					slog.Bool("config_nil", cfg.Budget == nil),
					slog.Bool("enabled", cfg.Budget != nil && cfg.Budget.Enabled),
				)
			}

			// Team project access checker (GH-635)
			if runTeamCleanup := wireProjectAccessChecker(runner, cfg); runTeamCleanup != nil {
				defer runTeamCleanup()
				fmt.Println("   Team:      ✓ project access scoping enabled")
			}

			// GH-4205: execution store + ID for the executions table row this CLI
			// invocation owns. Populated below only when a memory store is
			// available; the post-execution status update guards on execStore
			// being non-nil.
			var execStore *memory.Store
			var execID string

			// GH-6050: without an alert processor the runner drops its alert
			// events (billing key unavailable included) after one warning.
			defer installCLIAlertProcessor(runner, cfg)()

			// GH-2146: Initialize learning system for task command
			// Mirrors main.go polling/gateway mode learning init
			if cfg.Memory != nil && cfg.Memory.Path != "" {
				learningStore, lsErr := memory.NewStore(cfg.Memory.Path)
				if lsErr != nil {
					logging.WithComponent("learning").Warn("Failed to open memory store for learning, learning disabled", slog.Any("error", lsErr))
				} else {
					defer func() { _ = learningStore.Close() }()

					// Wire log store for execution milestone entries (GH-1599)
					runner.SetLogStore(learningStore)

					// GH-4205: pilot task CLI never persisted a parent executions row,
					// so pilot status/logs/metrics always showed zero activity for
					// CLI-run tasks and execution_events inserts hit FOREIGN KEY
					// constraint failed (787) since LogExecutionID() fell back to the
					// human-readable task ID with no matching executions.id. Mirrors
					// the dispatcher's queueSingleTask (internal/executor/dispatcher.go:547).
					if id, saveErr := recordCLITaskStart(learningStore, task); saveErr != nil {
						// GH-4360: Begin's contract requires aborting BEFORE
						// invoking the backend on ErrClaimLost (lifecycle.go:
						// 86-92), so this must stop the command here rather
						// than fall through to runner.Execute() and start a
						// duplicate run.
						if claimErr := claimLostCLIError(task.ID, saveErr); claimErr != nil {
							return claimErr
						}
						logging.WithComponent("execute").Warn("Failed to save execution row for CLI task, status/logs/metrics will not reflect this run", slog.Any("error", saveErr))
					} else {
						execID = id
						execStore = learningStore
					}

					// Wire knowledge store for experiential memories (GH-1027)
					knowledgeStore := memory.NewKnowledgeStore(learningStore.DB())
					if ksErr := knowledgeStore.InitSchema(); ksErr != nil {
						logging.WithComponent("knowledge").Warn("Failed to initialize knowledge store schema", slog.Any("error", ksErr))
					} else {
						runner.SetKnowledgeStore(knowledgeStore)
					}

					// Initialize learning components if enabled
					if cfg.Memory.Learning == nil || cfg.Memory.Learning.Enabled {
						patternStore, patternErr := memory.NewGlobalPatternStore(cfg.Memory.Path)
						if patternErr != nil {
							logging.WithComponent("learning").Warn("Failed to create pattern store, learning disabled", slog.Any("error", patternErr))
						} else {
							extractor := memory.NewPatternExtractor(patternStore, learningStore)
							learningLoop := memory.NewLearningLoop(learningStore, extractor, nil)
							patternContext := executor.NewPatternContext(learningStore)

							runner.SetLearningLoop(learningLoop)
							runner.SetPatternContext(patternContext)

							logging.WithComponent("learning").Info("Learning system initialized")

							// GH-1991: Wire outcome tracker for model escalation
							outcomeTracker := memory.NewModelOutcomeTracker(learningStore)
							runner.SetOutcomeTracker(outcomeTracker)
							if runner.HasModelRouter() {
								runner.ModelRouter().SetOutcomeTracker(outcomeTracker)
							}
							logging.WithComponent("learning").Info("Model outcome tracker initialized")

							// GH-2016: Wire knowledge graph into runner
							kg, kgErr := memory.NewKnowledgeGraph(cfg.Memory.Path)
							if kgErr != nil {
								logging.WithComponent("learning").Warn("Failed to create knowledge graph", slog.Any("error", kgErr))
							} else {
								runner.SetKnowledgeGraph(kg)
								logging.WithComponent("learning").Info("Knowledge graph initialized")
							}
						}
					}

					fmt.Println("   Learning:  ✓ initialized")
				}
			}

			// Create progress display (disabled in verbose mode - show raw JSON instead)
			progress := executor.NewProgressDisplay(task.ID, taskDesc, !verbose)

			// Suppress slog progress output when visual display is active
			runner.SuppressProgressLogs(!verbose)

			// Track Navigator mode detection
			var detectedNavMode string

			// Set up progress callback
			runner.OnProgress(func(taskID, phase string, pct int, message string) {
				// Detect Navigator mode from phase names
				switch phase {
				case "Navigator", "Loop Mode", "Task Mode":
					progress.SetNavigator(true, phase)
					detectedNavMode = phase
				case "Research", "Implement", "Verify":
					if detectedNavMode == "" {
						detectedNavMode = "nav-task"
					}
					progress.SetNavigator(true, detectedNavMode)
				}

				if verbose {
					// Verbose mode: simple line output
					timestamp := time.Now().Format("15:04:05")
					if message != "" {
						fmt.Printf("   [%s] %s (%d%%): %s\n", timestamp, phase, pct, message)
					}
				} else {
					// Normal mode: visual progress display
					progress.Update(phase, pct, message)
				}

				// Send progress event to alerts engine
				if alertsEngine != nil {
					alertsEngine.ProcessEvent(alerts.Event{
						Type:      alerts.EventTypeTaskProgress,
						TaskID:    taskID,
						TaskTitle: taskDesc,
						Project:   projectPath,
						Phase:     phase,
						Progress:  pct,
						Timestamp: time.Now(),
					})
				}
			})

			fmt.Println("◌ Executing task with Claude Code...")
			if verbose {
				fmt.Println("   (streaming raw JSON)")
			}
			fmt.Println()

			// Start progress display with Navigator check
			progress.StartWithNavigatorCheck(projectPath)

			// Execute the task
			execStart := time.Now()
			result, err := runner.Execute(ctx, task)

			// GH-4205: mark the executions row terminal so pilot status/logs/metrics
			// reflect this CLI-run task. Mirrors the dispatcher's post-execute
			// handling (internal/executor/dispatcher.go:1099-1141).
			if execStore != nil {
				if finErr := recordCLITaskFinish(execStore, execID, err, result, time.Since(execStart)); finErr != nil {
					logging.WithComponent("execute").Warn("Failed to update CLI execution row status", slog.Any("error", finErr))
				}
			}

			if err != nil {
				return fmt.Errorf("execution failed: %w", err)
			}

			// Write result as JSON if --result-json flag is set
			if resultJSON != "" {
				data, jsonErr := json.MarshalIndent(result, "", "  ")
				if jsonErr != nil {
					fmt.Printf("   ! Failed to marshal result JSON: %v\n", jsonErr)
				} else if writeErr := os.WriteFile(resultJSON, data, 0644); writeErr != nil {
					fmt.Printf("   ! Failed to write result JSON to %s: %v\n", resultJSON, writeErr)
				}
			}

			// Build execution report
			report := &executor.ExecutionReport{
				TaskID:           result.TaskID,
				TaskTitle:        taskDesc,
				Success:          result.Success,
				Duration:         result.Duration,
				Branch:           task.Branch,
				CommitSHA:        result.CommitSHA,
				PRUrl:            result.PRUrl,
				HasNavigator:     detectedNavMode != "",
				NavMode:          detectedNavMode,
				TokensInput:      result.TokensInput,
				TokensOutput:     result.TokensOutput,
				EstimatedCostUSD: result.EstimatedCostUSD,
				ModelName:        result.ModelName,
				ErrorMessage:     result.Error,
			}

			// Finish progress display with comprehensive report
			progress.FinishWithReport(report)

			// Send alerts based on result
			if result.Success {
				if result.PRUrl == "" {
					fmt.Println("   ! PR not created (check gh auth status)")
				}

				// Send task completed event to alerts engine
				if alertsEngine != nil {
					alertsEngine.ProcessEvent(alerts.Event{
						Type:      alerts.EventTypeTaskCompleted,
						TaskID:    taskID,
						TaskTitle: taskDesc,
						Project:   projectPath,
						Timestamp: time.Now(),
						Metadata: map[string]string{
							"duration":   result.Duration.String(),
							"pr_url":     result.PRUrl,
							"commit_sha": result.CommitSHA,
						},
					})
				}
			} else {
				// Send task failed event to alerts engine
				if alertsEngine != nil {
					alertsEngine.ProcessEvent(alerts.Event{
						Type:      alerts.EventTypeTaskFailed,
						TaskID:    taskID,
						TaskTitle: taskDesc,
						Project:   projectPath,
						Error:     result.Error,
						Timestamp: time.Now(),
						Metadata: map[string]string{
							"duration": result.Duration.String(),
						},
					})
					// Give time for alert to be sent before exiting
					time.Sleep(500 * time.Millisecond)
				}
			}

			return nil
		},
	}

	cmd.Flags().StringVarP(&projectPath, "project", "p", "", "Project path (default: current directory)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Show what would be executed without running")
	cmd.Flags().BoolVarP(&verbose, "verbose", "v", false, "Stream Claude Code output")
	cmd.Flags().BoolVar(&enableAlerts, "alerts", false, "Enable alerts for task execution")
	cmd.Flags().BoolVar(&enableBudget, "budget", false, "Enable budget enforcement for this task")
	cmd.Flags().BoolVar(&localMode, "local", false, "Use problem-solving prompt without PR/Navigator constraints")
	cmd.Flags().StringVar(&resultJSON, "result-json", "", "Write execution result as JSON to file path")
	cmd.Flags().StringVar(&teamID, "team", "", "Team ID or name for project access scoping (overrides config)")
	cmd.Flags().StringVar(&teamMember, "team-member", "", "Member email for team access scoping (overrides config)")

	cmd.AddCommand(newTaskCancelCmd())

	return cmd
}

// recordCLITaskStart saves the parent executions row for a `pilot task` CLI
// invocation before the runner executes, and stamps task.ExecutionID so
// runner-side execution_events/log writes (which key off Task.LogExecutionID())
// reference a real executions.id instead of falling back to the
// human-readable task ID, which has no matching row (GH-4205). GH-4243: folds
// this ad-hoc wiring into the shared ExecutionLifecycle chokepoint instead of
// hand-rolling a memory.Execution{} literal here.
func recordCLITaskStart(store *memory.Store, task *executor.Task) (execID string, err error) {
	return executor.NewExecutionLifecycle(store).Begin(task, executor.ExecStatusRunning)
}

// claimLostCLIError converts a recordCLITaskStart failure into a clean,
// user-visible "task already active" error when the failure is
// errors.Is(err, executor.ErrClaimLost) — i.e. another dispatch channel
// (poller, epic sub-issue loop, a racing `pilot task` invocation) already
// won the claim for this task (GH-4360). Returns nil for every other error,
// leaving those to the existing Warn-and-continue handling (a failed
// executions-row write shouldn't block the CLI from running the task).
//
// The returned error is deliberately a plain fmt.Errorf with no %w wrapping
// of saveErr: newTaskCmd's RunE returns it as-is, and main.go's top-level
// handler does `fmt.Fprintln(os.Stderr, err); os.Exit(1)` — a bare message
// here means that prints as one clean stderr line, not a wrapped chain or a
// stack trace.
func claimLostCLIError(taskID string, saveErr error) error {
	if !errors.Is(saveErr, executor.ErrClaimLost) {
		return nil
	}
	return fmt.Errorf("task already active: %s is already being executed by another Pilot process", taskID)
}

// recordCLITaskFinish marks the executions row created by recordCLITaskStart
// as terminal once the runner returns. Mirrors the dispatcher's post-execute
// handling (internal/executor/dispatcher.go) via the same ExecutionLifecycle
// chokepoint (GH-4243): an execution error marks the row failed, a
// non-success result classifies via executor.TerminalStatus, and success
// marks it completed with the PR/commit details in a single atomic write —
// plus, as of this chokepoint, execution metrics are now persisted for the
// CLI path too (previously only the dispatcher/epic paths did).
func recordCLITaskFinish(store *memory.Store, execID string, execErr error, result *executor.ExecutionResult, duration time.Duration) error {
	_, err := executor.NewExecutionLifecycle(store).Finish(execID, result, execErr, duration)
	return err
}

// newTaskCancelCmd implements `pilot task cancel <task-id>` (GH-4678): a real
// terminal cancel verb, routed through executor.ExecutionLifecycle.Cancel
// (see its doc comment for full semantics). This closes the gap GH-4655
// exposed — an operator hand-writing status='stalled' as a workaround, which
// the dispatcher instead reads as a "dead owner, retry me" recovery signal
// and keeps re-arming with fresh generations exempt from the repick hard
// cap, forever.
func newTaskCancelCmd() *cobra.Command {
	var projectPath string
	var reason string

	cmd := &cobra.Command{
		Use:   "cancel <task-id>",
		Short: "Cancel a task so it stops being re-picked",
		Long: `Cancel marks a task's latest execution row terminal (status=canceled) so
the dispatcher never grants it a fresh generation and the poller never
re-dispatches it.

This is NOT the same as the "stalled" status: stalled means "the owning
process died, retry this" and is deliberately re-armed with a fresh
generation. Hand-writing status='stalled' to try to stop a task (the GH-4655
incident) does the opposite of canceling it — use this command instead.

If the task's latest execution is currently RUNNING, cancel refuses rather
than killing the backend process (v1: no PID/handle is tracked anywhere to
safely stop one) — it prints the execution ID so you can investigate/stop it
manually.

For GitHub-backed tasks (GH-5139), a genuine reopen or (re-)label event on
the issue AFTER this cancel re-admits the task_id for a fresh dispatch —
merely leaving the issue open/labeled does not. For every other adapter,
cancel is permanent for this task_id; file a new issue/task to re-run.

Examples:
  pilot task cancel TASK-12345
  pilot task cancel TASK-12345 --reason "duplicate of TASK-12300"
  pilot task cancel TASK-12345 --project /path/to/project`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			taskID := args[0]

			configPath := cfgFile
			if configPath == "" {
				configPath = config.DefaultConfigPath()
			}
			cfg, err := config.Load(configPath)
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}

			if projectPath == "" {
				cwd, err := os.Getwd()
				if err != nil {
					return fmt.Errorf("failed to resolve current directory: %w", err)
				}
				projectPath = cwd
			}

			store, err := memory.NewStore(daemonLockDir(cfg))
			if err != nil {
				return fmt.Errorf("failed to open memory store: %w", err)
			}
			defer func() { _ = store.Close() }()

			return runTaskCancelCLI(store, taskID, projectPath, reason, os.Stdout)
		},
	}

	cmd.Flags().StringVarP(&projectPath, "project", "p", "", "Project path (default: current directory)")
	cmd.Flags().StringVar(&reason, "reason", "", "Operator reason recorded on the cancelled execution")

	return cmd
}

// runTaskCancelCLI is the testable core of `pilot task cancel`, factored out
// of newTaskCancelCmd's RunE the same way recordCLITaskStart/recordCLITaskFinish
// are (cli_task_execution_test.go) so it can be exercised directly against a
// real memory.Store without cobra/config plumbing.
//
// Every branch prints a message to out describing what happened (AC1: "prints
// what it did"). Only the not-found and already-terminal branches return a
// nil error — those are the "clean no-op with a useful message" regression
// criterion; the running-refusal branch returns a non-nil error (distinct
// exit code) since cancel did NOT take effect there.
func runTaskCancelCLI(store *memory.Store, taskID, projectPath, reason string, out io.Writer) error {
	exec, err := executor.NewExecutionLifecycle(store).Cancel(taskID, projectPath, reason)
	switch {
	case errors.Is(err, executor.ErrExecutionNotFound):
		_, _ = fmt.Fprintf(out, "No execution found for task %s in %s — nothing to cancel.\n", taskID, projectPath)
		return nil
	case errors.Is(err, executor.ErrExecutionRunning):
		_, _ = fmt.Fprintf(out, "Task %s is currently RUNNING (execution %s) — refusing to cancel.\n", taskID, exec.ID)
		_, _ = fmt.Fprintln(out, "Cancel does not stop a running process in this version. Locate/stop it manually (or wait for it to finish), then retry.")
		return err
	case errors.Is(err, executor.ErrExecutionAlreadyTerminal):
		_, _ = fmt.Fprintf(out, "Task %s's latest execution (%s) is already terminal (status=%s) — nothing to cancel.\n", taskID, exec.ID, exec.Status)
		return nil
	case err != nil:
		return fmt.Errorf("failed to cancel task %s: %w", taskID, err)
	}

	_, _ = fmt.Fprintf(out, "Cancelled task %s (execution %s).\n", taskID, exec.ID)
	if reason != "" {
		_, _ = fmt.Fprintf(out, "Reason: %s\n", reason)
	}
	// GH-5139: the re-arm probe (terminalCompletionChecker.tryRearmCanceled,
	// cmd/pilot/rearm_canceled.go) is wired only for the GitHub SDK poller, and
	// only fires once GitHub shows a reopen or (re-)label event AFTER this
	// cancel — not merely "the issue happens to still be open/labeled" (that
	// promise was false; see GH-5127/5129). For every other adapter, and for
	// GitHub if no such event ever lands, cancel is permanent for this task_id.
	if strings.HasPrefix(taskID, "GH-") {
		_, _ = fmt.Fprintln(out, "This task will be re-picked only if its GitHub issue is reopened or (re-)labeled with the trigger label AFTER this cancel — merely leaving it open/labeled does not re-admit it. Otherwise, file a new issue to re-run this work.")
	} else {
		_, _ = fmt.Fprintln(out, "This cancel is permanent for this task-id — re-arm via reopen/relabel is only wired for GitHub issues. To re-run this work, file a new issue/task.")
	}
	return nil
}

// killExistingTelegramBot finds and kills any running pilot process with Telegram enabled
func killExistingTelegramBot() error {
	currentPID := os.Getpid()

	// Find processes matching "pilot start" or "pilot telegram" (for backward compatibility)
	patterns := []string{"pilot start", "pilot telegram"}
	for _, pattern := range patterns {
		out, err := exec.Command("pgrep", "-f", pattern).Output()
		if err != nil {
			if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 1 {
				continue // No process found
			}
			// pgrep not available, try ps-based approach
			return killExistingBotPS(currentPID, pattern)
		}

		pids := strings.Fields(strings.TrimSpace(string(out)))
		for _, pidStr := range pids {
			var pid int
			if _, err := fmt.Sscanf(pidStr, "%d", &pid); err != nil {
				continue
			}
			if pid == currentPID {
				continue
			}
			proc, err := os.FindProcess(pid)
			if err != nil {
				continue
			}
			_ = proc.Signal(syscall.SIGTERM)
		}
	}

	return nil
}

// killExistingBotPS uses ps + grep as fallback
func killExistingBotPS(currentPID int, pattern string) error {
	out, err := exec.Command("sh", "-c", fmt.Sprintf("ps aux | grep '%s' | grep -v grep | awk '{print $2}'", pattern)).Output()
	if err != nil {
		return nil
	}

	pids := strings.Fields(strings.TrimSpace(string(out)))
	for _, pidStr := range pids {
		var pid int
		if _, err := fmt.Sscanf(pidStr, "%d", &pid); err != nil {
			continue
		}
		if pid == currentPID {
			continue
		}
		proc, err := os.FindProcess(pid)
		if err != nil {
			continue
		}
		_ = proc.Signal(syscall.SIGTERM)
	}

	return nil
}

// parseInt64 parses a string to int64
func parseInt64(s string) (int64, error) {
	var id int64
	_, err := fmt.Sscanf(s, "%d", &id)
	return id, err
}

// telegramAllowedUserIDStrings converts cfg.Adapters.Telegram.AllowedIDs
// (numeric Telegram user/chat IDs) to decimal strings, for use with
// approval.TelegramHandler.WithAllowedUsers, which compares by plain string
// equality against Approvers entries (GH-5158).
func telegramAllowedUserIDStrings(ids []int64) []string {
	if len(ids) == 0 {
		return nil
	}
	strs := make([]string, len(ids))
	for i, id := range ids {
		strs[i] = strconv.FormatInt(id, 10)
	}
	return strs
}

// stampPilotFailedWithLadder applies the pilot-failed label to issueNum and
// advances the pilot-failed-retry-N ladder in the same mutation (GH-5101),
// mirroring postTitleRejectionEscalation's GH-5077/GH-5098 pattern for the
// `pilot github run` one-shot execute path's two failure sites in
// newGitHubRunCmd (runner.Execute error, and the no-commit/no-PR outcome).
// Without this, both sites stamped a bare pilot-failed with no rung
// advance, so the ladder never progressed for issues driven through this
// CLI path — only issues failed via the poller/executor's own retry loop
// ever reached pilot-failed-retry-2/exhausted.
//
// Fetches the issue's live labels immediately before mutating: the `issue`
// read at the top of newGitHubRunCmd is stale by the time execution
// finishes, potentially long after that read. Best-effort throughout —
// failures are logged via logGitHubAPIError, never returned, matching every
// other label call at these two sites.
func stampPilotFailedWithLadder(ctx context.Context, client *github.Client, owner, repoName string, issueNum int) {
	addLabels := []string{github.LabelFailed}
	var removeLabel string

	issue, err := client.GetIssue(ctx, owner, repoName, issueNum)
	if err != nil {
		// Fail open on the ladder computation (mirrors
		// postTitleRejectionEscalation's fetchIssueState fail-open stance) —
		// still stamp pilot-failed itself, just without advancing the rung.
		logGitHubAPIError("GetIssue", owner, repoName, issueNum, err)
	} else {
		hasFailed := github.HasLabel(issue, github.LabelFailed)
		if add, remove, _ := retryladder.Advance(extractGitHubLabelNames(issue), hasFailed); add != "" {
			addLabels = append(addLabels, add)
			removeLabel = remove
		}
	}

	if err := client.AddLabels(ctx, owner, repoName, issueNum, addLabels); err != nil {
		logGitHubAPIError("AddLabels", owner, repoName, issueNum, err)
	}
	if removeLabel != "" {
		if err := client.RemoveLabel(ctx, owner, repoName, issueNum, removeLabel); err != nil {
			logGitHubAPIError("RemoveLabel", owner, repoName, issueNum, err)
		}
	}
}

func newGitHubCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "github",
		Short: "GitHub integration commands",
		Long:  `Commands for working with GitHub issues and pull requests.`,
	}

	cmd.AddCommand(newGitHubRunCmd())
	return cmd
}

func newGitHubRunCmd() *cobra.Command {
	var projectPath string
	var dryRun bool
	var verbose bool
	var repo string
	var teamID string     // GH-635: team project access scoping
	var teamMember string // GH-635: member email for access scoping

	cmd := &cobra.Command{
		Use:   "run <issue-number>",
		Short: "Run a GitHub issue as a Pilot task",
		Long: `Fetch a GitHub issue and execute it as a Pilot task.

PRs are always created to enable autopilot workflow.

Examples:
  pilot github run 8
  pilot github run 8 --repo owner/repo
  pilot github run 8 --dry-run`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			issueNum, err := parseInt64(args[0])
			if err != nil {
				return fmt.Errorf("invalid issue number: %s", args[0])
			}

			// Load config
			// Resolve config path
			configPath := cfgFile
			if configPath == "" {
				configPath = config.DefaultConfigPath()
			}

			cfg, err := loadConfigRegisteringSecrets(configPath) // GH-6266
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}

			// Apply team flag overrides (GH-635)
			applyTeamOverrides(cfg, cmd, teamID, teamMember)

			// Check GitHub is configured
			if cfg.Adapters == nil || cfg.Adapters.GitHub == nil || !cfg.Adapters.GitHub.Enabled {
				return fmt.Errorf("GitHub adapter not enabled. Run 'pilot setup' or edit ~/.pilot/config.yaml")
			}

			token := cfg.Adapters.GitHub.Token
			if token == "" {
				token = os.Getenv("GITHUB_TOKEN")
			}
			if token == "" {
				return fmt.Errorf("GitHub token not configured. Set GITHUB_TOKEN env or add to config")
			}

			// Determine repo
			if repo == "" {
				repo = cfg.Adapters.GitHub.Repo
			}
			if repo == "" {
				return fmt.Errorf("no repository specified. Use --repo owner/repo or set in config")
			}

			parts := strings.Split(repo, "/")
			if len(parts) != 2 {
				return fmt.Errorf("invalid repo format. Use owner/repo")
			}
			owner, repoName := parts[0], parts[1]

			// Resolve project path
			if projectPath == "" {
				// Try to find project by repo
				for _, p := range cfg.Projects {
					if p.GitHub != nil && p.GitHub.Owner == owner && p.GitHub.Repo == repoName {
						projectPath = p.Path
						break
					}
				}
				if projectPath == "" {
					cwd, _ := os.Getwd()
					projectPath = cwd
				}
			}

			// Fetch issue from GitHub
			client := github.NewClient(token)
			ctx := context.Background()

			fmt.Printf("▸ Fetching issue #%d from %s...\n", issueNum, repo)
			issue, err := client.GetIssue(ctx, owner, repoName, int(issueNum))
			if err != nil {
				return fmt.Errorf("failed to fetch issue: %w", err)
			}

			banner.Print()

			taskID := fmt.Sprintf("GH-%d", issueNum)
			branchName := fmt.Sprintf("pilot/%s", taskID)

			// Check for Navigator
			hasNavigator := false
			if _, err := os.Stat(projectPath + "/.agent"); err == nil {
				hasNavigator = true
			}

			fmt.Println("Pilot GitHub Task Execution")
			fmt.Println("───────────────────────────────────────")
			fmt.Printf("   Issue:     #%d\n", issue.Number)
			fmt.Printf("   Title:     %s\n", issue.Title)
			fmt.Printf("   Task ID:   %s\n", taskID)
			fmt.Printf("   Project:   %s\n", projectPath)
			fmt.Printf("   Branch:    %s\n", branchName)
			fmt.Printf("   Create PR: ✓ always enabled\n")
			if hasNavigator {
				fmt.Printf("   Navigator: ✓ enabled\n")
			}
			fmt.Println()
			fmt.Println("Issue Body:")
			fmt.Println("───────────────────────────────────────")
			if issue.Body != "" {
				fmt.Println(issue.Body)
			} else {
				fmt.Println("(no body)")
			}
			fmt.Println("───────────────────────────────────────")
			fmt.Println()

			// Build task description
			taskDesc := fmt.Sprintf("GitHub Issue #%d: %s\n\n%s", issue.Number, issue.Title, issue.Body)

			// Always create branches and PRs - required for autopilot workflow
			task := &executor.Task{
				ID:          taskID,
				Title:       issue.Title,
				Description: taskDesc,
				ProjectPath: projectPath,
				Branch:      branchName,
				Verbose:     verbose,
				CreatePR:    true,
				Labels:      extractGitHubLabelNames(issue), // GH-727: flow labels for complexity classifier
			}
			// GH-4648: mirror handler_common.go's handleIssueGeneric — stamp
			// the canary marker from the registered project config so this
			// direct-execute CLI path doesn't leak a canary-sandbox run into
			// live metrics. cfg.GetProject returns nil for an unregistered
			// path (e.g. the cwd fallback above), which correctly resolves to
			// non-canary.
			if proj := cfg.GetProject(projectPath); proj != nil {
				task.IsCanary = proj.Canary
			}

			// Dry run mode
			if dryRun {
				// GH-2286: use executor config from already-loaded cfg
				ghBackendCfg := cfg.Executor
				if ghBackendCfg == nil {
					ghBackendCfg = executor.DefaultBackendConfig()
				}
				fmt.Println("DRY RUN - showing what would execute:")
				fmt.Println()
				runner, runnerErr := executor.NewRunnerWithConfig(ghBackendCfg)
				if runnerErr != nil {
					return fmt.Errorf("failed to create runner for dry-run: %w", runnerErr)
				}
				// TASK-286 / GH-3027: harmless on the dry-run path (no gh calls).
				runner.SetRepoAllowlist(newConfigRepoAllowlist(cfg))
				prompt := runner.BuildPrompt(task, task.ProjectPath)
				fmt.Println("Prompt:")
				fmt.Println("─────────────────────────────────────")
				fmt.Println(prompt)
				fmt.Println("─────────────────────────────────────")
				return nil
			}

			// Add in-progress label
			fmt.Println("▸ Adding in-progress label...")
			if err := client.AddLabels(ctx, owner, repoName, int(issueNum), []string{"pilot-in-progress"}); err != nil {
				logGitHubAPIError("AddLabels", owner, repoName, int(issueNum), err)
			}

			// Execute the task with config (GH-956: enables worktree isolation, decomposer, model routing)
			runner, runnerErr := executor.NewRunnerWithConfig(cfg.Executor)
			if runnerErr != nil {
				return fmt.Errorf("failed to create executor runner: %w", runnerErr)
			}
			// TASK-286 / GH-3027: refuse sub-issue creation on unmanaged repos.
			runner.SetRepoAllowlist(newConfigRepoAllowlist(cfg))
			// GH-4670: post-run GitHub side-effect audit — see GH-4649 incident.
			runner.SetGithubSideEffectSearcher(executor.NewGithubSideEffectSearcher())
			runner.SetAgentTokenRepoLookup(newProjectAgentTokenRepoLookup(cfg)) // TASK-651
			installAgentReadTokenProvider(cfg)
			installDaemonGitHubCredentials(cfg)

			// GH-962: Clean up orphaned worktree directories from previous crashed executions.
			// TASK-651: a one-shot command keeps the agent workspaces; only the daemon sweeps them.
			if cfg.Executor != nil && cfg.Executor.EffectiveUseWorktree() {
				removed, freedBytes, err := executor.CleanupOrphanedWorktreesKeepAgentWorkspaces(ctx, projectPath)
				if err != nil {
					fmt.Printf("▸ Worktree cleanup error (%s)\n", err.Error())
				} else if removed > 0 {
					fmt.Printf("▸ Cleaned up %d orphaned worktrees (freed %.1f MB)\n", removed, float64(freedBytes)/(1024*1024))
				}
			}

			// Team project access checker (GH-635)
			if ghTeamCleanup := wireProjectAccessChecker(runner, cfg); ghTeamCleanup != nil {
				defer ghTeamCleanup()
				fmt.Printf("   Team:      ✓ project access scoping enabled\n")
			}

			fmt.Println()
			fmt.Println("◌ Executing task with Claude Code...")
			fmt.Println()

			result, err := runner.Execute(ctx, task)
			if err != nil {
				// Add failed label, advancing the pilot-failed-retry-N ladder
				// in the same mutation (GH-5101).
				stampPilotFailedWithLadder(ctx, client, owner, repoName, int(issueNum))
				if labelErr := client.RemoveLabel(ctx, owner, repoName, int(issueNum), "pilot-in-progress"); labelErr != nil {
					logGitHubAPIError("RemoveLabel", owner, repoName, int(issueNum), labelErr)
				}

				comment := fmt.Sprintf("❌ Pilot execution failed:\n\n```\n%s\n```", err.Error())
				if _, commentErr := client.AddComment(ctx, owner, repoName, int(issueNum), comment); commentErr != nil {
					logGitHubAPIError("AddComment", owner, repoName, int(issueNum), commentErr)
				}

				return fmt.Errorf("task execution failed: %w", err)
			}

			// Remove in-progress label
			if err := client.RemoveLabel(ctx, owner, repoName, int(issueNum), "pilot-in-progress"); err != nil {
				logGitHubAPIError("RemoveLabel", owner, repoName, int(issueNum), err)
			}

			// Validate deliverables - execution succeeded but did it produce anything?
			// GH-3053: skip for epic-parent results. The parent legitimately
			// produces no commit/PR when sub-issues handle the work; flagging
			// it as failed mislabels the issue and posts a misleading comment.
			// GH-4817 (TASK-459 Phase 3): also skip when the recorded outcome
			// already explains the absence by design (no_op/terminal-by-design)
			// — inferring failure from artifact absence alone here ignores the
			// classification runner.Execute already computed.
			if !result.IsEpic && result.CommitSHA == "" && result.PRUrl == "" && !executor.IsNoArtifactExplainedOutcome(result.Outcome) {
				// No commits and no PR - mark as failed, advancing the
				// pilot-failed-retry-N ladder in the same mutation (GH-5101).
				stampPilotFailedWithLadder(ctx, client, owner, repoName, int(issueNum))

				comment := fmt.Sprintf("⚠️ Pilot execution completed but no changes were made.\n\n**Duration:** %s\n**Branch:** `%s`\n\nNo commits or PR were created. The task may need clarification or manual intervention.",
					result.Duration, branchName)
				if _, err := client.AddComment(ctx, owner, repoName, int(issueNum), comment); err != nil {
					logGitHubAPIError("AddComment", owner, repoName, int(issueNum), err)
				}

				fmt.Println()
				fmt.Println("───────────────────────────────────────")
				fmt.Println("! Task completed but no changes made")
				fmt.Printf("   Duration: %s\n", result.Duration)
				return fmt.Errorf("execution completed but no commits or PR created")
			}

			// Success with deliverables - keep pilot-in-progress until PR merges
			// GH-1015: pilot-done is now added by autopilot controller after successful merge
			// This prevents false positives where PRs are closed without merging
			// Remove pilot-failed if present (may exist from previous failed attempt)
			_ = client.RemoveLabel(ctx, owner, repoName, int(issueNum), "pilot-failed")

			comment := buildExecutionComment(result, branchName)
			if _, err := client.AddComment(ctx, owner, repoName, int(issueNum), comment); err != nil {
				logGitHubAPIError("AddComment", owner, repoName, int(issueNum), err)
			}

			fmt.Println()
			fmt.Println("───────────────────────────────────────")
			fmt.Println("✓ Task completed successfully!")
			fmt.Printf("   Duration: %s\n", result.Duration)
			if result.PRUrl != "" {
				fmt.Printf("   PR: %s\n", result.PRUrl)
			}

			return nil
		},
	}

	cmd.Flags().StringVarP(&projectPath, "project", "p", "", "Project path")
	cmd.Flags().StringVar(&repo, "repo", "", "GitHub repository (owner/repo)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Show what would execute without running")
	cmd.Flags().BoolVarP(&verbose, "verbose", "v", false, "Verbose output")
	cmd.Flags().StringVar(&teamID, "team", "", "Team ID or name for project access scoping (overrides config)")
	cmd.Flags().StringVar(&teamMember, "team-member", "", "Member email for team access scoping (overrides config)")

	return cmd
}

// generateManualBrief generates the on-demand brief for `pilot brief`. A
// weekly brief ends now, like the scheduled one, and its structured payload is
// stored so the console sees manual runs too. Storing is best-effort.
func generateManualBrief(generator *briefs.Generator, weekly bool) (*briefs.Brief, error) {
	if !weekly {
		return generator.GenerateDaily()
	}
	brief, err := generator.GenerateWeekly()
	if err != nil {
		return nil, err
	}
	if err := generator.StoreStructured(brief.Period, brief.Kind); err != nil {
		slog.Warn("failed to store weekly brief", "error", err)
	}
	return brief, nil
}

func newBriefCmd() *cobra.Command {
	var now bool
	var weekly bool

	cmd := &cobra.Command{
		Use:   "brief",
		Short: "Generate and send daily briefs",
		Long: `Generate and optionally send daily/weekly briefs summarizing Pilot activity.

Examples:
  pilot brief           # Show scheduler status
  pilot brief --now     # Generate and send brief immediately
  pilot brief --weekly  # Generate a weekly summary`,
		RunE: func(cmd *cobra.Command, args []string) error {
			// Load config
			configPath := cfgFile
			if configPath == "" {
				configPath = config.DefaultConfigPath()
			}

			cfg, err := config.Load(configPath)
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}

			// Check if brief config exists
			briefCfg := cfg.Orchestrator.DailyBrief
			if briefCfg == nil {
				fmt.Println("✗ Brief not configured in config.yaml")
				fmt.Println()
				fmt.Println("   Add the following to your config:")
				fmt.Println()
				fmt.Println("   orchestrator:")
				fmt.Println("     daily_brief:")
				fmt.Println("       enabled: true")
				fmt.Println("       schedule: \"0 9 * * 1-5\"")
				fmt.Println("       timezone: \"America/New_York\"")
				fmt.Println("       channels:")
				fmt.Println("         - type: slack")
				fmt.Println("           channel: \"#dev-briefs\"")
				return nil
			}

			// Create memory store
			store, err := memory.NewStore(cfg.Memory.Path)
			if err != nil {
				return fmt.Errorf("failed to open memory store: %w", err)
			}
			defer func() { _ = store.Close() }()

			// Convert config to briefs.BriefConfig
			briefsConfig := &briefs.BriefConfig{
				Enabled:   briefCfg.Enabled,
				Schedule:  briefCfg.Schedule,
				Timezone:  briefCfg.Timezone,
				WeeklyDay: briefCfg.WeeklyDay,
				Content: briefs.ContentConfig{
					IncludeMetrics:     briefCfg.Content.IncludeMetrics,
					IncludeErrors:      briefCfg.Content.IncludeErrors,
					MaxItemsPerSection: briefCfg.Content.MaxItemsPerSection,
				},
				Filters: briefs.FilterConfig{
					Projects: briefCfg.Filters.Projects,
				},
			}

			// Convert channels
			for _, ch := range briefCfg.Channels {
				briefsConfig.Channels = append(briefsConfig.Channels, briefs.ChannelConfig{
					Type:       ch.Type,
					Channel:    ch.Channel,
					Recipients: ch.Recipients,
				})
			}

			// Create generator
			generator := briefs.NewGenerator(store, briefsConfig)

			// If --now flag, generate and optionally deliver
			if now || weekly {
				fmt.Println("Generating Brief")
				fmt.Println("───────────────────────────────────────")

				brief, err := generateManualBrief(generator, weekly)
				if err != nil {
					return fmt.Errorf("failed to generate brief: %w", err)
				}

				// Format as plain text for display
				formatter := briefs.NewPlainTextFormatter()
				text, err := formatter.Format(brief)
				if err != nil {
					return fmt.Errorf("failed to format brief: %w", err)
				}

				fmt.Println()
				fmt.Println(text)

				// If channels configured, ask to deliver
				if len(briefsConfig.Channels) > 0 {
					fmt.Println("───────────────────────────────────────")
					fmt.Printf("▸ Deliver to %d configured channel(s)? [y/N]: ", len(briefsConfig.Channels))

					var input string
					_, _ = fmt.Scanln(&input)

					if strings.ToLower(input) == "y" {
						// Create delivery service
						var deliveryOpts []briefs.DeliveryOption

						// Add Slack client if configured
						if cfg.Adapters.Slack != nil && cfg.Adapters.Slack.Enabled {
							slackClient := slack.NewClient(cfg.Adapters.Slack.BotToken)
							deliveryOpts = append(deliveryOpts, briefs.WithSlackClient(slackClient))
						}

						// Add Telegram sender if configured
						if cfg.Adapters.Telegram != nil && cfg.Adapters.Telegram.Enabled {
							tgClient := telegram.NewClient(cfg.Adapters.Telegram.BotToken)
							deliveryOpts = append(deliveryOpts, briefs.WithTelegramSender(&telegramBriefAdapter{client: tgClient, messageThreadID: cfg.Adapters.Telegram.MessageThreadID}))
						}

						deliveryOpts = append(deliveryOpts, briefs.WithLogger(slog.Default()))

						delivery := briefs.NewDeliveryService(briefsConfig, deliveryOpts...)
						results := delivery.DeliverAll(context.Background(), brief)

						fmt.Println()
						for _, result := range results {
							if result.Success {
								fmt.Printf("   ✓ %s delivered\n", result.Channel)
							} else {
								fmt.Printf("   ✗ %s failed: %v\n", result.Channel, result.Error)
							}
						}
					}
				}

				return nil
			}

			// Default: show status
			fmt.Println("Brief Scheduler Status")
			fmt.Println("───────────────────────────────────────")
			fmt.Printf("   Enabled:  %v\n", briefCfg.Enabled)
			fmt.Printf("   Schedule: %s\n", briefCfg.Schedule)
			fmt.Printf("   Timezone: %s\n", briefCfg.Timezone)
			fmt.Println()

			fmt.Println("Channels:")
			if len(briefCfg.Channels) == 0 {
				fmt.Println("   (none configured)")
			} else {
				for _, ch := range briefCfg.Channels {
					fmt.Printf("   • %s: %s\n", ch.Type, ch.Channel)
				}
			}
			fmt.Println()

			if !briefCfg.Enabled {
				fmt.Println("Briefs are disabled. Enable in config:")
				fmt.Println("   orchestrator.daily_brief.enabled: true")
			} else {
				fmt.Println("Run 'pilot brief --now' to generate immediately")
			}

			return nil
		},
	}

	cmd.Flags().BoolVar(&now, "now", false, "Generate and send brief immediately")
	cmd.Flags().BoolVar(&weekly, "weekly", false, "Generate weekly summary instead of daily")

	return cmd
}

func newPatternsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "patterns",
		Short: "Manage cross-project patterns",
		Long:  `View, search, and manage learned patterns across projects.`,
	}

	cmd.AddCommand(
		newPatternsListCmd(),
		newPatternsSearchCmd(),
		newPatternsStatsCmd(),
		newPatternsApplyCmd(),
		newPatternsIgnoreCmd(),
	)

	return cmd
}

func newPatternsListCmd() *cobra.Command {
	var (
		limit       int
		minConf     float64
		patternType string
		showAnti    bool
	)

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List learned patterns",
		RunE: func(cmd *cobra.Command, args []string) error {
			// Load config
			configPath := cfgFile
			if configPath == "" {
				configPath = config.DefaultConfigPath()
			}

			cfg, err := config.Load(configPath)
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}

			// Open store
			store, err := memory.NewStore(cfg.Memory.Path)
			if err != nil {
				return fmt.Errorf("failed to open memory store: %w", err)
			}
			defer func() { _ = store.Close() }()

			// Query patterns
			ctx := context.Background()
			queryService := memory.NewPatternQueryService(store)

			query := &memory.PatternQuery{
				MaxResults:    limit,
				MinConfidence: minConf,
				IncludeAnti:   showAnti,
			}

			if patternType != "" {
				query.Types = []string{patternType}
			}

			result, err := queryService.Query(ctx, query)
			if err != nil {
				return fmt.Errorf("query failed: %w", err)
			}

			if len(result.Patterns) == 0 {
				fmt.Println("No patterns found.")
				return nil
			}

			fmt.Printf("Found %d patterns (showing %d):\n\n", result.TotalMatches, len(result.Patterns))

			for _, p := range result.Patterns {
				icon := "▸"
				if p.IsAntiPattern {
					icon = "!"
				}
				fmt.Printf("%s %s (%.0f%% confidence)\n", icon, p.Title, p.Confidence*100)
				fmt.Printf("   Type: %s | Uses: %d | Scope: %s\n", p.Type, p.Occurrences, p.Scope)
				if p.Description != "" {
					desc := p.Description
					if len(desc) > 80 {
						desc = desc[:77] + "..."
					}
					fmt.Printf("   %s\n", desc)
				}
				fmt.Println()
			}

			return nil
		},
	}

	cmd.Flags().IntVar(&limit, "limit", 20, "Maximum patterns to show")
	cmd.Flags().Float64Var(&minConf, "min-confidence", 0.5, "Minimum confidence threshold")
	cmd.Flags().StringVar(&patternType, "type", "", "Filter by type (code, structure, workflow, error, naming)")
	cmd.Flags().BoolVar(&showAnti, "anti", false, "Include anti-patterns")

	return cmd
}

func newPatternsSearchCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "search [query]",
		Short: "Search patterns by keyword",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			query := args[0]

			// Load config
			configPath := cfgFile
			if configPath == "" {
				configPath = config.DefaultConfigPath()
			}

			cfg, err := config.Load(configPath)
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}

			// Open store
			store, err := memory.NewStore(cfg.Memory.Path)
			if err != nil {
				return fmt.Errorf("failed to open memory store: %w", err)
			}
			defer func() { _ = store.Close() }()

			// Search patterns
			patterns, err := store.SearchCrossPatterns(query, 20)
			if err != nil {
				return fmt.Errorf("search failed: %w", err)
			}

			if len(patterns) == 0 {
				fmt.Printf("No patterns found matching '%s'\n", query)
				return nil
			}

			fmt.Printf("Found %d patterns matching '%s':\n\n", len(patterns), query)

			for _, p := range patterns {
				icon := "▸"
				if p.IsAntiPattern {
					icon = "!"
				}
				fmt.Printf("%s %s (%.0f%%)\n", icon, p.Title, p.Confidence*100)
				if p.Context != "" {
					fmt.Printf("   Context: %s\n", p.Context)
				}
				fmt.Printf("   %s\n\n", p.Description)
			}

			return nil
		},
	}

	return cmd
}

func newPatternsStatsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "stats",
		Short: "Show pattern statistics",
		RunE: func(cmd *cobra.Command, args []string) error {
			// Load config
			configPath := cfgFile
			if configPath == "" {
				configPath = config.DefaultConfigPath()
			}

			cfg, err := config.Load(configPath)
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}

			// Open store
			store, err := memory.NewStore(cfg.Memory.Path)
			if err != nil {
				return fmt.Errorf("failed to open memory store: %w", err)
			}
			defer func() { _ = store.Close() }()

			// Get stats
			stats, err := store.GetCrossPatternStats()
			if err != nil {
				return fmt.Errorf("failed to get stats: %w", err)
			}

			fmt.Println("Cross-Project Pattern Statistics")
			fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
			fmt.Printf("Total Patterns:     %d\n", stats.TotalPatterns)
			fmt.Printf("  ├─ Patterns:      %d\n", stats.Patterns)
			fmt.Printf("  └─ Anti-Patterns: %d\n", stats.AntiPatterns)
			fmt.Printf("Avg Confidence:     %.1f%%\n", stats.AvgConfidence*100)
			fmt.Printf("Total Occurrences:  %d\n", stats.TotalOccurrences)
			fmt.Printf("Projects Using:     %d\n", stats.ProjectCount)
			fmt.Println()

			if len(stats.ByType) > 0 {
				fmt.Println("By Type:")
				for pType, count := range stats.ByType {
					fmt.Printf("  %s: %d\n", pType, count)
				}
			}

			return nil
		},
	}

	return cmd
}

func newPatternsApplyCmd() *cobra.Command {
	var projectPath string

	cmd := &cobra.Command{
		Use:   "apply <pattern-id>",
		Short: "Apply a pattern to a project",
		Long:  `Link a pattern to a project so it will be considered during task execution.`,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			patternID := args[0]

			// Resolve project path
			if projectPath == "" {
				cwd, err := os.Getwd()
				if err != nil {
					return fmt.Errorf("failed to get current directory: %w", err)
				}
				projectPath = cwd
			}

			// Load config
			configPath := cfgFile
			if configPath == "" {
				configPath = config.DefaultConfigPath()
			}

			cfg, err := config.Load(configPath)
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}

			// Open store
			store, err := memory.NewStore(cfg.Memory.Path)
			if err != nil {
				return fmt.Errorf("failed to open memory store: %w", err)
			}
			defer func() { _ = store.Close() }()

			// Verify pattern exists
			pattern, err := store.GetCrossPattern(patternID)
			if err != nil {
				return fmt.Errorf("pattern not found: %w", err)
			}

			// Link pattern to project
			if err := store.LinkPatternToProject(patternID, projectPath); err != nil {
				return fmt.Errorf("failed to apply pattern: %w", err)
			}

			fmt.Printf("✓ Applied pattern to project:\n")
			fmt.Printf("   Pattern: %s\n", pattern.Title)
			fmt.Printf("   Type:    %s\n", pattern.Type)
			fmt.Printf("   Project: %s\n", shortenPath(projectPath))

			return nil
		},
	}

	cmd.Flags().StringVarP(&projectPath, "project", "p", "", "Project path (default: current directory)")

	return cmd
}

func newPatternsIgnoreCmd() *cobra.Command {
	var (
		projectPath string
		global      bool
	)

	cmd := &cobra.Command{
		Use:   "ignore <pattern-id>",
		Short: "Ignore a pattern",
		Long: `Mark a pattern as ignored. By default, ignores for the current project only.
Use --global to ignore across all projects (deletes the pattern).`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			patternID := args[0]

			// Load config
			configPath := cfgFile
			if configPath == "" {
				configPath = config.DefaultConfigPath()
			}

			cfg, err := config.Load(configPath)
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}

			// Open store
			store, err := memory.NewStore(cfg.Memory.Path)
			if err != nil {
				return fmt.Errorf("failed to open memory store: %w", err)
			}
			defer func() { _ = store.Close() }()

			// Verify pattern exists
			pattern, err := store.GetCrossPattern(patternID)
			if err != nil {
				return fmt.Errorf("pattern not found: %w", err)
			}

			if global {
				// Delete the pattern entirely
				if err := store.DeleteCrossPattern(patternID); err != nil {
					return fmt.Errorf("failed to delete pattern: %w", err)
				}
				fmt.Printf("✓ Deleted pattern globally:\n")
				fmt.Printf("   Pattern: %s\n", pattern.Title)
				fmt.Printf("   Type:    %s\n", pattern.Type)
			} else {
				// Record negative feedback for this project
				if projectPath == "" {
					cwd, err := os.Getwd()
					if err != nil {
						return fmt.Errorf("failed to get current directory: %w", err)
					}
					projectPath = cwd
				}

				feedback := &memory.PatternFeedback{
					PatternID:       patternID,
					ProjectPath:     projectPath,
					Outcome:         "ignored",
					ConfidenceDelta: -0.1, // Reduce confidence for ignored patterns
				}
				if err := store.RecordPatternFeedback(feedback); err != nil {
					return fmt.Errorf("failed to record ignore: %w", err)
				}
				fmt.Printf("✓ Ignored pattern for project:\n")
				fmt.Printf("   Pattern: %s\n", pattern.Title)
				fmt.Printf("   Project: %s\n", shortenPath(projectPath))
			}

			return nil
		},
	}

	cmd.Flags().StringVarP(&projectPath, "project", "p", "", "Project path (default: current directory)")
	cmd.Flags().BoolVar(&global, "global", false, "Ignore globally (deletes the pattern)")

	return cmd
}

// Replay commands (TASK-21)

func newReplayCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "replay",
		Short: "Replay and debug execution recordings",
		Long:  `View, replay, and analyze execution recordings for debugging and improvement.`,
	}

	cmd.AddCommand(
		newReplayListCmd(),
		newReplayShowCmd(),
		newReplayPlayCmd(),
		newReplayAnalyzeCmd(),
		newReplayExportCmd(),
		newReplayDeleteCmd(),
	)

	return cmd
}

func newReplayListCmd() *cobra.Command {
	var (
		limit   int
		project string
		status  string
	)

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List execution recordings",
		RunE: func(cmd *cobra.Command, args []string) error {
			recordingsPath := replay.DefaultRecordingsPath()

			filter := &replay.RecordingFilter{
				Limit:       limit,
				ProjectPath: project,
				Status:      status,
			}

			recordings, err := replay.ListRecordings(recordingsPath, filter)
			if err != nil {
				return fmt.Errorf("failed to list recordings: %w", err)
			}

			if len(recordings) == 0 {
				fmt.Println("No recordings found.")
				fmt.Println()
				fmt.Println("Recordings are created automatically when you run tasks.")
				return nil
			}

			fmt.Println("Execution Recordings")
			fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
			fmt.Println()

			for _, rec := range recordings {
				statusIcon := "✓"
				switch rec.Status {
				case "failed":
					statusIcon = "✗"
				case "cancelled":
					statusIcon = "!"
				}

				fmt.Printf("%s %s\n", statusIcon, rec.ID)
				fmt.Printf("   Task:     %s\n", rec.TaskID)
				fmt.Printf("   Duration: %s | Events: %d\n", rec.Duration.Round(time.Second), rec.EventCount)
				fmt.Printf("   Started:  %s\n", rec.StartTime.Format("2006-01-02 15:04:05"))
				fmt.Println()
			}

			fmt.Printf("Showing %d recording(s)\n", len(recordings))
			fmt.Println()
			fmt.Println("Use 'pilot replay show <id>' for details")
			fmt.Println("   Use 'pilot replay play <id>' to replay")

			return nil
		},
	}

	cmd.Flags().IntVar(&limit, "limit", 10, "Maximum recordings to show")
	cmd.Flags().StringVar(&project, "project", "", "Filter by project path")
	cmd.Flags().StringVar(&status, "status", "", "Filter by status (completed, failed, cancelled)")

	return cmd
}

func newReplayShowCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "show <recording-id>",
		Short: "Show recording details",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			recordingID := args[0]
			recordingsPath := replay.DefaultRecordingsPath()

			recording, err := replay.LoadRecording(recordingsPath, recordingID)
			if err != nil {
				return fmt.Errorf("failed to load recording: %w", err)
			}

			fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
			fmt.Printf("RECORDING: %s\n", recording.ID)
			fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
			fmt.Println()

			statusIcon := "✓"
			switch recording.Status {
			case "failed":
				statusIcon = "✗"
			case "cancelled":
				statusIcon = "!"
			}

			fmt.Printf("Status:   %s %s\n", statusIcon, recording.Status)
			fmt.Printf("Task:     %s\n", recording.TaskID)
			fmt.Printf("Project:  %s\n", recording.ProjectPath)
			fmt.Printf("Duration: %s\n", recording.Duration.Round(time.Second))
			fmt.Printf("Events:   %d\n", recording.EventCount)
			fmt.Printf("Started:  %s\n", recording.StartTime.Format("2006-01-02 15:04:05"))
			fmt.Printf("Ended:    %s\n", recording.EndTime.Format("2006-01-02 15:04:05"))
			fmt.Println()

			if recording.Metadata != nil {
				fmt.Println("METADATA")
				fmt.Println("───────────────────────────────────────")
				if recording.Metadata.Branch != "" {
					fmt.Printf("  Branch:    %s\n", recording.Metadata.Branch)
				}
				if recording.Metadata.CommitSHA != "" {
					fmt.Printf("  Commit:    %s\n", recording.Metadata.CommitSHA)
				}
				if recording.Metadata.PRUrl != "" {
					fmt.Printf("  PR:        %s\n", recording.Metadata.PRUrl)
				}
				if recording.Metadata.ModelName != "" {
					fmt.Printf("  Model:     %s\n", recording.Metadata.ModelName)
				}
				fmt.Printf("  Navigator: %v\n", recording.Metadata.HasNavigator)
				fmt.Println()
			}

			if recording.TokenUsage != nil {
				fmt.Println("TOKEN USAGE")
				fmt.Println("───────────────────────────────────────")
				fmt.Printf("  Input:    %d tokens\n", recording.TokenUsage.InputTokens)
				fmt.Printf("  Output:   %d tokens\n", recording.TokenUsage.OutputTokens)
				fmt.Printf("  Total:    %d tokens\n", recording.TokenUsage.TotalTokens)
				fmt.Printf("  Cost:     $%.4f\n", recording.TokenUsage.EstimatedCostUSD)
				fmt.Println()
			}

			if len(recording.PhaseTimings) > 0 {
				fmt.Println("PHASE TIMINGS")
				fmt.Println("───────────────────────────────────────")
				for _, pt := range recording.PhaseTimings {
					pct := float64(pt.Duration) / float64(recording.Duration) * 100
					fmt.Printf("  %-12s %8s (%5.1f%%)\n", pt.Phase+":", pt.Duration.Round(time.Second), pct)
				}
				fmt.Println()
			}

			fmt.Println("FILES")
			fmt.Println("───────────────────────────────────────")
			fmt.Printf("  Stream:   %s\n", recording.StreamPath)
			fmt.Printf("  Summary:  %s\n", recording.SummaryPath)
			fmt.Println()

			fmt.Println("Use 'pilot replay play " + recording.ID + "' to replay")
			fmt.Println("   Use 'pilot replay analyze " + recording.ID + "' for detailed analysis")

			return nil
		},
	}

	return cmd
}

func newReplayPlayCmd() *cobra.Command {
	var (
		startAt     int
		stopAt      int
		verbose     bool
		interactive bool
		speed       float64
		filterTools bool
		filterText  bool
		filterAll   bool
	)

	cmd := &cobra.Command{
		Use:   "play <recording-id>",
		Short: "Replay an execution recording",
		Long: `Replay an execution recording with an interactive TUI viewer.

The interactive viewer supports:
  - Play/pause with spacebar
  - Speed control (1-4 keys for 0.5x, 1x, 2x, 4x)
  - Event filtering (t=tools, x=text, r=results, s=system, e=errors)
  - Navigation with arrow keys or j/k
  - Jump to start (g) or end (G)

Examples:
  pilot replay play TG-1234567890              # Interactive viewer
  pilot replay play TG-1234567890 --no-tui     # Simple output mode
  pilot replay play TG-1234567890 --start 50   # Start from event 50
  pilot replay play TG-1234567890 --verbose    # Show all details`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			recordingID := args[0]
			recordingsPath := replay.DefaultRecordingsPath()

			recording, err := replay.LoadRecording(recordingsPath, recordingID)
			if err != nil {
				return fmt.Errorf("failed to load recording: %w", err)
			}

			// Use interactive viewer by default if terminal supports it
			if interactive && replay.CheckTerminalSupport() {
				filter := replay.DefaultEventFilter()
				if filterTools && !filterAll {
					filter = replay.EventFilter{ShowTools: true}
				}
				if filterText && !filterAll {
					filter.ShowText = true
				}

				return replay.RunViewerWithOptions(recording, startAt, filter)
			}

			// Fallback to simple output mode
			options := &replay.ReplayOptions{
				StartAt:     startAt,
				StopAt:      stopAt,
				Speed:       speed,
				ShowTools:   true,
				ShowText:    true,
				ShowResults: verbose,
				Verbose:     verbose,
			}

			player, err := replay.NewPlayer(recording, options)
			if err != nil {
				return fmt.Errorf("failed to create player: %w", err)
			}

			fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
			fmt.Printf("▸ REPLAYING: %s\n", recording.ID)
			fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
			fmt.Printf("Task: %s | Events: %d | Duration: %s\n",
				recording.TaskID, recording.EventCount, recording.Duration.Round(time.Second))
			if speed > 0 {
				fmt.Printf("Speed: %.1fx\n", speed)
			}
			fmt.Println()

			// Play with callback
			player.OnEvent(func(event *replay.StreamEvent, index, total int) error {
				formatted := replay.FormatEvent(event, verbose)
				fmt.Printf("[%d/%d] %s\n", index+1, total, formatted)
				return nil
			})

			ctx := context.Background()
			if err := player.Play(ctx); err != nil {
				return fmt.Errorf("replay failed: %w", err)
			}

			fmt.Println()
			fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
			fmt.Println("✓ REPLAY COMPLETE")
			fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")

			return nil
		},
	}

	cmd.Flags().IntVar(&startAt, "start", 0, "Start from event sequence number")
	cmd.Flags().IntVar(&stopAt, "stop", 0, "Stop at event sequence number (0 = end)")
	cmd.Flags().BoolVarP(&verbose, "verbose", "v", false, "Show all event details")
	cmd.Flags().BoolVar(&interactive, "tui", true, "Use interactive TUI viewer")
	cmd.Flags().Float64Var(&speed, "speed", 0, "Playback speed (0 = instant, 1 = real-time, 2 = 2x, etc)")
	cmd.Flags().BoolVar(&filterTools, "tools-only", false, "Show only tool calls")
	cmd.Flags().BoolVar(&filterText, "text-only", false, "Show only text events")
	cmd.Flags().BoolVar(&filterAll, "all", true, "Show all event types")

	return cmd
}

func newReplayAnalyzeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "analyze <recording-id>",
		Short: "Analyze an execution recording",
		Long:  `Generate detailed analysis of token usage, phase timing, tool usage, and errors.`,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			recordingID := args[0]
			recordingsPath := replay.DefaultRecordingsPath()

			recording, err := replay.LoadRecording(recordingsPath, recordingID)
			if err != nil {
				return fmt.Errorf("failed to load recording: %w", err)
			}

			analyzer, err := replay.NewAnalyzer(recording)
			if err != nil {
				return fmt.Errorf("failed to create analyzer: %w", err)
			}

			report, err := analyzer.Analyze()
			if err != nil {
				return fmt.Errorf("analysis failed: %w", err)
			}

			fmt.Print(replay.FormatReport(report))

			return nil
		},
	}

	return cmd
}

func newReplayExportCmd() *cobra.Command {
	var (
		format       string
		output       string
		withAnalysis bool
	)

	cmd := &cobra.Command{
		Use:   "export <recording-id>",
		Short: "Export a recording for sharing",
		Long: `Export a recording to HTML, JSON, or Markdown format.

HTML reports include visual charts for phase timing, token breakdown,
and tool usage when --with-analysis is enabled.

Examples:
  pilot replay export TG-1234567890                    # Basic HTML
  pilot replay export TG-1234567890 --with-analysis    # Full report with charts
  pilot replay export TG-1234567890 --format json
  pilot replay export TG-1234567890 --format markdown
  pilot replay export TG-1234567890 --output report.html`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			recordingID := args[0]
			recordingsPath := replay.DefaultRecordingsPath()

			recording, err := replay.LoadRecording(recordingsPath, recordingID)
			if err != nil {
				return fmt.Errorf("failed to load recording: %w", err)
			}

			events, err := replay.LoadStreamEvents(recording)
			if err != nil {
				return fmt.Errorf("failed to load events: %w", err)
			}

			// Generate analysis if requested
			var report *replay.AnalysisReport
			if withAnalysis || format == "markdown" {
				analyzer, err := replay.NewAnalyzer(recording)
				if err != nil {
					return fmt.Errorf("failed to create analyzer: %w", err)
				}
				report, err = analyzer.Analyze()
				if err != nil {
					return fmt.Errorf("analysis failed: %w", err)
				}
			}

			var content []byte
			var ext string

			switch format {
			case "html":
				ext = "html"
				if withAnalysis && report != nil {
					html, err := replay.ExportHTMLReport(recording, events, report)
					if err != nil {
						return fmt.Errorf("failed to export HTML report: %w", err)
					}
					content = []byte(html)
				} else {
					html, err := replay.ExportToHTML(recording, events)
					if err != nil {
						return fmt.Errorf("failed to export HTML: %w", err)
					}
					content = []byte(html)
				}
			case "json":
				ext = "json"
				content, err = replay.ExportToJSON(recording, events)
				if err != nil {
					return fmt.Errorf("failed to export JSON: %w", err)
				}
			case "markdown", "md":
				ext = "md"
				md, err := replay.ExportToMarkdown(recording, events, report)
				if err != nil {
					return fmt.Errorf("failed to export Markdown: %w", err)
				}
				content = []byte(md)
			default:
				return fmt.Errorf("unsupported format: %s (use html, json, or markdown)", format)
			}

			// Determine output path
			if output == "" {
				output = fmt.Sprintf("%s.%s", recordingID, ext)
			}

			if err := os.WriteFile(output, content, 0644); err != nil {
				return fmt.Errorf("failed to write file: %w", err)
			}

			fmt.Printf("✓ Exported to: %s\n", output)
			fmt.Printf("   Format: %s | Size: %d bytes\n", format, len(content))
			if withAnalysis {
				fmt.Println("   Analysis: ✓ included")
			}

			return nil
		},
	}

	cmd.Flags().StringVar(&format, "format", "html", "Export format (html, json, markdown)")
	cmd.Flags().StringVarP(&output, "output", "o", "", "Output file path")
	cmd.Flags().BoolVar(&withAnalysis, "with-analysis", false, "Include detailed analysis in export")

	return cmd
}

func newReplayDeleteCmd() *cobra.Command {
	var force bool

	cmd := &cobra.Command{
		Use:   "delete <recording-id>",
		Short: "Delete a recording",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			recordingID := args[0]
			recordingsPath := replay.DefaultRecordingsPath()

			// Verify recording exists
			_, err := replay.LoadRecording(recordingsPath, recordingID)
			if err != nil {
				return fmt.Errorf("recording not found: %w", err)
			}

			if !force {
				fmt.Printf("Delete recording %s? [y/N]: ", recordingID)
				var input string
				_, _ = fmt.Scanln(&input)
				if strings.ToLower(input) != "y" {
					fmt.Println("Cancelled.")
					return nil
				}
			}

			if err := replay.DeleteRecording(recordingsPath, recordingID); err != nil {
				return fmt.Errorf("failed to delete: %w", err)
			}

			fmt.Printf("✓ Deleted recording: %s\n", recordingID)
			return nil
		},
	}

	cmd.Flags().BoolVarP(&force, "force", "f", false, "Delete without confirmation")

	return cmd
}

// checkForUpdates checks for new versions in the background
func checkForUpdates() {
	if quietMode {
		return
	}

	upgrader, err := upgrade.NewUpgrader(version)
	if err != nil {
		return // Silently fail
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	info, err := upgrader.CheckVersion(ctx)
	if err != nil {
		return // Silently fail
	}

	if info.UpdateAvail {
		fmt.Println()
		fmt.Printf("↑ Update available: %s → %s\n", info.Current, info.Latest)
		fmt.Println("   Run 'pilot upgrade' to install")
		fmt.Println()
	}
}

// scopedProjectPath maps the --dashboard-scope flag value to the project path
// used for metrics filtering. "all" returns "" (no filter); anything else
// (including the default "project" and the empty string) returns projectPath.
func scopedProjectPath(scope, projectPath string) string {
	if scope == "all" {
		return ""
	}
	return projectPath
}

// runDashboardMode runs the TUI dashboard with live task updates
func runDashboardMode(p *pilot.Pilot, cfg *config.Config, gwProgram *tea.Program, gwMonitor *executor.Monitor, gwRunner *executor.Runner, gwStore *memory.Store, projectPath string) error {
	// Suppress slog output to prevent corrupting TUI display (GH-164)
	logging.Suppress()
	p.SuppressProgressLogs(true)

	// GH-2291: Use the pre-built gateway program when adapter pollers are active.
	// gwProgram has the richer model (store, autopilot, project path) and is already
	// referenced by handler_common.go's deps.Program for task start/complete log sends.
	// When no adapter pollers are active, create a basic program for pure webhook mode.
	program := gwProgram
	if program == nil {
		model := dashboard.NewModel(version)
		program = tea.NewProgram(model, tea.WithAltScreen())
	}

	// Set up event bridge: poll task states and send to dashboard
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// GH-2291: collectTasks merges task states from adapter pollers (gwMonitor)
	// and gateway webhook tasks (p.GetTaskStates()) into a single view.
	// GH-4490 subtask 4: reconciles both sources against the executions table
	// first — see collectDashboardTasks.
	collectTasks := func() []dashboard.TaskDisplay {
		return collectDashboardTasks(p, gwMonitor, gwStore, projectPath)
	}

	// GH-2291: Wire adapter poller runner progress/token callbacks to the dashboard.
	// These callbacks also update gwMonitor so collectTasks() returns current data.
	if gwRunner != nil && gwMonitor != nil {
		var gwLastUpdate time.Time
		var gwMu sync.Mutex
		gwRunner.AddProgressCallback("dashboard", func(taskID, phase string, progress int, message string) {
			gwMonitor.UpdateProgress(taskID, phase, progress, message)

			gwMu.Lock()
			if time.Since(gwLastUpdate) < 200*time.Millisecond {
				gwMu.Unlock()
				return // Skip — periodic ticker will catch it
			}
			gwLastUpdate = time.Now()
			gwMu.Unlock()

			tasks := collectTasks()
			program.Send(dashboard.UpdateTasks(tasks)())
			logMsg := fmt.Sprintf("[%s] %s: %s (%d%%)", taskID, phase, message, progress)
			program.Send(dashboard.AddLog(logMsg)())
		})

		gwRunner.AddTokenCallback("dashboard", func(taskID string, inputTokens, outputTokens int64, modelName string) {
			program.Send(dashboard.UpdateTokens(int(inputTokens), int(outputTokens), modelName)())
		})
	}

	// Register progress callback on Pilot's orchestrator (gateway webhook tasks)
	// GH-1220: Throttle progress callbacks to 200ms to prevent message flooding
	var lastDashboardUpdate time.Time
	var dashboardMu sync.Mutex
	p.OnProgress(func(taskID, phase string, progress int, message string) {
		dashboardMu.Lock()
		if time.Since(lastDashboardUpdate) < 200*time.Millisecond {
			dashboardMu.Unlock()
			return // Skip — periodic ticker will catch it
		}
		lastDashboardUpdate = time.Now()
		dashboardMu.Unlock()

		tasks := collectTasks()
		program.Send(dashboard.UpdateTasks(tasks)())

		logMsg := fmt.Sprintf("[%s] %s: %s (%d%%)", taskID, phase, message, progress)
		program.Send(dashboard.AddLog(logMsg)())
	})

	// Register token usage callback for dashboard updates (GH-156 fix)
	p.OnToken("dashboard", func(taskID string, inputTokens, outputTokens int64, modelName string) {
		program.Send(dashboard.UpdateTokens(int(inputTokens), int(outputTokens), modelName)())
	})

	// Periodic refresh to catch any missed updates
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				tasks := collectTasks()
				program.Send(dashboard.UpdateTasks(tasks)())
			}
		}
	}()

	// Handle signals for graceful shutdown
	go func() {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		<-sigCh
		cancel()
		program.Send(tea.Quit())
	}()

	// Add startup log AFTER program starts (GH-351: Send blocks if called before Run)
	gatewayURL := fmt.Sprintf("http://%s:%d", cfg.Gateway.Host, cfg.Gateway.Port)
	go func() {
		time.Sleep(100 * time.Millisecond) // Wait for program.Run() to start
		program.Send(dashboard.AddLog(fmt.Sprintf("● pilot %s started · gateway %s", version, gatewayURL))())
	}()

	// Run TUI (blocks until quit)
	_, err := program.Run()
	if err != nil {
		return fmt.Errorf("dashboard error: %w", err)
	}

	// Clean shutdown
	return p.Stop()
}

// collectDashboardTasks merges task states from adapter pollers (gwMonitor)
// and gateway webhook tasks (p.GetTaskStates()) into a single deduplicated
// view (convertTaskStatesToDisplay dedupes by task ID), optionally filtered
// to projectPath.
//
// GH-4490 subtask 4: reconciles both sources against the executions table
// (source of truth) before reading them. This dashboard mode has its own
// merge/ticker path independent of runPollingMode's (cmd/pilot/main.go,
// subtask 1) — without this reconcile step here too, a card (and the header
// running-count derived from the same m.tasks) would still show stale
// "running" after a no-commit failure or an externally closed PR, same bug
// class, different call site.
func collectDashboardTasks(p *pilot.Pilot, gwMonitor *executor.Monitor, gwStore *memory.Store, projectPath string) []dashboard.TaskDisplay {
	if gwMonitor != nil && gwStore != nil {
		if reconcileErr := gwMonitor.ReconcileWithStore(gwStore); reconcileErr != nil {
			logging.WithComponent("dashboard").Warn("failed to reconcile gateway monitor with store", slog.Any("error", reconcileErr))
		}
	}
	if reconcileErr := p.ReconcileTaskStatesWithStore(); reconcileErr != nil {
		logging.WithComponent("dashboard").Warn("failed to reconcile pilot task states with store", slog.Any("error", reconcileErr))
	}

	var allStates []*executor.TaskState
	if gwMonitor != nil {
		allStates = append(allStates, gwMonitor.GetAll()...)
	}
	allStates = append(allStates, p.GetTaskStates()...)
	if projectPath != "" {
		filtered := allStates[:0]
		for _, s := range allStates {
			if s.ProjectPath == projectPath {
				filtered = append(filtered, s)
			}
		}
		allStates = filtered
	}
	return convertTaskStatesToDisplay(allStates)
}

// convertTaskStatesToDisplay converts executor TaskStates to dashboard TaskDisplay format.
// Maps all 5 states: done, running, queued, pending, failed for state-aware dashboard rendering.
// GH-1220: Added deduplication safety net to prevent duplicate tasks in rendering.
//
// TASK-420/GH-4537: this is the ONE place a executor.TaskStatus becomes a
// dashboard.QueueStatus — every one of the five UpdateTasks call sites
// (cmd/pilot/main.go, cmd/pilot/commands.go) funnels through here, so there
// is a single closed mapping, not five independently-typed strings. Callers
// are responsible for reconciling the TaskState against the executions table
// (Monitor.ReconcileWithStore) before calling this — the ledger, not the
// in-memory TaskStatus, is what's authoritative for done-vs-running.
func convertTaskStatesToDisplay(states []*executor.TaskState) []dashboard.TaskDisplay {
	seen := make(map[string]bool)
	var displays []dashboard.TaskDisplay
	for _, state := range states {
		// GH-1220: Skip duplicate task IDs to prevent duplicate panels
		if seen[state.ID] {
			continue
		}
		seen[state.ID] = true

		var status dashboard.QueueStatus
		switch state.Status {
		case executor.StatusRunning:
			status = dashboard.QueueStatusRunning
		case executor.StatusQueued:
			status = dashboard.QueueStatusQueued
		case executor.StatusCompleted:
			status = dashboard.QueueStatusDone
		case executor.StatusFailed, executor.StatusCancelled, executor.StatusStalled:
			status = dashboard.QueueStatusFailed
		case executor.StatusNoOp:
			// GH-4490 subtask 2: a no-commit run is a non-failure terminal
			// outcome — must not fall to "pending" (looks unstarted) or
			// "failed" (looks like a genuine failure).
			status = dashboard.QueueStatusNoOp
		default:
			status = dashboard.QueueStatusPending
		}

		var startedAt, completedAt time.Time
		if state.StartedAt != nil {
			startedAt = *state.StartedAt
		}
		if state.CompletedAt != nil {
			completedAt = *state.CompletedAt
		}

		// Running tasks show elapsed time; finished tasks show their run time
		// (CompletedAt − StartedAt) so it stops growing once the task ends.
		var duration string
		if !startedAt.IsZero() {
			end := time.Now()
			if !completedAt.IsZero() && status != dashboard.QueueStatusRunning {
				end = completedAt
			}
			duration = end.Sub(startedAt).Round(time.Second).String()
		}

		displays = append(displays, dashboard.TaskDisplay{
			ID:          state.ID,
			Title:       state.Title,
			Status:      status,
			Phase:       state.Phase,
			Progress:    state.Progress,
			Duration:    duration,
			IssueURL:    state.IssueURL,
			PRURL:       state.PRUrl,
			ProjectPath: state.ProjectPath,
			ProjectName: state.ProjectName,
			StartedAt:   startedAt,
			CompletedAt: completedAt,
		})
	}
	return displays
}

func newReleaseCmd() *cobra.Command {
	var (
		bump   string // force bump type: patch, minor, major
		draft  bool   // create as draft
		dryRun bool   // show what would be released
	)

	cmd := &cobra.Command{
		Use:   "release [version]",
		Short: "Create a release manually",
		Long: `Create a new release for the current repository.

If no version is specified, detects version bump from commits since last release.

Examples:
  pilot release                  # Auto-detect version from commits
  pilot release --bump=minor     # Force minor bump
  pilot release v1.2.3           # Specific version
  pilot release --draft          # Create as draft
  pilot release --dry-run        # Show what would be released`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := context.Background()

			// Load config
			configPath := cfgFile
			if configPath == "" {
				configPath = config.DefaultConfigPath()
			}
			cfg, err := config.Load(configPath)
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}

			// Get GitHub token
			ghToken := ""
			if cfg.Adapters.GitHub != nil {
				ghToken = cfg.Adapters.GitHub.Token
			}
			if ghToken == "" {
				ghToken = os.Getenv("GITHUB_TOKEN")
			}
			if ghToken == "" {
				return fmt.Errorf("GitHub not configured - set github.token in config or GITHUB_TOKEN env var")
			}

			// Resolve owner/repo
			owner, repo, err := resolveOwnerRepo(cfg)
			if err != nil {
				return err
			}

			ghClient := githubSDK.NewClient(ghToken)

			// Create releaser with default config
			releaseCfg := autopilot.DefaultReleaseConfig()
			releaseCfg.Enabled = true
			releaser := autopilot.NewReleaser(ghClient, owner, repo, releaseCfg)

			// Get current version
			currentVersion, err := releaser.GetCurrentVersion(ctx)
			if err != nil {
				return fmt.Errorf("failed to get current version: %w", err)
			}

			var newVersion autopilot.SemVer
			var bumpType autopilot.BumpType

			// Determine version
			if len(args) > 0 {
				// Explicit version provided
				newVersion, err = autopilot.ParseSemVer(args[0])
				if err != nil {
					return fmt.Errorf("invalid version: %w", err)
				}
				bumpType = autopilot.BumpNone // Not applicable for explicit version
			} else if bump != "" {
				// Force bump type
				switch bump {
				case "patch":
					bumpType = autopilot.BumpPatch
				case "minor":
					bumpType = autopilot.BumpMinor
				case "major":
					bumpType = autopilot.BumpMajor
				default:
					return fmt.Errorf("invalid bump type: %s (use: patch, minor, major)", bump)
				}
				newVersion = currentVersion.Bump(bumpType)
			} else {
				// Auto-detect from commits
				latestRelease, _ := ghClient.GetLatestRelease(ctx, owner, repo)
				var baseRef string
				if latestRelease != nil {
					baseRef = latestRelease.TagName
				}

				var commits []*githubSDK.Commit
				if baseRef != "" {
					commits, err = ghClient.CompareCommits(ctx, owner, repo, baseRef, "HEAD")
					if err != nil {
						return fmt.Errorf("failed to get commits: %w", err)
					}
				}

				bumpType = autopilot.DetectBumpType(commits)
				if bumpType == autopilot.BumpNone {
					fmt.Println("No releasable commits found (no feat/fix commits)")
					return nil
				}
				newVersion = currentVersion.Bump(bumpType)
			}

			versionStr := newVersion.String(releaseCfg.TagPrefix)

			if dryRun {
				fmt.Printf("Would create release:\n")
				fmt.Printf("  Current version: %s\n", currentVersion.String(releaseCfg.TagPrefix))
				fmt.Printf("  New version: %s\n", versionStr)
				fmt.Printf("  Bump type: %s\n", bumpType)
				fmt.Printf("  Draft: %v\n", draft)
				return nil
			}

			fmt.Printf("Creating release %s...\n", versionStr)

			input := &githubSDK.ReleaseInput{
				TagName:         versionStr,
				TargetCommitish: "main",
				Name:            versionStr,
				Body:            fmt.Sprintf("Release %s", versionStr),
				Draft:           draft,
				GenerateNotes:   true, // Let GitHub generate release notes
			}

			release, err := ghClient.CreateRelease(ctx, owner, repo, input)
			if err != nil {
				return fmt.Errorf("failed to create release: %w", err)
			}

			fmt.Printf("✓ Release %s created!\n", versionStr)
			fmt.Printf("   URL: %s\n", release.HTMLURL)

			return nil
		},
	}

	cmd.Flags().StringVar(&bump, "bump", "", "Force bump type: patch, minor, major")
	cmd.Flags().BoolVar(&draft, "draft", false, "Create release as draft")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Show what would be released without creating")

	return cmd
}

func newAutopilotCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "autopilot",
		Short: "Autopilot commands for PR lifecycle management",
		Long:  `Commands for viewing and managing autopilot PR tracking and automation.`,
	}

	cmd.AddCommand(
		newAutopilotStatusCmd(),
		newAutopilotListCmd(),
		newAutopilotEnableCmd(),
		newAutopilotDisableCmd(),
	)
	return cmd
}

func newAutopilotStatusCmd() *cobra.Command {
	var jsonOutput bool

	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show tracked PRs and their current stage",
		Long: `Display autopilot status including:
- Tracked PRs and their lifecycle stage
- Time in current stage
- CI status for each PR
- Release configuration status

This command queries the running Pilot instance for autopilot state.
Note: Pilot must be running with --env flag for this to work.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			// Load config
			configPath := cfgFile
			if configPath == "" {
				configPath = config.DefaultConfigPath()
			}

			cfg, err := config.Load(configPath)
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}

			// Check if autopilot is configured
			if cfg.Orchestrator == nil || cfg.Orchestrator.Autopilot == nil || !cfg.Orchestrator.Autopilot.Enabled {
				if jsonOutput {
					data := map[string]interface{}{
						"enabled": false,
						"error":   "autopilot not enabled in config",
					}
					out, _ := json.MarshalIndent(data, "", "  ")
					fmt.Println(string(out))
					return nil
				}
				fmt.Println("! Autopilot is not enabled in configuration")
				fmt.Println("   Start Pilot with --env=<env> to enable autopilot mode")
				return nil
			}

			autopilotCfg := cfg.Orchestrator.Autopilot

			if jsonOutput {
				data := map[string]interface{}{
					"enabled":     true,
					"environment": autopilotCfg.Environment,
					"auto_merge":  autopilotCfg.AutoMerge,
					"release": map[string]interface{}{
						"enabled": autopilotCfg.Release != nil && autopilotCfg.Release.Enabled,
						"trigger": func() string {
							if autopilotCfg.Release != nil {
								return autopilotCfg.Release.Trigger
							}
							return ""
						}(),
						"requireCI": func() bool {
							if autopilotCfg.Release != nil {
								return autopilotCfg.Release.RequireCI
							}
							return false
						}(),
					},
					"ci_wait_timeout": autopilotCfg.CIWaitTimeout.String(),
					"max_failures":    autopilotCfg.MaxFailures,
					"note":            "For live PR tracking, check the dashboard or logs. This shows config only.",
				}
				out, _ := json.MarshalIndent(data, "", "  ")
				fmt.Println(string(out))
				return nil
			}

			fmt.Println("Autopilot Status")
			fmt.Println("───────────────────────────────────────")
			fmt.Printf("Environment: %s\n", autopilotCfg.EnvironmentName())
			fmt.Println()

			fmt.Println("Configuration:")
			fmt.Printf("  Auto Merge:     %v\n", autopilotCfg.AutoMerge)
			fmt.Printf("  Merge Method:   %s\n", autopilotCfg.MergeMethod)
			fmt.Printf("  CI Timeout:     %s\n", autopilotCfg.CIWaitTimeout)
			fmt.Printf("  Max Failures:   %d\n", autopilotCfg.MaxFailures)
			fmt.Println()

			fmt.Println("Release:")
			if autopilotCfg.Release != nil && autopilotCfg.Release.Enabled {
				fmt.Printf("  Enabled:        true\n")
				fmt.Printf("  Trigger:        %s\n", autopilotCfg.Release.Trigger)
				fmt.Printf("  Require CI:     %v\n", autopilotCfg.Release.RequireCI)
				fmt.Printf("  Tag Prefix:     %s\n", autopilotCfg.Release.TagPrefix)
			} else {
				fmt.Printf("  Enabled:        false\n")
			}
			fmt.Println()

			fmt.Println("For live PR tracking, check:")
			fmt.Println("   • Dashboard: pilot start --dashboard --env=<env>")
			fmt.Println("   • Logs: pilot logs --follow")

			return nil
		},
	}

	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Output as JSON")

	return cmd
}

func newAutopilotListCmd() *cobra.Command {
	var jsonOutput bool

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List all configured autopilot environments",
		Long: `Display all configured autopilot environments and their settings.

Shows both built-in environments (dev, stage, prod) and any custom environments
defined in the config file under autopilot.environments.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			// Load config
			configPath := cfgFile
			if configPath == "" {
				configPath = config.DefaultConfigPath()
			}

			cfg, err := config.Load(configPath)
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}

			// Check if autopilot is configured
			if cfg.Orchestrator == nil || cfg.Orchestrator.Autopilot == nil {
				if jsonOutput {
					data := map[string]interface{}{
						"environments": []string{},
						"message":      "autopilot not configured",
					}
					out, _ := json.MarshalIndent(data, "", "  ")
					fmt.Println(string(out))
					return nil
				}
				fmt.Println("! Autopilot is not configured")
				fmt.Println("   Enable autopilot: pilot autopilot enable")
				return nil
			}

			autopilotCfg := cfg.Orchestrator.Autopilot

			// Collect all environments: built-in defaults + custom
			envMap := make(map[string]*autopilot.EnvironmentConfig)

			// Add custom environments from config
			if autopilotCfg.Environments != nil {
				for name, envCfg := range autopilotCfg.Environments {
					envMap[name] = envCfg
				}
			}

			if jsonOutput {
				envList := make([]map[string]interface{}, 0)
				for name, envCfg := range envMap {
					envList = append(envList, map[string]interface{}{
						"name":               name,
						"branch":             envCfg.Branch,
						"require_approval":   envCfg.RequireApproval,
						"approval_source":    string(envCfg.ApprovalSource),
						"ci_timeout":         envCfg.CITimeout.String(),
						"skip_post_merge_ci": envCfg.SkipPostMergeCI,
						"merge_method":       envCfg.MergeMethod,
					})
				}
				data := map[string]interface{}{
					"environments": envList,
				}
				out, _ := json.MarshalIndent(data, "", "  ")
				fmt.Println(string(out))
				return nil
			}

			fmt.Println("Configured Autopilot Environments")
			fmt.Println("───────────────────────────────────────")
			if len(envMap) == 0 {
				fmt.Println("No environments configured (using defaults)")
				fmt.Println()
				fmt.Println("Built-in defaults:")
				fmt.Println("  dev    → main, no approval, 5m CI timeout")
				fmt.Println("  stage  → main, no approval, 30m CI timeout")
				fmt.Println("  prod   → main, approval required, 30m CI timeout")
				return nil
			}

			for name, envCfg := range envMap {
				fmt.Printf("  %s\n", name)
				fmt.Printf("    Branch:    %s\n", envCfg.Branch)
				fmt.Printf("    Approval:  %v\n", envCfg.RequireApproval)
				if envCfg.RequireApproval && envCfg.ApprovalSource != "" {
					fmt.Printf("    via:       %s\n", envCfg.ApprovalSource)
				}
				fmt.Printf("    CI Timeout: %s\n", envCfg.CITimeout)
				if envCfg.MergeMethod != "" {
					fmt.Printf("    Merge:     %s\n", envCfg.MergeMethod)
				}
				fmt.Println()
			}

			return nil
		},
	}

	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Output as JSON")

	return cmd
}

func newAutopilotEnableCmd() *cobra.Command {
	var (
		env        string
		jsonOutput bool
	)

	cmd := &cobra.Command{
		Use:   "enable",
		Short: "Enable autopilot in configuration",
		Long: `Enable autopilot mode in Pilot configuration.

This updates the config file to enable autopilot. You must restart Pilot
for changes to take effect.

Examples:
  pilot autopilot enable                 # Enable with default (dev) environment
  pilot autopilot enable --env=stage     # Enable with staging environment
  pilot autopilot enable --env=prod      # Enable with production environment`,
		RunE: func(cmd *cobra.Command, args []string) error {
			// Load config
			configPath := cfgFile
			if configPath == "" {
				configPath = config.DefaultConfigPath()
			}

			cfg, err := config.Load(configPath)
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}

			// Validate environment
			switch autopilot.Environment(env) {
			case autopilot.EnvDev, autopilot.EnvStage, autopilot.EnvProd:
				// valid
			default:
				return fmt.Errorf("invalid environment: %s (use: dev, stage, prod)", env)
			}

			// Initialize orchestrator config if nil
			if cfg.Orchestrator == nil {
				cfg.Orchestrator = &config.OrchestratorConfig{}
			}

			// Initialize autopilot config if nil
			if cfg.Orchestrator.Autopilot == nil {
				cfg.Orchestrator.Autopilot = autopilot.DefaultConfig()
			}

			// Enable autopilot
			cfg.Orchestrator.Autopilot.Enabled = true
			cfg.Orchestrator.Autopilot.Environment = autopilot.Environment(env)

			// Save config
			if err := config.Save(cfg, configPath); err != nil {
				return fmt.Errorf("failed to save config: %w", err)
			}

			if jsonOutput {
				data := map[string]interface{}{
					"enabled":     true,
					"environment": env,
					"message":     "autopilot enabled",
				}
				out, _ := json.MarshalIndent(data, "", "  ")
				fmt.Println(string(out))
				return nil
			}

			fmt.Printf("✓ Autopilot enabled (environment: %s)\n", env)
			fmt.Println("  Restart Pilot to apply: pilot start --env=" + env)
			return nil
		},
	}

	cmd.Flags().StringVar(&env, "env", "dev", "Environment: dev, stage, prod")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Output as JSON")

	return cmd
}

func newAutopilotDisableCmd() *cobra.Command {
	var jsonOutput bool

	cmd := &cobra.Command{
		Use:   "disable",
		Short: "Disable autopilot in configuration",
		Long: `Disable autopilot mode in Pilot configuration.

This updates the config file to disable autopilot. You must restart Pilot
for changes to take effect.

Examples:
  pilot autopilot disable            # Disable autopilot
  pilot autopilot disable --json     # Output as JSON`,
		RunE: func(cmd *cobra.Command, args []string) error {
			// Load config
			configPath := cfgFile
			if configPath == "" {
				configPath = config.DefaultConfigPath()
			}

			cfg, err := config.Load(configPath)
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}

			// Check if already disabled
			if cfg.Orchestrator == nil || cfg.Orchestrator.Autopilot == nil || !cfg.Orchestrator.Autopilot.Enabled {
				if jsonOutput {
					data := map[string]interface{}{
						"enabled": false,
						"message": "autopilot already disabled",
					}
					out, _ := json.MarshalIndent(data, "", "  ")
					fmt.Println(string(out))
					return nil
				}
				fmt.Println("Autopilot is already disabled")
				return nil
			}

			// Disable autopilot
			cfg.Orchestrator.Autopilot.Enabled = false

			// Save config
			if err := config.Save(cfg, configPath); err != nil {
				return fmt.Errorf("failed to save config: %w", err)
			}

			if jsonOutput {
				data := map[string]interface{}{
					"enabled": false,
					"message": "autopilot disabled",
				}
				out, _ := json.MarshalIndent(data, "", "  ")
				fmt.Println(string(out))
				return nil
			}

			fmt.Println("✓ Autopilot disabled")
			fmt.Println("  Restart Pilot to apply changes")
			return nil
		},
	}

	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Output as JSON")

	return cmd
}

// newReviewMergeCmd is `pilot review-merge`: the post-merge reviewer's
// gather-and-review on any past PR, printed instead of posted.
func newReviewMergeCmd() *cobra.Command {
	var opts reviewMergeOptions

	cmd := &cobra.Command{
		Use:   "review-merge",
		Short: "Run the post-merge reviewer on a merged PR and print the verdict",
		Long: `Run the post-merge reviewer on any merged PR of a configured project and
print its verdict. It gathers the same inputs the autopilot does (the PR, its
merged diff and the issue it implements) and uses the reviewer exactly as
orchestrator.autopilot.post_merge_review configures it (model, timeout,
max_diff_chars, passes; --passes overrides the last), whether or not post_merge_review.enabled is set.

It is diagnostic: nothing is posted unless --post is given, and even then only
the verdict comment is posted. It never files a follow-up issue and never
touches the pr_reviews ledger, the daily review cap or the metrics.

The issue is --issue, else the PR's first closing issue reference, else the
GH-N in its head branch name. The diff is read from the project's local
checkout (fetching the merge commit first) and falls back to GitHub's compare
of the merge commit's first parent to the merge commit; the output says which.`,
		Example: `  pilot review-merge --repo qf-studio/pilot --pr 5902
  pilot review-merge --repo qf-studio/pilot --pr 5902 --issue 5895 --json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.validate(); err != nil {
				return err
			}
			env, err := reviewMergeEnvFactory(opts.Repo)
			if err != nil {
				return err
			}
			return runReviewMerge(cmd.Context(), opts, env, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}

	cmd.Flags().StringVar(&opts.Repo, "repo", "", "Repository as owner/name (must be a configured project)")
	cmd.Flags().IntVar(&opts.PR, "pr", 0, "Merged pull request number")
	cmd.Flags().IntVar(&opts.Issue, "issue", 0, "Issue the PR implements (default: closing reference, else GH-N in the branch name)")
	cmd.Flags().BoolVar(&opts.JSON, "json", false, "Output as JSON")
	cmd.Flags().IntVar(&opts.Passes, "passes", 0, "Reviewer passes, 1 or 2 (default: post_merge_review.passes); 2 runs a hunk pass and an adjacent pass and unites their defects")
	cmd.Flags().BoolVar(&opts.Post, "post", false, "Also post the verdict comment on the PR (never files an issue)")
	return cmd
}
