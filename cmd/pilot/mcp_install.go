package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// pilot mcp install (GH-7017) builds the client entry of pilot mcp and
// prints it, or gives it to Claude Code with claude mcp add. No code here
// writes a config file of a client: the only write goes through claude.
const (
	mcpInstallDefaultName  = "pilot"
	mcpInstallDefaultScope = "user"
	// mcpInstallTokenValue is the placeholder of the token in the printed
	// entry; the entry never holds a token value.
	mcpInstallTokenValue = "SET_ME"
)

var (
	mcpInstallNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)
	mcpInstallScopes      = map[string]bool{"local": true, "user": true, "project": true}

	errMcpInstallTokenEnv = errors.New("set the token in the client entry by hand: " + mcpTokenEnv)
)

// mcpInstallRunner runs an external command with the stdio of the person
// and returns its exit status; err is set only when the command could not
// run. A test replaces it.
var mcpInstallRunner = func(ctx context.Context, path string, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	c := exec.CommandContext(ctx, path, args...)
	c.Stdin, c.Stdout, c.Stderr = stdin, stdout, stderr
	err := c.Run()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), nil
	}
	if err != nil {
		return -1, err
	}
	return 0, nil
}

// mcpInstallStdinIsTerminal reports whether in is a terminal. A test
// replaces it to answer the question from a reader.
var mcpInstallStdinIsTerminal = func(in io.Reader) bool {
	f, ok := in.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// mcpInstallOptions are the flags of pilot mcp install.
type mcpInstallOptions struct {
	url      string
	tunnel   string
	name     string
	scope    string
	tokenEnv bool
	dryRun   bool
	yes      bool
}

// mcpInstallEntry is the client entry of pilot mcp. The JSON form serves
// the clients other than Claude Code.
type mcpInstallEntry struct {
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env,omitempty"`
}

func newMcpInstallCmd() *cobra.Command {
	opts := mcpInstallOptions{name: mcpInstallDefaultName, scope: mcpInstallDefaultScope}

	cmd := &cobra.Command{
		Use:   "install",
		Short: "Add the Pilot MCP server to an MCP client: print the entry or run claude mcp add",
		Long: `Build the client entry of pilot mcp and print it: one line with the command
for Claude Code and a JSON object (command, args, env) for other MCP clients.
Without --dry-run the command then runs claude mcp add, after one question
(or with --yes). When claude is not on the PATH, or stdin is not a terminal
and --yes is absent, it prints the entry only.

The command of the entry is the absolute path of this binary. The arguments:
  (no flag)              mcp: a daemon on this machine; the address and the
                         token come from the config when the server starts
                         (with the global --config, its absolute path too)
  --url ADDRESS          mcp --url ADDRESS
  --tunnel-command TEXT  mcp --tunnel-command TEXT (TEXT holds {port})

The entry never holds a token value. With --token-env the entry names
PILOT_MCP_TOKEN with the placeholder SET_ME; set its value in the client
entry by hand (claude mcp add is not run).

Examples:
  pilot mcp install
  pilot mcp install --url http://127.0.0.1:9090 --token-env --dry-run
  pilot mcp install --tunnel-command 'ssh -N -L {port}:127.0.0.1:9090 HOST' --yes`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runMcpInstall(cmd.Context(), opts, cfgFile, os.LookupEnv, cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	cmd.Flags().StringVar(&opts.url, "url", "", "address of the daemon gateway for the entry, for example http://127.0.0.1:9090")
	cmd.Flags().StringVar(&opts.tunnel, "tunnel-command", "", "tunnel command for the entry, with the placeholder "+mcpTunnelPlaceholder)
	cmd.Flags().StringVar(&opts.name, "name", mcpInstallDefaultName, "name of the server in the client (letters, digits, - and _, 1 to 40 characters)")
	cmd.Flags().StringVar(&opts.scope, "scope", mcpInstallDefaultScope, "scope of claude mcp add: local, user or project")
	cmd.Flags().BoolVar(&opts.tokenEnv, "token-env", false, "name "+mcpTokenEnv+" in the entry with the placeholder "+mcpInstallTokenValue+"; the value is set by hand")
	cmd.Flags().BoolVar(&opts.dryRun, "dry-run", false, "print the entry only, run nothing")
	cmd.Flags().BoolVar(&opts.yes, "yes", false, "run claude mcp add with no question")
	return cmd
}

// runMcpInstall refuses an agent run, builds the entry, prints it and, in
// the run mode, gives it to claude mcp add.
func runMcpInstall(ctx context.Context, opts mcpInstallOptions, cfgPath string, lookupEnv func(string) (string, bool), stdin io.Reader, stdout, stderr io.Writer) error {
	if _, ok := lookupEnv(mcpExecutorEnv); ok {
		return errMcpInAgentRun
	}
	binary, err := mcpInstallBinary()
	if err != nil {
		return err
	}
	entry, err := buildMcpInstallEntry(opts, binary, cfgPath)
	if err != nil {
		return err
	}
	claudeArgs := mcpInstallClaudeArgs(opts, entry)

	_, _ = fmt.Fprintln(stderr, "pilot mcp install: the command for Claude Code, then the JSON entry for other MCP clients:")
	if err := printMcpInstallEntry(stdout, claudeArgs, entry); err != nil {
		return err
	}
	if opts.dryRun {
		return nil
	}
	// Decision: with --token-env the entry holds a placeholder, so the run
	// mode does not put it into a real client config; the person adds the
	// entry by hand with the token value.
	if opts.tokenEnv {
		return errMcpInstallTokenEnv
	}
	claude, err := exec.LookPath("claude")
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "claude is not on the PATH; add the entry by hand")
		return nil
	}
	if !opts.yes {
		if !mcpInstallStdinIsTerminal(stdin) {
			_, _ = fmt.Fprintln(stderr, "stdin is not a terminal; give --yes to run claude mcp add")
			return nil
		}
		_, _ = fmt.Fprintf(stderr, "Add the server %s to Claude Code (scope %s)? [y/N] ", opts.name, opts.scope)
		line, _ := bufio.NewReader(stdin).ReadString('\n')
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "y", "yes":
		default:
			_, _ = fmt.Fprintln(stderr, "not added")
			return nil
		}
	}
	status, err := mcpInstallRunner(ctx, claude, claudeArgs, stdin, stdout, stderr)
	if err != nil {
		return fmt.Errorf("run claude mcp add: %w", err)
	}
	if status != 0 {
		return fmt.Errorf("claude mcp add ended with exit status %d", status)
	}
	return nil
}

// mcpInstallBinary is the absolute path of the running binary with symbolic
// links resolved: the client can have another PATH.
func mcpInstallBinary() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("find the path of pilot: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return filepath.Abs(exe)
}

// buildMcpInstallEntry checks the flags and builds the entry for binary.
func buildMcpInstallEntry(opts mcpInstallOptions, binary, cfgPath string) (mcpInstallEntry, error) {
	if !mcpInstallNamePattern.MatchString(opts.name) {
		return mcpInstallEntry{}, fmt.Errorf("invalid server name %q: want letters, digits, - and _, 1 to 40 characters", opts.name)
	}
	if !mcpInstallScopes[opts.scope] {
		return mcpInstallEntry{}, fmt.Errorf("invalid scope %q: want local, user or project", opts.scope)
	}
	flagURL := strings.TrimSpace(opts.url)
	tunnel := strings.TrimSpace(opts.tunnel)
	if flagURL != "" && tunnel != "" {
		return mcpInstallEntry{}, errMcpURLAndTunnel
	}
	entry := mcpInstallEntry{Command: binary, Args: []string{"mcp"}}
	switch {
	case flagURL != "":
		baseURL, err := checkMcpURL(flagURL)
		if err != nil {
			return mcpInstallEntry{}, err
		}
		entry.Args = append(entry.Args, "--url", baseURL)
	case tunnel != "":
		if !strings.Contains(tunnel, mcpTunnelPlaceholder) {
			return mcpInstallEntry{}, errMcpTunnelNoPlaceholder
		}
		entry.Args = append(entry.Args, "--tunnel-command", tunnel)
	case cfgPath != "":
		abs, err := filepath.Abs(cfgPath)
		if err != nil {
			return mcpInstallEntry{}, fmt.Errorf("resolve the config path: %w", err)
		}
		entry.Args = append(entry.Args, "--config", abs)
	}
	if opts.tokenEnv {
		entry.Env = map[string]string{mcpTokenEnv: mcpInstallTokenValue}
	}
	return entry, nil
}

// mcpInstallClaudeArgs is the argument list of claude for the entry. The two
// hyphens keep the flags of pilot mcp away from claude.
func mcpInstallClaudeArgs(opts mcpInstallOptions, entry mcpInstallEntry) []string {
	// Decision: the option -e of claude takes a list of values, so it comes
	// after the server name: before the name it takes the name as a second
	// value and claude fails with "Invalid environment variable format"
	// (GH-7028; the order of the help text of claude mcp add).
	args := []string{"mcp", "add", "--scope", opts.scope, opts.name}
	if v, ok := entry.Env[mcpTokenEnv]; ok {
		args = append(args, "-e", mcpTokenEnv+"="+v)
	}
	args = append(args, "--", entry.Command)
	return append(args, entry.Args...)
}

// printMcpInstallEntry prints the command for Claude Code on one line, each
// argument quoted for a POSIX shell, and the JSON entry with indentation.
func printMcpInstallEntry(w io.Writer, claudeArgs []string, entry mcpInstallEntry) error {
	quoted := make([]string, 0, len(claudeArgs)+1)
	quoted = append(quoted, "claude")
	for _, a := range claudeArgs {
		quoted = append(quoted, shellQuote(a))
	}
	body, err := json.MarshalIndent(entry, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the entry: %w", err)
	}
	_, err = fmt.Fprintf(w, "%s\n%s\n", strings.Join(quoted, " "), body)
	return err
}

// shellQuote quotes s for a POSIX shell: a word of safe characters stays as
// it is, any other text goes in single quotes, where each single quote of s
// ends the quote, adds an escaped quote and opens a new quote.
func shellQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_@%+=:,./-") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
