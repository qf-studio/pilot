package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// mcpInstallConfigToken is the api-token of the config file of the tests;
// no output may hold it.
const mcpInstallConfigToken = "test-install-config-token"

// mcpInstallCall is one call of the test runner.
type mcpInstallCall struct {
	path string
	args []string
}

// mcpInstallFakeRunner replaces the runner of claude with a double that
// records each call and returns status.
func mcpInstallFakeRunner(t *testing.T, status int) *[]mcpInstallCall {
	t.Helper()
	calls := &[]mcpInstallCall{}
	prev := mcpInstallRunner
	mcpInstallRunner = func(_ context.Context, path string, args []string, _ io.Reader, _, _ io.Writer) (int, error) {
		*calls = append(*calls, mcpInstallCall{path: path, args: append([]string(nil), args...)})
		return status, nil
	}
	t.Cleanup(func() { mcpInstallRunner = prev })
	return calls
}

// mcpInstallTerminal makes stdin count as a terminal or not.
func mcpInstallTerminal(t *testing.T, terminal bool) {
	t.Helper()
	prev := mcpInstallStdinIsTerminal
	mcpInstallStdinIsTerminal = func(io.Reader) bool { return terminal }
	t.Cleanup(func() { mcpInstallStdinIsTerminal = prev })
}

// mcpInstallPath sets PATH to a shim directory, with a claude binary when
// withClaude is true.
func mcpInstallPath(t *testing.T, withClaude bool) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the claude shim is a shell script")
	}
	dir := t.TempDir()
	if withClaude {
		if err := os.WriteFile(filepath.Join(dir, "claude"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
}

// mcpInstallNoExecutor unsets PILOT_EXECUTOR for the test: the tests may
// run inside an agent run.
func mcpInstallNoExecutor(t *testing.T) {
	t.Helper()
	t.Setenv(mcpExecutorEnv, "")
	if err := os.Unsetenv(mcpExecutorEnv); err != nil {
		t.Fatal(err)
	}
}

// mcpInstallBinaryPath is the binary path that the entry names.
func mcpInstallBinaryPath(t *testing.T) string {
	t.Helper()
	binary, err := mcpInstallBinary()
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(binary) {
		t.Fatalf("binary path %q is not absolute", binary)
	}
	return binary
}

// mcpInstallSplit splits the stdout of the command into the line for Claude
// Code and the JSON entry.
func mcpInstallSplit(t *testing.T, stdout string) (string, string) {
	t.Helper()
	line, rest, ok := strings.Cut(stdout, "\n")
	if !ok {
		t.Fatalf("stdout = %q, want the command line and the JSON entry", stdout)
	}
	return line, rest
}

func TestMcpInstallEntryArgs(t *testing.T) {
	binary := mcpInstallBinaryPath(t)
	absCfg, err := filepath.Abs(filepath.Join("conf", "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	const tunnel = "ssh -N -L {port}:127.0.0.1:9090 HOST"
	tests := []struct {
		name    string
		opts    mcpInstallOptions
		cfgPath string
		want    []string
	}{
		{name: "local daemon", want: []string{"mcp"}},
		{name: "local daemon with --config", cfgPath: filepath.Join("conf", "config.yaml"), want: []string{"mcp", "--config", absCfg}},
		{name: "address", opts: mcpInstallOptions{url: "http://127.0.0.1:9090/"}, want: []string{"mcp", "--url", "http://127.0.0.1:9090"}},
		{name: "address with --config", opts: mcpInstallOptions{url: "http://127.0.0.1:9090"}, cfgPath: "config.yaml", want: []string{"mcp", "--url", "http://127.0.0.1:9090"}},
		{name: "tunnel command", opts: mcpInstallOptions{tunnel: tunnel}, want: []string{"mcp", "--tunnel-command", tunnel}},
		{name: "tunnel command with --config", opts: mcpInstallOptions{tunnel: tunnel}, cfgPath: "config.yaml", want: []string{"mcp", "--tunnel-command", tunnel}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := tt.opts
			opts.name, opts.scope = mcpInstallDefaultName, mcpInstallDefaultScope
			entry, err := buildMcpInstallEntry(opts, binary, tt.cfgPath)
			if err != nil {
				t.Fatalf("buildMcpInstallEntry: %v", err)
			}
			if entry.Command != binary {
				t.Errorf("command = %q, want %q", entry.Command, binary)
			}
			if !reflect.DeepEqual(entry.Args, tt.want) {
				t.Errorf("args = %q, want %q", entry.Args, tt.want)
			}
			if entry.Env != nil {
				t.Errorf("env = %v, want none without --token-env", entry.Env)
			}
		})
	}
}

func TestMcpInstallFlagErrors(t *testing.T) {
	tests := []struct {
		name    string
		opts    mcpInstallOptions
		wantErr string
	}{
		{name: "address with tunnel command", opts: mcpInstallOptions{url: "http://127.0.0.1:9090", tunnel: "ssh -L {port}:127.0.0.1:9090 HOST"}, wantErr: "use --url or --tunnel-command, not both"},
		{name: "tunnel without placeholder", opts: mcpInstallOptions{tunnel: "ssh -L 9090:127.0.0.1:9090 HOST"}, wantErr: "the tunnel command needs the placeholder {port}"},
		{name: "empty name", opts: mcpInstallOptions{name: ""}, wantErr: "invalid server name"},
		{name: "name with a space", opts: mcpInstallOptions{name: "my pilot"}, wantErr: "invalid server name"},
		{name: "name with a slash", opts: mcpInstallOptions{name: "pilot/x"}, wantErr: "invalid server name"},
		{name: "name of 41 characters", opts: mcpInstallOptions{name: strings.Repeat("a", 41)}, wantErr: "invalid server name"},
		{name: "bad scope", opts: mcpInstallOptions{scope: "global"}, wantErr: "invalid scope"},
		{name: "address without a scheme", opts: mcpInstallOptions{url: "127.0.0.1:9090"}, wantErr: "invalid daemon address"},
		{name: "address with a query", opts: mcpInstallOptions{url: "http://127.0.0.1:9090?token=x"}, wantErr: "must hold no user, query or fragment"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := tt.opts
			if opts.name == "" && !strings.Contains(tt.name, "name") {
				opts.name = mcpInstallDefaultName
			}
			if opts.scope == "" {
				opts.scope = mcpInstallDefaultScope
			}
			_, err := buildMcpInstallEntry(opts, "/usr/local/bin/pilot", "")
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want one holding %q", err, tt.wantErr)
			}
		})
	}

	t.Run("valid names", func(t *testing.T) {
		for _, name := range []string{"pilot", "a", "Pilot_box-2", strings.Repeat("a", 40)} {
			if _, err := buildMcpInstallEntry(mcpInstallOptions{name: name, scope: "project"}, "/usr/local/bin/pilot", ""); err != nil {
				t.Errorf("name %q: %v", name, err)
			}
		}
	})
}

// TestMcpInstallShellQuote gives each quoted form to sh with printf: the
// shell must return the first argument.
func TestMcpInstallShellQuote(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	tests := []struct {
		name string
		arg  string
	}{
		{"plain word", "mcp"},
		{"path", "/usr/local/bin/pilot"},
		{"flag", "--tunnel-command"},
		{"space", "ssh -N HOST"},
		{"single quote", "it's"},
		{"double quote", `say "hi"`},
		{"braces", "{port}"},
		{"dollar sign", "$HOME and ${PATH}"},
		{"empty text", ""},
		{"backslash and backtick", "a\\b `c`"},
		{"glob and semicolon", "*; true"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			quoted := shellQuote(tt.arg)
			out, err := exec.Command("/bin/sh", "-c", "printf '%s' "+quoted).Output()
			if err != nil {
				t.Fatalf("sh -c with %s: %v", quoted, err)
			}
			if string(out) != tt.arg {
				t.Errorf("shell gave %q for %s, want %q", out, quoted, tt.arg)
			}
		})
	}
}

// TestMcpInstallPrintedCommandParses gives the printed line for Claude Code
// to a shell: each argument comes back as the same argument.
func TestMcpInstallPrintedCommandParses(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	mcpInstallNoExecutor(t)
	binary := mcpInstallBinaryPath(t)
	const tunnel = `ssh -N -L {port}:127.0.0.1:9090 'my host' "x" $HOME`
	var out, errOut bytes.Buffer
	root := mcpRoot(t, strings.NewReader(""), &out, &errOut, "mcp", "install", "--dry-run", "--token-env", "--name", "box", "--scope", "project", "--tunnel-command", tunnel)
	if err := root.Execute(); err != nil {
		t.Fatalf("pilot mcp install: %v", err)
	}
	line, _ := mcpInstallSplit(t, out.String())
	rest, ok := strings.CutPrefix(line, "claude ")
	if !ok {
		t.Fatalf("line = %q, want it to start with claude", line)
	}
	got, err := exec.Command("/bin/sh", "-c", `printf '%s\n' `+rest).Output()
	if err != nil {
		t.Fatalf("sh -c: %v", err)
	}
	want := []string{"mcp", "add", "--scope", "project", "box", "-e", mcpTokenEnv + "=" + mcpInstallTokenValue, "--", binary, "mcp", "--tunnel-command", tunnel}
	if gotArgs := strings.Split(strings.TrimSuffix(string(got), "\n"), "\n"); !reflect.DeepEqual(gotArgs, want) {
		t.Errorf("shell arguments = %q, want %q", gotArgs, want)
	}
}

// TestMcpInstallEnvOptionAfterTheName pins the order of claude mcp add
// (GH-7028): the option -e takes a list of values, so before the server name
// it takes the name as a value and claude fails. The name comes first, then
// -e with its value, then the two hyphens.
func TestMcpInstallEnvOptionAfterTheName(t *testing.T) {
	mcpInstallNoExecutor(t)
	binary := mcpInstallBinaryPath(t)
	envArg := mcpTokenEnv + "=" + mcpInstallTokenValue
	checkOrder := func(t *testing.T, what string, args []string) {
		t.Helper()
		name, env, dashes := -1, -1, -1
		for i, a := range args {
			switch {
			case a == "box" && name < 0:
				name = i
			case a == "-e" && env < 0:
				env = i
			case a == "--" && dashes < 0:
				dashes = i
			}
		}
		if name < 0 || env < 0 || dashes < 0 {
			t.Fatalf("%s = %q, want the name box, -e and --", what, args)
		}
		if name > env {
			t.Errorf("%s = %q: the option -e comes before the server name", what, args)
		}
		if env+1 >= len(args) || args[env+1] != envArg {
			t.Errorf("%s = %q, want %s after -e", what, args, envArg)
		}
		if dashes != env+2 {
			t.Errorf("%s = %q, want -- right after the value of -e", what, args)
		}
	}

	var out, errOut bytes.Buffer
	root := mcpRoot(t, strings.NewReader(""), &out, &errOut, "mcp", "install", "--dry-run", "--token-env", "--name", "box", "--url", "http://127.0.0.1:9090")
	if err := root.Execute(); err != nil {
		t.Fatalf("pilot mcp install: %v", err)
	}
	line, _ := mcpInstallSplit(t, out.String())
	rest, ok := strings.CutPrefix(line, "claude ")
	if !ok {
		t.Fatalf("line = %q, want it to start with claude", line)
	}
	// The arguments before the binary hold no space, so the fields of the
	// line are the arguments up to the two hyphens.
	fields := strings.Fields(rest)
	if i := slices.Index(fields, "--"); i >= 0 {
		fields = fields[:i+1]
	}
	checkOrder(t, "printed line", fields)

	opts := mcpInstallOptions{name: "box", scope: mcpInstallDefaultScope, url: "http://127.0.0.1:9090", tokenEnv: true}
	entry, err := buildMcpInstallEntry(opts, binary, "")
	if err != nil {
		t.Fatalf("buildMcpInstallEntry: %v", err)
	}
	args := mcpInstallClaudeArgs(opts, entry)
	checkOrder(t, "mcpInstallClaudeArgs", args)
	want := []string{"mcp", "add", "--scope", mcpInstallDefaultScope, "box", "-e", envArg, "--", binary, "mcp", "--url", "http://127.0.0.1:9090"}
	if !reflect.DeepEqual(args, want) {
		t.Errorf("mcpInstallClaudeArgs = %q, want %q", args, want)
	}
}

// TestMcpInstallDocsEnvOptionAfterTheName reads the two docs pages of the
// MCP server and fails on an example of claude mcp add that gives the option
// -e or --env before the server name pilot (GH-7028).
func TestMcpInstallDocsEnvOptionAfterTheName(t *testing.T) {
	files := []string{
		filepath.Join("..", "..", "docs", "content", "features", "mcp-server.mdx"),
		filepath.Join("..", "..", "docs", "content", "cli", "commands.mdx"),
	}
	isEnv := func(a string) bool {
		return a == "-e" || a == "--env" || strings.HasPrefix(a, "-e=") || strings.HasPrefix(a, "--env=")
	}
	for _, file := range files {
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		examples := 0
		for n, line := range strings.Split(string(body), "\n") {
			_, after, ok := strings.Cut(line, "claude mcp add")
			if !ok {
				continue
			}
			examples++
			for _, a := range strings.Fields(after) {
				if a == "pilot" || a == "--" {
					break
				}
				if isEnv(a) {
					t.Errorf("%s:%d: the option %s comes before the server name pilot: %q", file, n+1, a, line)
					break
				}
			}
		}
		if examples == 0 {
			t.Errorf("%s holds no line with claude mcp add", file)
		}
	}
}

func TestMcpInstallJSON(t *testing.T) {
	binary := mcpInstallBinaryPath(t)
	tests := []struct {
		name     string
		args     []string
		wantArgs []string
		wantEnv  bool
	}{
		{name: "address without --token-env", args: []string{"--url", "http://127.0.0.1:9090"}, wantArgs: []string{"mcp", "--url", "http://127.0.0.1:9090"}},
		{name: "address with --token-env", args: []string{"--url", "http://127.0.0.1:9090", "--token-env"}, wantArgs: []string{"mcp", "--url", "http://127.0.0.1:9090"}, wantEnv: true},
		{name: "local daemon", wantArgs: []string{"mcp"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mcpInstallNoExecutor(t)
			var out, errOut bytes.Buffer
			root := mcpRoot(t, strings.NewReader(""), &out, &errOut, append([]string{"mcp", "install", "--dry-run"}, tt.args...)...)
			if err := root.Execute(); err != nil {
				t.Fatalf("pilot mcp install: %v", err)
			}
			_, body := mcpInstallSplit(t, out.String())
			var keys map[string]json.RawMessage
			if err := json.Unmarshal([]byte(body), &keys); err != nil {
				t.Fatalf("JSON entry %q does not parse: %v", body, err)
			}
			var entry mcpInstallEntry
			if err := json.Unmarshal([]byte(body), &entry); err != nil {
				t.Fatal(err)
			}
			if entry.Command != binary {
				t.Errorf("command = %q, want %q", entry.Command, binary)
			}
			if !reflect.DeepEqual(entry.Args, tt.wantArgs) {
				t.Errorf("args = %q, want %q", entry.Args, tt.wantArgs)
			}
			_, hasEnv := keys["env"]
			if hasEnv != tt.wantEnv {
				t.Errorf("key env present = %v, want %v (%s)", hasEnv, tt.wantEnv, body)
			}
			if tt.wantEnv && (len(entry.Env) != 1 || entry.Env[mcpTokenEnv] != mcpInstallTokenValue) {
				t.Errorf("env = %v, want %s=%s", entry.Env, mcpTokenEnv, mcpInstallTokenValue)
			}
		})
	}
}

// TestMcpInstallRunMode runs pilot mcp install through the root command with
// a config that holds a token and PILOT_MCP_TOKEN set: no output holds a
// token, and claude runs only when the person says so.
func TestMcpInstallRunMode(t *testing.T) {
	binary := mcpInstallBinaryPath(t)
	tests := []struct {
		name       string
		args       []string
		claude     bool
		terminal   bool
		stdin      string
		status     int
		executor   bool
		wantErr    string
		wantCalls  int
		wantStderr string
		noStdout   bool
	}{
		{name: "dry run", args: []string{"--dry-run", "--yes"}, claude: true, wantCalls: 0},
		{name: "yes with claude on the PATH", args: []string{"--yes"}, claude: true, wantCalls: 1},
		{name: "no claude on the PATH", args: []string{"--yes"}, claude: false, wantCalls: 0, wantStderr: "claude is not on the PATH; add the entry by hand"},
		{name: "answer n", claude: true, terminal: true, stdin: "n\n", wantCalls: 0, wantStderr: "Add the server pilot to Claude Code (scope user)? [y/N]"},
		{name: "empty answer", claude: true, terminal: true, stdin: "\n", wantCalls: 0},
		{name: "no answer at all", claude: true, terminal: true, stdin: "", wantCalls: 0},
		{name: "answer y", claude: true, terminal: true, stdin: "y\n", wantCalls: 1, wantStderr: "Add the server pilot to Claude Code (scope user)? [y/N]"},
		{name: "answer YES", claude: true, terminal: true, stdin: "YES\n", wantCalls: 1},
		{name: "stdin not a terminal without --yes", claude: true, terminal: false, stdin: "y\n", wantCalls: 0},
		{name: "claude fails with status 3", args: []string{"--yes"}, claude: true, status: 3, wantCalls: 1, wantErr: "claude mcp add ended with exit status 3"},
		{name: "token env without dry run", args: []string{"--token-env", "--yes"}, claude: true, wantCalls: 0, wantErr: "set the token in the client entry by hand: PILOT_MCP_TOKEN", wantStderr: "set the token in the client entry by hand: PILOT_MCP_TOKEN"},
		{name: "agent run", args: []string{"--dry-run"}, claude: true, executor: true, wantCalls: 0, wantErr: errMcpInAgentRun.Error(), noStdout: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mcpInstallNoExecutor(t)
			if tt.executor {
				t.Setenv(mcpExecutorEnv, "1")
			}
			t.Setenv(mcpTokenEnv, mcpTestToken)
			mcpInstallPath(t, tt.claude)
			mcpInstallTerminal(t, tt.terminal)
			calls := mcpInstallFakeRunner(t, tt.status)
			cfgPath := mcpConfigFile(t, "auth:\n  type: api-token\n  token: "+mcpInstallConfigToken+"\n")

			var out, errOut bytes.Buffer
			args := append([]string{"mcp", "install", "--config", cfgPath}, tt.args...)
			root := mcpRoot(t, strings.NewReader(tt.stdin), &out, &errOut, args...)
			err := root.Execute()

			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want one holding %q", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatalf("pilot mcp install: %v", err)
			}
			if len(*calls) != tt.wantCalls {
				t.Fatalf("runner calls = %d, want %d", len(*calls), tt.wantCalls)
			}
			if tt.wantCalls == 1 {
				want := []string{"mcp", "add", "--scope", "user", "pilot", "--", binary, "mcp", "--config", cfgPath}
				if got := (*calls)[0]; !reflect.DeepEqual(got.args, want) || filepath.Base(got.path) != "claude" {
					t.Errorf("runner call = %q %q, want claude %q", got.path, got.args, want)
				}
			}
			if tt.wantStderr != "" && !strings.Contains(errOut.String(), tt.wantStderr) {
				t.Errorf("stderr = %q, want it to hold %q", errOut.String(), tt.wantStderr)
			}
			if tt.noStdout {
				if out.Len() != 0 {
					t.Errorf("stdout = %q, want nothing", out.String())
				}
			} else {
				line, body := mcpInstallSplit(t, out.String())
				if !strings.HasPrefix(line, "claude mcp add --scope user ") {
					t.Errorf("first line = %q, want the command for Claude Code", line)
				}
				if !json.Valid([]byte(body)) {
					t.Errorf("JSON entry %q is not valid JSON", body)
				}
			}
			for _, token := range []string{mcpTestToken, mcpInstallConfigToken} {
				if strings.Contains(out.String(), token) || strings.Contains(errOut.String(), token) {
					t.Errorf("output holds the token %q: stdout %q, stderr %q", token, out.String(), errOut.String())
				}
			}
		})
	}
}

// TestMcpCmdUnknownWord pins that pilot mcp with an unknown word is the
// cobra error and starts no server: an initialize request on stdin gets no
// answer on stdout.
func TestMcpCmdUnknownWord(t *testing.T) {
	mcpInstallNoExecutor(t)
	initialize := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"v0"}}}` + "\n"
	var out, errOut bytes.Buffer
	restore := mcpCaptureStdout(t)
	root := mcpRoot(t, strings.NewReader(initialize), &out, &errOut, "mcp", "nonsense", "--url", "http://127.0.0.1:7001")
	err := root.Execute()
	stdout := restore()
	if err == nil || !strings.Contains(err.Error(), `unknown command "nonsense" for "pilot mcp"`) {
		t.Fatalf("err = %v, want the cobra error for an unknown command", err)
	}
	if out.Len() != 0 || stdout != "" {
		t.Errorf("stdout = %q / %q, want no protocol line", out.String(), stdout)
	}
	if strings.Contains(errOut.String(), "serving read tools") {
		t.Errorf("stderr = %q, want no start of the server", errOut.String())
	}
	if errors.Is(err, errMcpInAgentRun) {
		t.Errorf("err = %v, want the unknown command error", err)
	}
}
