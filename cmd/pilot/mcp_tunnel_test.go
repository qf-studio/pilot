package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// mcpTunnelFlags is the tunnel flags with their defaults and the command
// command.
func mcpTunnelFlags(command string) mcpTunnelConfig {
	return mcpTunnelConfig{command: command, timeout: mcpTunnelDefaultTimeout, checkPath: mcpTunnelDefaultCheck}
}

// mcpTestBuffer is a buffer safe for concurrent use: the tunnel writes to
// stderr from its own goroutines while a test reads it.
type mcpTestBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *mcpTestBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *mcpTestBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestMcpTunnelFlagRules(t *testing.T) {
	withToken := mcpConfigFile(t, "auth:\n  type: api-token\n  token: config-token\n")
	broken := filepath.Join(t.TempDir(), "broken.yaml")
	if err := os.WriteFile(broken, []byte("gateway: [this is not: yaml\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const tunnel = "ssh -N -L {port}:127.0.0.1:9090 HOST"
	tests := []struct {
		name        string
		flagURL     string
		flags       mcpTunnelConfig
		env         map[string]string
		cfgPath     string
		wantErr     string
		wantCommand string
		wantToken   string
	}{
		{name: "tunnel command with --url", flagURL: "http://127.0.0.1:7001", flags: mcpTunnelFlags(tunnel), cfgPath: withToken, wantErr: "use --url or --tunnel-command, not both"},
		{name: "tunnel command with PILOT_MCP_URL", flags: mcpTunnelFlags(tunnel), env: map[string]string{mcpURLEnv: "http://127.0.0.1:7002"}, cfgPath: withToken, wantErr: "use --url or --tunnel-command, not both"},
		{name: "tunnel environment value with --url", flagURL: "http://127.0.0.1:7001", flags: mcpTunnelFlags(""), env: map[string]string{mcpTunnelCommandEnv: tunnel}, cfgPath: withToken, wantErr: "use --url or --tunnel-command, not both"},
		{name: "text without the placeholder", flags: mcpTunnelFlags("ssh -N -L 9090:127.0.0.1:9090 HOST"), cfgPath: withToken, wantErr: "the tunnel command needs the placeholder {port}"},
		{name: "environment text without the placeholder", flags: mcpTunnelFlags(""), env: map[string]string{mcpTunnelCommandEnv: "ssh HOST"}, cfgPath: withToken, wantErr: "the tunnel command needs the placeholder {port}"},
		{name: "timeout of zero", flags: mcpTunnelConfig{command: tunnel, checkPath: mcpTunnelDefaultCheck}, cfgPath: withToken, wantErr: "--tunnel-timeout must be above zero"},
		{name: "check route without a slash", flags: mcpTunnelConfig{command: tunnel, timeout: time.Second, checkPath: "api/v1/status"}, cfgPath: withToken, wantErr: "must be a route path that begins with /"},
		{name: "config token not used", flags: mcpTunnelFlags(tunnel), cfgPath: withToken, wantCommand: tunnel, wantToken: ""},
		{name: "PILOT_MCP_TOKEN used", flags: mcpTunnelFlags(tunnel), env: map[string]string{mcpTokenEnv: mcpTestToken}, cfgPath: withToken, wantCommand: tunnel, wantToken: mcpTestToken},
		{name: "config file not read", flags: mcpTunnelFlags(tunnel), env: map[string]string{mcpTokenEnv: mcpTestToken}, cfgPath: broken, wantCommand: tunnel, wantToken: mcpTestToken},
		{name: "environment value as the fallback", flags: mcpTunnelFlags(""), env: map[string]string{mcpTunnelCommandEnv: tunnel, mcpURLEnv: ""}, cfgPath: withToken, wantCommand: tunnel},
		{name: "flag before the environment value", flags: mcpTunnelFlags(tunnel), env: map[string]string{mcpTunnelCommandEnv: "other {port}"}, cfgPath: withToken, wantCommand: tunnel},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := prepareMcp(tt.flagURL, tt.flags, tt.cfgPath, mcpEnv(tt.env))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want one holding %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("prepareMcp: %v", err)
			}
			if got.tunnel.command != tt.wantCommand {
				t.Errorf("tunnel command = %q, want %q", got.tunnel.command, tt.wantCommand)
			}
			if got.baseURL != "" {
				t.Errorf("address = %q, want none before the tunnel starts", got.baseURL)
			}
			if got.token != tt.wantToken {
				t.Errorf("token = %q, want %q", got.token, tt.wantToken)
			}
		})
	}
}

// TestMcpTunnelRefusesAgentRunFirst pins that the refusal inside an agent run
// comes before each tunnel step: no flag check, no process.
func TestMcpTunnelRefusesAgentRunFirst(t *testing.T) {
	t.Run("before the flag rules", func(t *testing.T) {
		env := map[string]string{mcpExecutorEnv: "1", mcpTunnelCommandEnv: "no placeholder"}
		_, err := prepareMcp("http://127.0.0.1:7001", mcpTunnelFlags(""), filepath.Join(t.TempDir(), "absent.yaml"), mcpEnv(env))
		if !errors.Is(err, errMcpInAgentRun) {
			t.Errorf("err = %v, want %v", err, errMcpInAgentRun)
		}
	})

	t.Run("before a process starts", func(t *testing.T) {
		t.Setenv(mcpExecutorEnv, "1")
		t.Setenv(mcpURLEnv, "")
		marker := filepath.Join(t.TempDir(), "tunnel-started")
		var out bytes.Buffer
		errOut := &mcpTestBuffer{}
		restore := mcpCaptureStdout(t)
		root := mcpRoot(t, strings.NewReader(""), &out, errOut, "mcp",
			"--tunnel-command", "touch '"+marker+"' # {port}", "--tunnel-timeout", "2s",
			"--config", filepath.Join(t.TempDir(), "absent.yaml"))
		err := root.Execute()
		stdout := restore()
		if err == nil || err.Error() != errMcpInAgentRun.Error() {
			t.Fatalf("err = %v, want the refusal", err)
		}
		// A started command would have written the marker by now.
		time.Sleep(200 * time.Millisecond)
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Errorf("the marker of the tunnel command exists (stat err %v): the tunnel started inside an agent run", err)
		}
		if out.Len() != 0 || stdout != "" {
			t.Errorf("stdout = %q / %q, want nothing", out.String(), stdout)
		}
	})
}
