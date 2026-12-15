package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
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
	// mcpControlTokenEnv gives the control token (GH-7054): the only source,
	// with no flag and no config key, so the control tools exist only when
	// the operator sets it on purpose.
	mcpControlTokenEnv = "PILOT_MCP_CONTROL_TOKEN"
	// mcpExecutorEnv marks an agent run of Pilot.
	mcpExecutorEnv = "PILOT_EXECUTOR"
)

// errMcpInAgentRun refuses pilot mcp inside an agent run of Pilot.
var errMcpInAgentRun = errors.New("pilot mcp does not run inside a Pilot agent run")

// errMcpControlPlain refuses a control token for a remote address without TLS.
var errMcpControlPlain = errors.New("a control token must not go over a plain connection to a remote host: give " + mcpControlTokenEnv + " only with a loopback address, an https address or a tunnel command")

// mcpTarget is the daemon that pilot mcp calls. With a tunnel the address
// and the transport are set when the tunnel starts.
type mcpTarget struct {
	baseURL string
	token   string
	// controlToken is PILOT_MCP_CONTROL_TOKEN or empty; never from the
	// config file.
	controlToken string
	tunnel       mcpTunnelConfig
	// transport starts the tunnel again when it ended; nil without a
	// tunnel command.
	transport http.RoundTripper
}

func newMcpCmd() *cobra.Command {
	var flagURL string
	var flagTunnel mcpTunnelConfig

	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Serve read tools for the running daemon to an MCP client on stdin and stdout",
		Long: `Serve a Model Context Protocol server on stdin and stdout until the client
closes the stream. Its tools read the state of a running daemon (status, queue,
history, run logs, metrics, autopilot, executions, tasks, usage, daily cap,
approvals, briefs, docs search) through the daemon API. No read tool changes
state, and the command opens no store, log file or project directory.

With PILOT_MCP_CONTROL_TOKEN set, the server also has the control tools
pilot_admission_pause, pilot_admission_resume, pilot_upgrade_start and
pilot_approval_decide: POST calls to the control routes of the daemon with
that token (never the read token). An approve of a pull request can merge
it. The control token comes only from the environment, never from a flag or the config file.
With it, an address that is not a loopback address and not https is refused.

The daemon address is --url, else PILOT_MCP_URL, else the gateway of the config.
The token is PILOT_MCP_TOKEN, else the api-token of the config's auth block;
the token of the config goes only to the gateway of the config, so with --url
or PILOT_MCP_URL the token is PILOT_MCP_TOKEN or none.

For a daemon on a remote host, give --tunnel-command (else
PILOT_MCP_TUNNEL_COMMAND): a command that forwards a local port to the gateway
port of the daemon, with the placeholder {port} for the local port. The command
picks a free local port, starts the tunnel, waits until the daemon answers on
--tunnel-remote-check (up to --tunnel-timeout), serves, and stops the tunnel
when it ends: one tunnel for each client. When the tunnel ends while the
server runs (an idle time-out of a port forward, for example), the next tool
call starts it again on the same local port. The address is then
http://127.0.0.1:{port}, the config file is not read, and the token is
PILOT_MCP_TOKEN or none. The output of the tunnel goes to stderr, each line
with the prefix "tunnel: ". --tunnel-command and an address (--url or
PILOT_MCP_URL) together are an error. Without a tunnel command, forward the
port by hand and give the local address with --url.

Examples of a tunnel command (9090 is the gateway port of the remote daemon):
  pilot mcp --tunnel-command 'ssh -N -L {port}:127.0.0.1:9090 HOST'
  pilot mcp --tunnel-command 'aws ssm start-session --target INSTANCE_ID --document-name AWS-StartPortForwardingSession --parameters portNumber=9090,localPortNumber={port}'

pilot mcp install builds the client entry and prints it or runs claude mcp
add. Example client entry:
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
			target, err := prepareMcp(flagURL, flagTunnel, cfgFile, os.LookupEnv)
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			// Only protocol messages go to stdout; every message of the
			// command and of the tunnel goes to stderr.
			stderr := &mcpLockedWriter{w: cmd.ErrOrStderr()}
			if target.tunnel.command != "" {
				tunnel, err := startMcpTunnel(ctx, target.tunnel, stderr)
				if err != nil {
					return err
				}
				// The deferred stop also runs after a signal (serveMcp
				// returns when ctx ends) and after an error of serveMcp.
				defer tunnel.stop()
				target.baseURL = tunnel.baseURL
				target.transport = tunnel.transport()
			}
			_, _ = fmt.Fprintf(stderr, "pilot mcp: serving read tools for the daemon at %s on stdin and stdout\n", target.baseURL)
			controlState := "off"
			if target.controlToken != "" {
				controlState = "on"
			}
			_, _ = fmt.Fprintf(stderr, "pilot mcp: control tools: %s\n", controlState)
			return serveMcp(ctx, target, cmd.InOrStdin(), cmd.OutOrStdout())
		},
	}
	cmd.Flags().StringVar(&flagURL, "url", "", "address of the daemon gateway, for example http://127.0.0.1:9090 (default: $"+mcpURLEnv+", else the gateway of the config)")
	cmd.Flags().StringVar(&flagTunnel.command, "tunnel-command", "", "command that forwards the local port {port} to a remote daemon; started on a free port and stopped at the end (default: $"+mcpTunnelCommandEnv+")")
	cmd.Flags().DurationVar(&flagTunnel.timeout, "tunnel-timeout", mcpTunnelDefaultTimeout, "how long to wait until the daemon answers through the tunnel")
	cmd.Flags().StringVar(&flagTunnel.checkPath, "tunnel-remote-check", mcpTunnelDefaultCheck, "route that the wait for the tunnel calls; any HTTP answer counts")
	// pilot mcp with no subcommand serves; an unknown word is the cobra
	// error of cobra.NoArgs and starts no server.
	cmd.AddCommand(newMcpInstallCmd())
	return cmd
}

// mcpLogsToStderr sends the logger of internal/logging and the default slog
// logger to stderr.
func mcpLogsToStderr() {
	_ = logging.Init(&logging.Config{Level: "warn", Format: "text", Output: "stderr"})
}

// prepareMcp refuses an agent run and resolves the daemon to call. The
// refusal comes before each tunnel step. With a tunnel command the token
// follows the rule of an address from the flag: PILOT_MCP_TOKEN or none, and
// the config file is not read. The control token is PILOT_MCP_CONTROL_TOKEN
// or none, with any address source; with it, a remote address must be https
// (the address of a tunnel is loopback).
func prepareMcp(flagURL string, flagTunnel mcpTunnelConfig, cfgPath string, lookupEnv func(string) (string, bool)) (mcpTarget, error) {
	if _, ok := lookupEnv(mcpExecutorEnv); ok {
		return mcpTarget{}, errMcpInAgentRun
	}
	tunnel, err := resolveMcpTunnel(flagURL, flagTunnel, lookupEnv)
	if err != nil {
		return mcpTarget{}, err
	}
	controlToken, _ := lookupEnv(mcpControlTokenEnv)
	controlToken = strings.TrimSpace(controlToken)
	if tunnel.command != "" {
		token, _ := lookupEnv(mcpTokenEnv)
		return mcpTarget{token: strings.TrimSpace(token), controlToken: controlToken, tunnel: tunnel}, nil
	}
	target, err := resolveMcpTarget(flagURL, cfgPath, lookupEnv)
	if err != nil {
		return mcpTarget{}, err
	}
	if controlToken != "" && !mcpControlSafeURL(target.baseURL) {
		return mcpTarget{}, errMcpControlPlain
	}
	target.controlToken = controlToken
	return target, nil
}

// mcpControlSafeURL reports whether a control token may go to the address:
// an https address, or an address whose host is localhost or a loopback IP.
func mcpControlSafeURL(baseURL string) bool {
	u, err := url.Parse(baseURL)
	if err != nil {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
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
		t.baseURL = mcpConfigGatewayURL(cfg)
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

// mcpConfigGatewayURL is the address of the gateway of the config. A host
// that is an unspecified address (0.0.0.0, ::, or empty) is a bind address
// of the daemon, not an address to call: it is replaced by 127.0.0.1, the
// daemon on this machine (GH-7082). Only the address of the config gets
// this: an address from --url, PILOT_MCP_URL or a tunnel stays as it is.
func mcpConfigGatewayURL(cfg *config.Config) string {
	host := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(cfg.Gateway.Host), "["), "]")
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(cfg.Gateway.Port))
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
	server := mcpserver.New(mcpserver.Options{BaseURL: target.baseURL, Token: target.token, ControlToken: target.controlToken, Version: version, Transport: target.transport})
	err := server.Run(ctx, &mcp.IOTransport{Reader: io.NopCloser(in), Writer: nopWriteCloser{out}})
	if err == nil || ctx.Err() != nil || errors.Is(err, io.EOF) || errors.Is(err, mcp.ErrConnectionClosed) {
		return nil
	}
	return err
}

// nopWriteCloser leaves stdout open when the transport closes.
type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }
