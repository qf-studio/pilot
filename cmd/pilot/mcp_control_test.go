package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/qf-studio/pilot/internal/gateway"
	"github.com/qf-studio/pilot/internal/mcpserver"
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
		// GH-7082: an unspecified address from --url is not replaced.
		{name: "bind-all address from the flag with a control token", url: "http://0.0.0.0:9090", control: true, wantErr: true},
		{name: "bind-all IPv6 address from the flag with a control token", url: "http://[::]:9090", control: true, wantErr: true},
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
		{name: "on", control: mcpTestControlToken, wantLine: "control tools: on", wantTools: 23},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(mcpExecutorEnv, "")
			if err := os.Unsetenv(mcpExecutorEnv); err != nil {
				t.Fatal(err)
			}
			t.Setenv(mcpURLEnv, "")
			// GH-7082: a tunnel command of the machine must not turn the
			// --url of the test into the error "not both".
			t.Setenv(mcpTunnelCommandEnv, "")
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

// mcpBindAllConfig writes a config with the gateway host and port and the
// auth block of a read token.
func mcpBindAllConfig(t *testing.T, host string, port int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	body := fmt.Sprintf("version: \"1.0\"\ngateway:\n  host: %q\n  port: %d\nauth:\n  type: api-token\n  token: config-token\n", host, port)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestMcpCmdControlConfigBindAll: a config gateway host that is a bind-all
// address is called as 127.0.0.1, so a control token is accepted (GH-7082);
// the read path gets the same address.
func TestMcpCmdControlConfigBindAll(t *testing.T) {
	tests := []struct {
		name    string
		host    string
		control bool
		want    string
	}{
		{name: "0.0.0.0 with a control token", host: "0.0.0.0", control: true, want: "http://127.0.0.1:9345"},
		{name: ":: with a control token", host: "::", control: true, want: "http://127.0.0.1:9345"},
		{name: "[::] with a control token", host: "[::]", control: true, want: "http://127.0.0.1:9345"},
		{name: "empty host with a control token", host: "", control: true, want: "http://127.0.0.1:9345"},
		{name: "0.0.0.0, read tools only", host: "0.0.0.0", want: "http://127.0.0.1:9345"},
		{name: "loopback IPv6 host", host: "::1", control: true, want: "http://[::1]:9345"},
		{name: "a host name stays", host: "daemon.example.test", want: "http://daemon.example.test:9345"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := map[string]string{}
			if tt.control {
				env[mcpControlTokenEnv] = mcpTestControlToken
			}
			got, err := prepareMcp("", mcpTunnelConfig{}, mcpBindAllConfig(t, tt.host, 9345), mcpEnv(env))
			if err != nil {
				t.Fatalf("prepareMcp: %v", err)
			}
			if got.baseURL != tt.want {
				t.Errorf("address = %q, want %q", got.baseURL, tt.want)
			}
		})
	}

	// A remote plain host of the config with a control token is still
	// refused.
	if _, err := prepareMcp("", mcpTunnelConfig{}, mcpBindAllConfig(t, "10.0.0.5", 9345), mcpEnv(map[string]string{mcpControlTokenEnv: mcpTestControlToken})); !errors.Is(err, errMcpControlPlain) {
		t.Errorf("remote config host with a control token: err = %v, want %v", err, errMcpControlPlain)
	}

	t.Run("the command starts and calls 127.0.0.1", func(t *testing.T) {
		var hosts []string
		var mu sync.Mutex
		daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			hosts = append(hosts, r.Method+" "+r.Host+" "+r.Header.Get("Authorization"))
			mu.Unlock()
			_, _ = w.Write([]byte(`{"paused":true,"owners":["operator"]}`))
		}))
		t.Cleanup(daemon.Close)
		u, err := url.Parse(daemon.URL)
		if err != nil {
			t.Fatal(err)
		}
		port, err := strconv.Atoi(u.Port())
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv(mcpExecutorEnv, "")
		if err := os.Unsetenv(mcpExecutorEnv); err != nil {
			t.Fatal(err)
		}
		t.Setenv(mcpURLEnv, "")
		t.Setenv(mcpTunnelCommandEnv, "")
		t.Setenv(mcpTokenEnv, "")
		t.Setenv(mcpControlTokenEnv, mcpTestControlToken)

		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		var errOut bytes.Buffer
		restore := mcpCaptureStdout(t)
		root := mcpRoot(t, inR, outW, &errOut, "mcp", "--config", mcpBindAllConfig(t, "0.0.0.0", port))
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
			_ = restore()
			t.Fatalf("client connect: %v (stderr %q)", err, errOut.String())
		}
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "pilot_admission_pause"})
		if err != nil {
			t.Fatalf("CallTool: %v", err)
		}
		if res.IsError {
			t.Errorf("pilot_admission_pause gave a tool error: %+v", res.Content)
		}
		if _, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "pilot_status"}); err != nil {
			t.Fatalf("CallTool pilot_status: %v", err)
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
		if !strings.Contains(errOut.String(), "control tools: on\n") || !strings.Contains(errOut.String(), "http://127.0.0.1:"+u.Port()) {
			t.Errorf("stderr = %q, want control tools on and the address 127.0.0.1", errOut.String())
		}
		mu.Lock()
		defer mu.Unlock()
		want := []string{
			"POST 127.0.0.1:" + u.Port() + " Bearer " + mcpTestControlToken,
			"GET 127.0.0.1:" + u.Port() + " Bearer config-token",
		}
		if strings.Join(hosts, "\n") != strings.Join(want, "\n") {
			t.Errorf("daemon calls = %q, want %q", hosts, want)
		}
	})
}

// TestMcpCmdControlRoutesOff runs a control tool against a real gateway of
// the type api-token with the control routes off: the gateway answers 404
// "control routes are off" before the read token, and the tool says that
// the daemon has no control routes, not that it refused the token (GH-7082).
func TestMcpCmdControlRoutesOff(t *testing.T) {
	gw := gateway.NewServerWithAuth(&gateway.Config{Host: "127.0.0.1", Port: 0}, &gateway.AuthConfig{Type: gateway.AuthTypeAPIToken, Token: mcpTestToken})
	gw.SetControlToken("", "no control token")
	daemon := httptest.NewServer(gw.Handler())
	t.Cleanup(daemon.Close)

	req, err := http.NewRequest(http.MethodPost, daemon.URL+"/api/v1/control/ping", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+mcpTestControlToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound || strings.TrimSpace(string(raw)) != `{"error":"control routes are off"}` {
		t.Fatalf("POST /api/v1/control/ping = %d %q, want 404 {\"error\":\"control routes are off\"}", resp.StatusCode, raw)
	}

	server := mcpserver.New(mcpserver.Options{BaseURL: daemon.URL, Token: mcpTestToken, ControlToken: mcpTestControlToken, Version: "test"})
	clientT, serverT := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	go func() { _ = server.Run(ctx, serverT) }()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0"}, nil).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer func() { _ = cs.Close() }()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "pilot_admission_pause"})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	var text string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			text += tc.Text
		}
	}
	if want := "the daemon has no control routes (they need a control token and run_as_user in its config)"; !res.IsError || text != want {
		t.Errorf("result = %q (error %v), want the tool error %q", text, res.IsError, want)
	}
}
