//go:build unix

package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/qf-studio/pilot/internal/procgroup"
)

// mcpTunnelHelperEnv marks a run of the test binary as the helper process of
// the tunnel tests.
const mcpTunnelHelperEnv = "PILOT_MCP_TUNNEL_TEST_HELPER"

// mcpTunnelHelperLife ends a helper process that nothing stopped, so a
// failed test leaves no process behind for long.
const mcpTunnelHelperLife = 60 * time.Second

// TestMcpTunnelHelperProcess is no test: it is the helper process that the
// tunnel commands of the tests start. Its arguments come after "--":
//
//	http PORT DELAY_MS LIFE_MS        after DELAY_MS, answer 404 "helper port PORT" on
//	                                  127.0.0.1:PORT; end after LIFE_MS (0: mcpTunnelHelperLife)
//	forward PORT TARGET PIDFILE       write the pid to PIDFILE and copy each TCP
//	                                  connection on 127.0.0.1:PORT to TARGET
//	once PORT                         answer 404 "helper port PORT" on 127.0.0.1:PORT
//	                                  one time, then end
func TestMcpTunnelHelperProcess(t *testing.T) {
	if os.Getenv(mcpTunnelHelperEnv) != "1" {
		t.Skip("helper process of the tunnel tests")
	}
	args := os.Args
	for i, a := range args {
		if a == "--" {
			args = args[i+1:]
			break
		}
	}
	if len(args) < 2 {
		_, _ = fmt.Fprintln(os.Stderr, "helper: no mode")
		os.Exit(2)
	}
	addr := "127.0.0.1:" + args[1]
	life := mcpTunnelHelperLife
	switch args[0] {
	case "http":
		delay, _ := strconv.Atoi(args[2])
		if ms, _ := strconv.Atoi(args[3]); ms > 0 {
			life = time.Duration(ms) * time.Millisecond
		}
		time.Sleep(time.Duration(delay) * time.Millisecond)
		l, err := net.Listen("tcp", addr)
		if err != nil {
			_, _ = fmt.Fprintln(os.Stderr, "helper:", err)
			os.Exit(3)
		}
		_, _ = fmt.Println("helper listening on " + args[1])
		go func() {
			_ = http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte("helper port " + args[1]))
			}))
		}()
	case "forward":
		if err := os.WriteFile(args[3], []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
			os.Exit(3)
		}
		l, err := net.Listen("tcp", addr)
		if err != nil {
			_, _ = fmt.Fprintln(os.Stderr, "helper:", err)
			os.Exit(3)
		}
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				go mcpTunnelHelperCopy(c, args[2])
			}
		}()
	case "once":
		l, err := net.Listen("tcp", addr)
		if err != nil {
			_, _ = fmt.Fprintln(os.Stderr, "helper:", err)
			os.Exit(3)
		}
		answered := make(chan struct{})
		var once sync.Once
		go func() {
			_ = http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte("helper port " + args[1]))
				once.Do(func() { close(answered) })
			}))
		}()
		select {
		case <-answered:
			// Time for the answer to leave before the end.
			time.Sleep(100 * time.Millisecond)
		case <-time.After(life):
		}
		os.Exit(0)
	default:
		os.Exit(2)
	}
	time.Sleep(life)
	os.Exit(0)
}

// mcpTunnelHelperCopy copies one connection to target and back.
func mcpTunnelHelperCopy(c net.Conn, target string) {
	defer func() { _ = c.Close() }()
	up, err := net.Dial("tcp", target)
	if err != nil {
		return
	}
	defer func() { _ = up.Close() }()
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(up, c); done <- struct{}{} }()
	go func() { _, _ = io.Copy(c, up); done <- struct{}{} }()
	<-done
}

// mcpTunnelHelper is the shell text that starts the helper process with
// args.
func mcpTunnelHelper(args ...string) string {
	return mcpTunnelHelperEnv + "=1 exec '" + os.Args[0] + "' -test.run='^TestMcpTunnelHelperProcess$' -- " + strings.Join(args, " ")
}

// mcpTunnelPort is the port of a daemon address.
func mcpTunnelPort(t *testing.T, baseURL string) string {
	t.Helper()
	u, err := url.Parse(baseURL)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Port() == "" {
		t.Fatalf("daemon address = %q, want http://127.0.0.1:PORT", baseURL)
	}
	return u.Port()
}

// mcpTunnelStart starts a tunnel with the command and the timeout and stops
// it at the end of the test.
func mcpTunnelStart(t *testing.T, command string, timeout time.Duration, stderr io.Writer) (string, func(), error) {
	t.Helper()
	cfg := mcpTunnelConfig{command: command, timeout: timeout, checkPath: mcpTunnelDefaultCheck}
	baseURL, stop, err := startMcpTunnel(context.Background(), cfg, stderr)
	if stop != nil {
		t.Cleanup(stop)
	}
	return baseURL, stop, err
}

// mcpTunnelGet returns the body of a GET of baseURL.
func mcpTunnelGet(t *testing.T, baseURL string) string {
	t.Helper()
	resp, err := http.Get(baseURL + "/")
	if err != nil {
		t.Fatalf("GET %s: %v", baseURL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	return string(body)
}

// mcpTunnelEventually waits up to d until cond holds.
func mcpTunnelEventually(d time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(d)
	for {
		if cond() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestMcpTunnelReplacesPlaceholder(t *testing.T) {
	errOut := &mcpTestBuffer{}
	baseURL, stop, err := mcpTunnelStart(t, "echo port={port} again={port}; "+mcpTunnelHelper("http", "{port}", "0", "0"), 20*time.Second, errOut)
	if err != nil {
		t.Fatalf("startMcpTunnel: %v (stderr %q)", err, errOut.String())
	}
	port := mcpTunnelPort(t, baseURL)
	// The helper answers on the port it got in its arguments: the daemon
	// address has the port of the tunnel command.
	if body := mcpTunnelGet(t, baseURL); body != "helper port "+port {
		t.Errorf("body = %q, want the helper on port %s", body, port)
	}
	stop()
	if want := "tunnel: port=" + port + " again=" + port + "\n"; !strings.Contains(errOut.String(), want) {
		t.Errorf("stderr = %q, want %q: each {port} replaced", errOut.String(), want)
	}
	if strings.Contains(errOut.String(), "{port}") {
		t.Errorf("stderr = %q holds the placeholder", errOut.String())
	}
}

func TestMcpTunnelAnswersAfterOneSecond(t *testing.T) {
	errOut := &mcpTestBuffer{}
	start := time.Now()
	baseURL, _, err := mcpTunnelStart(t, mcpTunnelHelper("http", "{port}", "1000", "0"), 20*time.Second, errOut)
	if err != nil {
		t.Fatalf("startMcpTunnel: %v (stderr %q)", err, errOut.String())
	}
	if took := time.Since(start); took < time.Second {
		t.Errorf("the tunnel was ready after %s, before the helper listened", took)
	}
	if body := mcpTunnelGet(t, baseURL); !strings.HasPrefix(body, "helper port ") {
		t.Errorf("body = %q, want the helper", body)
	}
}

func TestMcpTunnelTimeout(t *testing.T) {
	errOut := &mcpTestBuffer{}
	start := time.Now()
	_, stop, err := mcpTunnelStart(t, "sleep 30 # {port}", time.Second, errOut)
	if err == nil || err.Error() != "no answer from the daemon through the tunnel after 1s" {
		t.Fatalf("err = %v, want the timeout error", err)
	}
	if stop != nil {
		t.Error("a stop function came back with the error")
	}
	if took := time.Since(start); took > 6*time.Second {
		t.Errorf("the timeout error came after %s, want it soon after 1s", took)
	}
}

func TestMcpTunnelEarlyEnd(t *testing.T) {
	errOut := &mcpTestBuffer{}
	start := time.Now()
	_, _, err := mcpTunnelStart(t, "echo cannot reach {port} >&2; exit 3", 20*time.Second, errOut)
	if err == nil || err.Error() != "the tunnel command ended with exit status 3 before the daemon answered" {
		t.Fatalf("err = %v, want the early-end error", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("the early-end error came after %s, want it at once", took)
	}
	if !strings.Contains(errOut.String(), "tunnel: cannot reach ") {
		t.Errorf("stderr = %q, want the output of the tunnel", errOut.String())
	}
	if strings.Contains(errOut.String(), "the tunnel command ended\n") {
		t.Errorf("stderr = %q: an end before the answer is the error, not the line of a running server", errOut.String())
	}
}

// TestMcpTunnelStopEndsChild pins that the stop reaches the process group:
// the shell starts the helper as a child of its own, and a stop of the shell
// alone would leave the helper on the port.
func TestMcpTunnelStopEndsChild(t *testing.T) {
	errOut := &mcpTestBuffer{}
	baseURL, stop, err := mcpTunnelStart(t, mcpTunnelHelper("http", "{port}", "0", "0")+" & wait", 20*time.Second, errOut)
	if err != nil {
		t.Fatalf("startMcpTunnel: %v (stderr %q)", err, errOut.String())
	}
	port := mcpTunnelPort(t, baseURL)
	stop()
	var lastErr error
	free := mcpTunnelEventually(time.Second, func() bool {
		l, err := net.Listen("tcp", "127.0.0.1:"+port)
		if err != nil {
			lastErr = err
			return false
		}
		_ = l.Close()
		return true
	})
	if !free {
		t.Fatalf("port %s is still in use after the stop (%v): the child of the tunnel command survived", port, lastErr)
	}
}

// mcpTunnelCountSignals replaces the signal function of the stop with a
// double that counts each call and sends the signal.
func mcpTunnelCountSignals(t *testing.T) *atomic.Int32 {
	t.Helper()
	calls := &atomic.Int32{}
	prev := mcpTunnelSendSignal
	mcpTunnelSendSignal = func(cmd *exec.Cmd, kill bool) error {
		calls.Add(1)
		return prev(cmd, kill)
	}
	t.Cleanup(func() { mcpTunnelSendSignal = prev })
	return calls
}

// TestMcpTunnelStopSendsNoSignalAfterTheEnd pins GH-7028: once the tunnel
// process ended and its output pipe closed, no member of its group is left
// and the system can give the group id to another process group, so the stop
// sends no signal.
func TestMcpTunnelStopSendsNoSignalAfterTheEnd(t *testing.T) {
	calls := mcpTunnelCountSignals(t)
	errOut := &mcpTestBuffer{}
	_, stop, err := mcpTunnelStart(t, mcpTunnelHelper("once", "{port}"), 20*time.Second, errOut)
	if err != nil {
		t.Fatalf("startMcpTunnel: %v (stderr %q)", err, errOut.String())
	}
	// The watch writes this line once the process ended, after the output
	// pipe closed.
	if !mcpTunnelEventually(15*time.Second, func() bool {
		return strings.Contains(errOut.String(), "tunnel: the tunnel command ended\n")
	}) {
		t.Fatalf("stderr = %q, want the line of the ended tunnel", errOut.String())
	}
	done := make(chan struct{})
	go func() {
		stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the stop of an ended tunnel did not return")
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("the stop sent %d signals to the group of an ended tunnel, want none", n)
	}
}

// TestMcpTunnelStopSignalsRunningTunnel is the other side of the guard: a
// tunnel that still runs gets the terminate signal of the stop.
func TestMcpTunnelStopSignalsRunningTunnel(t *testing.T) {
	calls := mcpTunnelCountSignals(t)
	errOut := &mcpTestBuffer{}
	_, stop, err := mcpTunnelStart(t, mcpTunnelHelper("http", "{port}", "0", "0"), 20*time.Second, errOut)
	if err != nil {
		t.Fatalf("startMcpTunnel: %v (stderr %q)", err, errOut.String())
	}
	stop()
	if n := calls.Load(); n < 1 {
		t.Errorf("the stop of a running tunnel sent %d signals, want at least one", n)
	}
}

func TestMcpTunnelStopTwice(t *testing.T) {
	errOut := &mcpTestBuffer{}
	_, stop, err := mcpTunnelStart(t, mcpTunnelHelper("http", "{port}", "0", "0"), 20*time.Second, errOut)
	if err != nil {
		t.Fatalf("startMcpTunnel: %v (stderr %q)", err, errOut.String())
	}
	done := make(chan struct{})
	go func() {
		stop()
		stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("two calls of the stop function did not return")
	}
	if strings.Contains(errOut.String(), "the tunnel command ended") {
		t.Errorf("stderr = %q: a stop is no end of the tunnel on its own", errOut.String())
	}
}

// TestMcpTunnelOutputGoesToStderr pins that a line the tunnel writes to its
// stdout arrives on stderr with the prefix and never on the process stdout,
// which carries only protocol messages.
func TestMcpTunnelOutputGoesToStderr(t *testing.T) {
	errOut := &mcpTestBuffer{}
	restore := mcpCaptureStdout(t)
	_, stop, err := mcpTunnelStart(t, "echo hello-from-the-tunnel; "+mcpTunnelHelper("http", "{port}", "0", "0"), 20*time.Second, errOut)
	if err != nil {
		restore()
		t.Fatalf("startMcpTunnel: %v (stderr %q)", err, errOut.String())
	}
	stop()
	stdout := restore()
	if stdout != "" {
		t.Errorf("the process stdout got %q, want nothing", stdout)
	}
	for _, want := range []string{"tunnel: hello-from-the-tunnel\n", "tunnel: helper listening on "} {
		if !strings.Contains(errOut.String(), want) {
			t.Errorf("stderr = %q, want %q", errOut.String(), want)
		}
	}
}

// mcpTunnelSession runs pilot mcp through the root command with args and a
// real MCP client on its stdin and stdout.
type mcpTunnelSession struct {
	cs      *mcp.ClientSession
	errOut  *mcpTestBuffer
	done    chan error
	restore func() string
	ctx     context.Context
}

func mcpTunnelServe(t *testing.T, args ...string) *mcpTunnelSession {
	t.Helper()
	t.Setenv(mcpExecutorEnv, "")
	if err := os.Unsetenv(mcpExecutorEnv); err != nil {
		t.Fatal(err)
	}
	t.Setenv(mcpURLEnv, "")
	t.Setenv(mcpTunnelCommandEnv, "")

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	s := &mcpTunnelSession{errOut: &mcpTestBuffer{}, done: make(chan error, 1)}
	s.restore = mcpCaptureStdout(t)
	root := mcpRoot(t, inR, outW, s.errOut, append([]string{"mcp"}, args...)...)
	go func() {
		err := root.Execute()
		_ = outW.Close()
		s.done <- err
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	s.ctx = ctx
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0"}, nil).
		Connect(ctx, &mcp.IOTransport{Reader: outR, Writer: inW}, nil)
	if err != nil {
		t.Fatalf("client connect: %v (stderr %q)", err, s.errOut.String())
	}
	s.cs = cs
	return s
}

// closeAndWait closes the client and waits for the end of pilot mcp.
func (s *mcpTunnelSession) closeAndWait(t *testing.T) {
	t.Helper()
	_ = s.cs.Close()
	select {
	case err := <-s.done:
		if err != nil {
			t.Errorf("pilot mcp ended with %v, want nil once the client closes the stream", err)
		}
	case <-s.ctx.Done():
		t.Fatal("pilot mcp did not end after the client closed the stream")
	}
	if stdout := s.restore(); stdout != "" {
		t.Errorf("the process stdout got %q, want nothing: only protocol messages go to the stream", stdout)
	}
}

// TestMcpTunnelCmdServesToolsThroughTunnel runs pilot mcp with a tunnel
// command that forwards the chosen port to a fake daemon: the tool reads the
// daemon through the tunnel, and the tunnel is gone once the client closes
// the stream.
func TestMcpTunnelCmdServesToolsThroughTunnel(t *testing.T) {
	t.Setenv(mcpTokenEnv, mcpTestToken)
	var mu sync.Mutex
	var auths []string
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()
		if r.URL.Path != "/api/v1/status" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"running":true,"via":"tunnel"}`))
	}))
	t.Cleanup(daemon.Close)
	pidFile := filepath.Join(t.TempDir(), "forward.pid")
	// A config with a token that must not go through the tunnel.
	cfgPath := mcpConfigFile(t, "auth:\n  type: api-token\n  token: config-token\n")

	s := mcpTunnelServe(t, "--tunnel-command", mcpTunnelHelper("forward", "{port}", daemon.Listener.Addr().String(), "'"+pidFile+"'"),
		"--tunnel-timeout", "20s", "--config", cfgPath)
	res, err := s.cs.CallTool(s.ctx, &mcp.CallToolParams{Name: "pilot_status"})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError || len(res.Content) != 1 || res.Content[0].(*mcp.TextContent).Text != `{"running":true,"via":"tunnel"}` {
		t.Errorf("result = %+v, want the body of the fake daemon", res.Content)
	}
	mu.Lock()
	gotAuths := append([]string(nil), auths...)
	mu.Unlock()
	if len(gotAuths) < 2 || gotAuths[0] != "" || gotAuths[len(gotAuths)-1] != "Bearer "+mcpTestToken {
		t.Errorf("Authorization headers = %q, want none on the check and the token of %s on the tool call", gotAuths, mcpTokenEnv)
	}

	pidText, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("read the pid of the forward helper: %v", err)
	}
	pid, _ := strconv.Atoi(string(pidText))
	if !procgroup.Alive(pid) {
		t.Fatalf("the forward helper %d is not alive while the server runs", pid)
	}

	s.closeAndWait(t)
	if !mcpTunnelEventually(5*time.Second, func() bool { return !procgroup.Alive(pid) }) {
		t.Errorf("the forward helper %d still runs after pilot mcp ended", pid)
	}
	errText := s.errOut.String()
	if !strings.Contains(errText, "pilot mcp: serving read tools for the daemon at http://127.0.0.1:") {
		t.Errorf("stderr = %q, want the start line with the local address", errText)
	}
	if strings.Contains(errText, mcpTestToken) || strings.Contains(errText, "config-token") {
		t.Errorf("stderr holds a token: %q", errText)
	}
}

// TestMcpTunnelCmdTunnelEndsWhileServing pins that a tunnel that ends while
// the server runs gives one line on stderr; the server keeps its stream open
// and a later tool call gives the tool error of an unreachable daemon.
func TestMcpTunnelCmdTunnelEndsWhileServing(t *testing.T) {
	s := mcpTunnelServe(t, "--tunnel-command", mcpTunnelHelper("http", "{port}", "0", "1500"),
		"--tunnel-timeout", "20s", "--config", filepath.Join(t.TempDir(), "absent.yaml"))
	if !mcpTunnelEventually(15*time.Second, func() bool {
		return strings.Contains(s.errOut.String(), "tunnel: the tunnel command ended\n")
	}) {
		t.Fatalf("stderr = %q, want the line of the ended tunnel", s.errOut.String())
	}
	res, err := s.cs.CallTool(s.ctx, &mcp.CallToolParams{Name: "pilot_status"})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !res.IsError || len(res.Content) != 1 || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "daemon not reachable at http://127.0.0.1:") {
		t.Errorf("result = %+v, want the tool error of an unreachable daemon", res.Content)
	}
	s.closeAndWait(t)
	if n := strings.Count(s.errOut.String(), "the tunnel command ended"); n != 1 {
		t.Errorf("stderr holds the line of the ended tunnel %d times, want 1: %q", n, s.errOut.String())
	}
}
