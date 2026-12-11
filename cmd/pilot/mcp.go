package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"

	"github.com/qf-studio/pilot/internal/config"
	"github.com/qf-studio/pilot/internal/logging"
	"github.com/qf-studio/pilot/internal/mcpserver"
)

// Environment values of pilot mcp (GH-6997). The token has no flag: a flag
// value shows in the process list.
const (
	mcpURLEnv   = "PILOT_MCP_URL"
	mcpTokenEnv = "PILOT_MCP_TOKEN"
	// mcpExecutorEnv marks an agent run of Pilot.
	mcpExecutorEnv = "PILOT_EXECUTOR"
)

// errMcpInAgentRun refuses pilot mcp inside an agent run of Pilot.
var errMcpInAgentRun = errors.New("pilot mcp does not run inside a Pilot agent run")

// mcpTarget is the daemon that pilot mcp calls.
type mcpTarget struct {
	baseURL string
	token   string
}

func newMcpCmd() *cobra.Command {
	var flagURL string

	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Serve read tools for the running daemon to an MCP client on stdin and stdout",
		Long: `Serve a Model Context Protocol server on stdin and stdout until the client
closes the stream. Its tools read the state of a running daemon (status, queue,
history, run logs, metrics, autopilot, executions, tasks, usage, daily cap,
approvals, briefs, docs search) through the daemon API. No tool changes state,
and the command opens no store, log file or project directory.

The daemon address is --url, else PILOT_MCP_URL, else the gateway of the config.
The token is PILOT_MCP_TOKEN, else the api-token of the config's auth block;
the token of the config goes only to the gateway of the config, so with --url
or PILOT_MCP_URL the token is PILOT_MCP_TOKEN or none.
For a daemon on a remote host, forward its gateway port to this machine and
give the local address.

Example client entry:
  {"command": "pilot", "args": ["mcp", "--url", "http://127.0.0.1:9090"],
   "env": {"PILOT_MCP_TOKEN": "..."}}`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		// In place of the root pre-run: stdout carries only protocol
		// messages, and the default logger of internal/logging writes to
		// stdout, so every logger goes to stderr before anything can log. The
		// command starts no agent: it sets the read guard config without the
		// run_as_user preflight, as pilot doctor does.
		PersistentPreRun: func(cmd *cobra.Command, args []string) {
			mcpLogsToStderr()
			_ = setReadGuardConfigFromFile(cfgFile)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			target, err := prepareMcp(flagURL, cfgFile, os.LookupEnv)
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			// Only protocol messages go to stdout; every message of the
			// command goes to stderr.
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "pilot mcp: serving read tools for the daemon at %s on stdin and stdout\n", target.baseURL)
			return serveMcp(ctx, target, cmd.InOrStdin(), cmd.OutOrStdout())
		},
	}
	cmd.Flags().StringVar(&flagURL, "url", "", "address of the daemon gateway, for example http://127.0.0.1:9090 (default: $"+mcpURLEnv+", else the gateway of the config)")
	return cmd
}

// mcpLogsToStderr sends the logger of internal/logging and the default slog
// logger to stderr.
func mcpLogsToStderr() {
	_ = logging.Init(&logging.Config{Level: "warn", Format: "text", Output: "stderr"})
}

// prepareMcp refuses an agent run and resolves the daemon to call.
func prepareMcp(flagURL, cfgPath string, lookupEnv func(string) (string, bool)) (mcpTarget, error) {
	if _, ok := lookupEnv(mcpExecutorEnv); ok {
		return mcpTarget{}, errMcpInAgentRun
	}
	return resolveMcpTarget(flagURL, cfgPath, lookupEnv)
}

// resolveMcpTarget picks the address (--url, then PILOT_MCP_URL, then the
// gateway of the config) and the token (PILOT_MCP_TOKEN, else the api-token
// of the config, else none). The token of the config goes only to the
// gateway of the config: a token belongs to one daemon, and an address from
// the flag or the environment may be another daemon (a port forward to a
// remote host, a typo). With such an address the token is PILOT_MCP_TOKEN or
// none, and the config file is not read at all.
func resolveMcpTarget(flagURL, cfgPath string, lookupEnv func(string) (string, bool)) (mcpTarget, error) {
	getenv := func(key string) string {
		v, _ := lookupEnv(key)
		return strings.TrimSpace(v)
	}
	t := mcpTarget{baseURL: strings.TrimSpace(flagURL), token: getenv(mcpTokenEnv)}
	if t.baseURL == "" {
		t.baseURL = getenv(mcpURLEnv)
	}
	if t.baseURL == "" {
		cfg, err := loadMcpConfig(cfgPath)
		if err != nil {
			return mcpTarget{}, err
		}
		t.baseURL = gatewayBaseURL(cfg)
		if t.token == "" {
			if auth := cfg.GatewayAuthConfig(); auth != nil {
				t.token = auth.Token
			}
		}
	}
	baseURL, err := checkMcpURL(t.baseURL)
	if err != nil {
		return mcpTarget{}, err
	}
	t.baseURL = baseURL
	return t, nil
}

// loadMcpConfig loads the config file; an absent file gives the defaults.
func loadMcpConfig(cfgPath string) (*config.Config, error) {
	if cfgPath == "" {
		cfgPath = config.DefaultConfigPath()
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return nil, fmt.Errorf("failed to load config: %w", err)
	}
	return cfg, nil
}

// checkMcpURL accepts an http or https address with a host and no user,
// query or fragment (a token goes in PILOT_MCP_TOKEN, never in the URL), and
// drops a trailing slash.
func checkMcpURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("invalid daemon address %q: want http://host:port", raw)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("invalid daemon address: it must hold no user, query or fragment; give the token in " + mcpTokenEnv)
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// serveMcp serves the MCP server on in and out until the client closes the
// stream or ctx ends.
func serveMcp(ctx context.Context, target mcpTarget, in io.Reader, out io.Writer) error {
	server := mcpserver.New(mcpserver.Options{BaseURL: target.baseURL, Token: target.token, Version: version})
	err := server.Run(ctx, &mcp.IOTransport{Reader: io.NopCloser(in), Writer: nopWriteCloser{out}})
	if err == nil || ctx.Err() != nil || errors.Is(err, io.EOF) || errors.Is(err, mcp.ErrConnectionClosed) {
		return nil
	}
	return err
}

// nopWriteCloser leaves stdout open when the transport closes.
type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }
