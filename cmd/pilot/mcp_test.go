package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"

	"github.com/qf-studio/pilot/internal/config"
	"github.com/qf-studio/pilot/internal/logging"
)

const mcpTestToken = "test-pilot-api-token"

// mcpEnv is a lookupEnv over a fixed map.
func mcpEnv(vals map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		v, ok := vals[key]
		return v, ok
	}
}

// mcpConfigFile writes a config with the gateway 127.0.0.2:9345 and the auth
// block auth (empty: none).
func mcpConfigFile(t *testing.T, auth string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	body := "version: \"1.0\"\ngateway:\n  host: \"127.0.0.2\"\n  port: 9345\n" + auth
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestMcpCmdAddressOrder(t *testing.T) {
	cfgPath := mcpConfigFile(t, "")
	absent := filepath.Join(t.TempDir(), "absent.yaml")
	tests := []struct {
		name    string
		flag    string
		env     map[string]string
		cfgPath string
		want    string
		wantErr string
	}{
		{name: "flag before environment and config", flag: "http://127.0.0.1:7001", env: map[string]string{mcpURLEnv: "http://127.0.0.1:7002"}, cfgPath: cfgPath, want: "http://127.0.0.1:7001"},
		{name: "environment before config", env: map[string]string{mcpURLEnv: "http://127.0.0.1:7002"}, cfgPath: cfgPath, want: "http://127.0.0.1:7002"},
		{name: "config without flag and environment", cfgPath: cfgPath, want: "http://127.0.0.2:9345"},
		{name: "flag with an absent config", flag: "http://127.0.0.1:7001/", cfgPath: absent, want: "http://127.0.0.1:7001"},
		{name: "environment with an absent config", env: map[string]string{mcpURLEnv: "https://daemon.test:9090"}, cfgPath: absent, want: "https://daemon.test:9090"},
		{name: "absent config without flag and environment", cfgPath: absent, want: gatewayBaseURL(config.DefaultConfig())},
		{name: "address with a query", flag: "http://127.0.0.1:7001?token=x", cfgPath: absent, wantErr: "must hold no user, query or fragment"},
		{name: "address without a scheme", flag: "127.0.0.1:7001", cfgPath: absent, wantErr: "invalid daemon address"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveMcpTarget(tt.flag, tt.cfgPath, mcpEnv(tt.env))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want one holding %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveMcpTarget: %v", err)
			}
			if got.baseURL != tt.want {
				t.Errorf("address = %q, want %q", got.baseURL, tt.want)
			}
		})
	}
}

func TestMcpCmdTokenOrder(t *testing.T) {
	withToken := mcpConfigFile(t, "auth:\n  type: api-token\n  token: config-token\n")
	claudeCode := mcpConfigFile(t, "auth:\n  type: claude-code\n  token: unused-token\n")
	absent := filepath.Join(t.TempDir(), "absent.yaml")
	tests := []struct {
		name    string
		env     map[string]string
		flag    string
		cfgPath string
		want    string
	}{
		{name: "environment before config", env: map[string]string{mcpTokenEnv: mcpTestToken}, cfgPath: withToken, want: mcpTestToken},
		{name: "config api-token", cfgPath: withToken, want: "config-token"},
		{name: "config api-token stays home with an address flag", flag: "http://127.0.0.1:7001", cfgPath: withToken, want: ""},
		{name: "config auth that is not an api-token", cfgPath: claudeCode, want: ""},
		{name: "absent config", flag: "http://127.0.0.1:7001", cfgPath: absent, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveMcpTarget(tt.flag, tt.cfgPath, mcpEnv(tt.env))
			if err != nil {
				t.Fatalf("resolveMcpTarget: %v", err)
			}
			if got.token != tt.want {
				t.Errorf("token = %q, want %q", got.token, tt.want)
			}
		})
	}
}

// TestMcpCmdConfigTokenStaysWithConfigAddress pins that the token of the
// config goes only to the gateway of the config: a token belongs to one
// daemon, and an address from the flag or PILOT_MCP_URL may be another one.
func TestMcpCmdConfigTokenStaysWithConfigAddress(t *testing.T) {
	withToken := mcpConfigFile(t, "auth:\n  type: api-token\n  token: config-token\n")
	broken := filepath.Join(t.TempDir(), "broken.yaml")
	if err := os.WriteFile(broken, []byte("gateway: [this is not: yaml\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name      string
		flag      string
		env       map[string]string
		cfgPath   string
		wantURL   string
		wantToken string
	}{
		{name: "flag address without env token", flag: "http://127.0.0.1:7001", cfgPath: withToken, wantURL: "http://127.0.0.1:7001", wantToken: ""},
		{name: "env address without env token", env: map[string]string{mcpURLEnv: "http://127.0.0.1:7002"}, cfgPath: withToken, wantURL: "http://127.0.0.1:7002", wantToken: ""},
		{name: "flag address with env token", flag: "http://127.0.0.1:7001", env: map[string]string{mcpTokenEnv: mcpTestToken}, cfgPath: withToken, wantURL: "http://127.0.0.1:7001", wantToken: mcpTestToken},
		{name: "config address with config token", cfgPath: withToken, wantURL: "http://127.0.0.2:9345", wantToken: "config-token"},
		{name: "config address with env token", env: map[string]string{mcpTokenEnv: mcpTestToken}, cfgPath: withToken, wantURL: "http://127.0.0.2:9345", wantToken: mcpTestToken},
		{name: "flag address with a config that does not parse", flag: "http://127.0.0.1:7001", cfgPath: broken, wantURL: "http://127.0.0.1:7001", wantToken: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveMcpTarget(tt.flag, tt.cfgPath, mcpEnv(tt.env))
			if err != nil {
				t.Fatalf("resolveMcpTarget: %v", err)
			}
			if got.baseURL != tt.wantURL {
				t.Errorf("address = %q, want %q", got.baseURL, tt.wantURL)
			}
			if got.token != tt.wantToken {
				t.Errorf("token = %q, want %q", got.token, tt.wantToken)
			}
		})
	}
}

// mcpRoot is the root command of main with the real root pre-run and the
// command pilot mcp.
func mcpRoot(t *testing.T, stdin io.Reader, stdout, stderr io.Writer, args ...string) *cobra.Command {
	t.Helper()
	prevCfgFile := cfgFile
	prevLog := slog.Default()
	t.Cleanup(func() {
		cfgFile = prevCfgFile
		// The pre-run of pilot mcp sends the loggers to stderr: give the
		// next tests the defaults back.
		_ = logging.Init(logging.DefaultConfig())
		slog.SetDefault(prevLog)
	})
	root := &cobra.Command{Use: "pilot"}
	root.PersistentPreRun = rootPersistentPreRun
	root.PersistentFlags().StringVar(&cfgFile, "config", "", "config file")
	root.AddCommand(newMcpCmd())
	root.SetIn(stdin)
	root.SetOut(stdout)
	root.SetErr(stderr)
	root.SetArgs(args)
	return root
}

// mcpCaptureStdout swaps os.Stdout for a pipe and returns a function that
// restores it and returns what was written.
func mcpCaptureStdout(t *testing.T) func() string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	prev := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	restored := false
	restore := func() string {
		if restored {
			return ""
		}
		restored = true
		os.Stdout = prev
		_ = w.Close()
		return <-done
	}
	t.Cleanup(func() { restore() })
	return restore
}

func TestMcpCmdRefusesAgentRun(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
	}{
		{"PILOT_EXECUTOR set", map[string]string{mcpExecutorEnv: "1"}},
		{"PILOT_EXECUTOR empty", map[string]string{mcpExecutorEnv: ""}},
		{"PILOT_EXECUTOR with an address", map[string]string{mcpExecutorEnv: "1", mcpURLEnv: "http://127.0.0.1:7001"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := prepareMcp("", mcpTunnelConfig{}, filepath.Join(t.TempDir(), "absent.yaml"), mcpEnv(tt.env))
			if !errors.Is(err, errMcpInAgentRun) {
				t.Errorf("err = %v, want %v", err, errMcpInAgentRun)
			}
		})
	}

	t.Run("command", func(t *testing.T) {
		t.Setenv(mcpExecutorEnv, "1")
		var out, errOut bytes.Buffer
		restore := mcpCaptureStdout(t)
		root := mcpRoot(t, strings.NewReader(""), &out, &errOut, "mcp", "--url", "http://127.0.0.1:7001", "--config", filepath.Join(t.TempDir(), "absent.yaml"))
		err := root.Execute()
		stdout := restore()
		if err == nil || err.Error() != "pilot mcp does not run inside a Pilot agent run" {
			t.Fatalf("err = %v, want the refusal", err)
		}
		if code := exitCodeOf(err); code != 1 {
			t.Errorf("exit code = %d, want 1", code)
		}
		if !strings.Contains(errOut.String(), "pilot mcp does not run inside a Pilot agent run") {
			t.Errorf("stderr = %q, want the refusal", errOut.String())
		}
		if out.Len() != 0 || stdout != "" {
			t.Errorf("stdout = %q / %q, want nothing", out.String(), stdout)
		}
	})
}

// TestMcpCmdServesToolsOnStdio runs pilot mcp through the root command
// against a fake daemon, with a real MCP client on its stdin and stdout. The
// pre-run and the command print nothing to the process stdout, and the
// stream carries only protocol messages.
func TestMcpCmdServesToolsOnStdio(t *testing.T) {
	t.Setenv(mcpExecutorEnv, "")
	if err := os.Unsetenv(mcpExecutorEnv); err != nil {
		t.Fatal(err)
	}
	t.Setenv(mcpTokenEnv, mcpTestToken)
	t.Setenv(mcpURLEnv, "")

	var gotAuth atomic.Value
	gotAuth.Store("")
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth.Store(r.Header.Get("Authorization"))
		if r.URL.Path != "/api/v1/status" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"running":true}`))
	}))
	t.Cleanup(daemon.Close)

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	var errOut bytes.Buffer
	restore := mcpCaptureStdout(t)
	// A config that would run the run_as_user preflight in the root pre-run.
	cfgPath := runAsUserConfigFile(t, "")
	root := mcpRoot(t, inR, outW, &errOut, "mcp", "--url", daemon.URL, "--config", cfgPath)

	done := make(chan error, 1)
	go func() {
		err := root.Execute()
		_ = outW.Close()
		done <- err
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0"}, nil).
		Connect(ctx, &mcp.IOTransport{Reader: outR, Writer: inW}, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	if info := cs.InitializeResult().ServerInfo; info.Name != "pilot" || info.Version != version {
		t.Errorf("server info = %q %q, want pilot %q", info.Name, info.Version, version)
	}
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "pilot_status"})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError || len(res.Content) != 1 || res.Content[0].(*mcp.TextContent).Text != `{"running":true}` {
		t.Errorf("result = %+v, want the body of the route", res.Content)
	}
	if got := gotAuth.Load().(string); got != "Bearer "+mcpTestToken {
		t.Errorf("Authorization = %q, want the token of %s", got, mcpTokenEnv)
	}
	_ = cs.Close()

	select {
	case err := <-done:
		if err != nil {
			t.Errorf("pilot mcp ended with %v, want nil once the client closes the stream", err)
		}
	case <-ctx.Done():
		t.Fatal("pilot mcp did not end after the client closed the stream")
	}
	if stdout := restore(); stdout != "" {
		t.Errorf("the process stdout got %q, want nothing: only protocol messages go to the stream", stdout)
	}
	if strings.Contains(errOut.String(), mcpTestToken) {
		t.Errorf("stderr holds the token: %q", errOut.String())
	}
	if !strings.Contains(errOut.String(), "pilot mcp: serving read tools for the daemon at "+daemon.URL) {
		t.Errorf("stderr = %q, want the start line", errOut.String())
	}
}
