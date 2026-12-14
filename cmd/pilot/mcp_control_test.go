package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const mcpTestControlToken = "test-pilot-control-token"

func TestMcpCmdControlToken(t *testing.T) {
	// A config whose auth block holds a control token: the command never
	// takes it.
	withControl := mcpConfigFile(t, "auth:\n  type: api-token\n  token: config-token\n  control_token: config-control-token\n")
	absent := filepath.Join(t.TempDir(), "absent.yaml")
	tests := []struct {
		name    string
		flag    string
		tunnel  string
		env     map[string]string
		cfgPath string
		want    string
	}{
		{name: "environment sets the control token", flag: "http://127.0.0.1:7001", env: map[string]string{mcpControlTokenEnv: mcpTestControlToken}, cfgPath: absent, want: mcpTestControlToken},
		{name: "environment with the config address", env: map[string]string{mcpControlTokenEnv: " " + mcpTestControlToken + " "}, cfgPath: withControl, want: mcpTestControlToken},
		{name: "config file never sets it", cfgPath: withControl, want: ""},
		{name: "config file never sets it with an address flag", flag: "http://127.0.0.1:7001", cfgPath: withControl, want: ""},
		{name: "empty environment value", env: map[string]string{mcpControlTokenEnv: "  "}, cfgPath: withControl, want: ""},
		{name: "environment with a tunnel command", tunnel: "ssh -N -L {port}:127.0.0.1:9090 HOST", env: map[string]string{mcpControlTokenEnv: mcpTestControlToken}, cfgPath: withControl, want: mcpTestControlToken},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := prepareMcp(tt.flag, mcpTunnelConfig{command: tt.tunnel, timeout: mcpTunnelDefaultTimeout, checkPath: mcpTunnelDefaultCheck}, tt.cfgPath, mcpEnv(tt.env))
			if err != nil {
				t.Fatalf("prepareMcp: %v", err)
			}
			if got.controlToken != tt.want {
				t.Errorf("control token = %q, want %q", got.controlToken, tt.want)
			}
			if got.token == "config-control-token" {
				t.Errorf("read token = the control token of the config")
			}
		})
	}
}

func TestMcpCmdControlAddress(t *testing.T) {
	tests := []struct {
		name    string
		url     string
		control bool
		wantErr bool
	}{
		{name: "remote plain http with a control token", url: "http://daemon.example.test:9090", control: true, wantErr: true},
		{name: "remote plain http by IP with a control token", url: "http://10.0.0.5:9090", control: true, wantErr: true},
		{name: "remote plain http without a control token", url: "http://daemon.example.test:9090"},
		{name: "loopback IPv4", url: "http://127.0.0.1:9090", control: true},
		{name: "loopback IPv4 range", url: "http://127.0.0.2:9090", control: true},
		{name: "loopback IPv6", url: "http://[::1]:9090", control: true},
		{name: "localhost", url: "http://localhost:9090", control: true},
		{name: "remote https", url: "https://daemon.example.test", control: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := map[string]string{}
			if tt.control {
				env[mcpControlTokenEnv] = mcpTestControlToken
			}
			got, err := prepareMcp(tt.url, mcpTunnelConfig{}, filepath.Join(t.TempDir(), "absent.yaml"), mcpEnv(env))
			if tt.wantErr {
				if !errors.Is(err, errMcpControlPlain) {
					t.Fatalf("err = %v, want %v", err, errMcpControlPlain)
				}
				if strings.Contains(err.Error(), mcpTestControlToken) {
					t.Errorf("error %q holds the control token", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("prepareMcp: %v", err)
			}
			if tt.control && got.controlToken != mcpTestControlToken {
				t.Errorf("control token = %q, want the environment value", got.controlToken)
			}
		})
	}
}

// TestMcpCmdControlStartLine runs pilot mcp through the root command and
// checks the start line of the control tools and the tool list.
func TestMcpCmdControlStartLine(t *testing.T) {
	tests := []struct {
		name      string
		control   string
		wantLine  string
		wantTools int
	}{
		{name: "off", wantLine: "control tools: off", wantTools: 18},
		{name: "on", control: mcpTestControlToken, wantLine: "control tools: on", wantTools: 21},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(mcpExecutorEnv, "")
			if err := os.Unsetenv(mcpExecutorEnv); err != nil {
				t.Fatal(err)
			}
			t.Setenv(mcpURLEnv, "")
			t.Setenv(mcpTokenEnv, mcpTestToken)
			t.Setenv(mcpControlTokenEnv, tt.control)
			daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{}`))
			}))
			t.Cleanup(daemon.Close)

			inR, inW := io.Pipe()
			outR, outW := io.Pipe()
			var errOut bytes.Buffer
			restore := mcpCaptureStdout(t)
			root := mcpRoot(t, inR, outW, &errOut, "mcp", "--url", daemon.URL, "--config", filepath.Join(t.TempDir(), "absent.yaml"))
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
			res, err := cs.ListTools(ctx, nil)
			if err != nil {
				t.Fatalf("ListTools: %v", err)
			}
			if len(res.Tools) != tt.wantTools {
				t.Errorf("server lists %d tools, want %d", len(res.Tools), tt.wantTools)
			}
			_ = cs.Close()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("pilot mcp ended with %v", err)
				}
			case <-ctx.Done():
				t.Fatal("pilot mcp did not end after the client closed the stream")
			}
			_ = restore()
			if !strings.Contains(errOut.String(), tt.wantLine+"\n") {
				t.Errorf("stderr = %q, want the line %q", errOut.String(), tt.wantLine)
			}
			if strings.Contains(errOut.String(), mcpTestControlToken) || strings.Contains(errOut.String(), mcpTestToken) {
				t.Errorf("stderr holds a token: %q", errOut.String())
			}
		})
	}
}
