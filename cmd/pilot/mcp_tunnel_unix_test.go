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

	"github.com/qf-studio/pilot/internal/mcpserver"
	"github.com/qf-studio/pilot/internal/procgroup"
)

// mcpTunnelHelperEnv marks a run of the test binary as the helper process of
// the tunnel tests.
const mcpTunnelHelperEnv = "PILOT_MCP_TUNNEL_TEST_HELPER"

// mcpTunnelHelperLife ends a helper process that nothing stopped, so a
// failed test leaves no process behind for long.
const mcpTunnelHelperLife = 60 * time.Second

// mcpTunnelHoldPath is the route of the serve helper that holds its request
// until the request ends.
const mcpTunnelHoldPath = "/hold"

// TestMcpTunnelHelperProcess is no test: it is the helper process that the
// tunnel commands of the tests start. Its arguments come after "--":
//
//	http PORT DELAY_MS LIFE_MS        after DELAY_MS, answer 404 "helper port PORT" on
//	                                  127.0.0.1:PORT; end after LIFE_MS (0: mcpTunnelHelperLife)
//	forward PORT TARGET PIDFILE       write the pid to PIDFILE and copy each TCP
//	                                  connection on 127.0.0.1:PORT to TARGET
//	once PORT                         answer 404 "helper port PORT" on 127.0.0.1:PORT
//	                                  one time, then end
//	serve PORT STOPFILE               answer 200 {"via":"tunnel","port":"PORT"} on
//	                                  127.0.0.1:PORT (the route /hold answers only when its
//	                                  request ends); remove STOPFILE and end once it exists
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
	case "serve":
		l, err := net.Listen("tcp", addr)
		if err != nil {
			_, _ = fmt.Fprintln(os.Stderr, "helper:", err)
			os.Exit(3)
		}
		go func() {
			_ = http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == mcpTunnelHoldPath {
					select {
					case <-r.Context().Done():
					case <-time.After(life):
					}
				}
				_, _ = w.Write([]byte(`{"via":"tunnel","port":"` + args[1] + `"}`))
			}))
		}()
		deadline := time.Now().Add(life)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(args[2]); err == nil {
				_ = os.Remove(args[2])
				os.Exit(0)
			}
			time.Sleep(50 * time.Millisecond)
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
	tunnel, err := mcpTunnelOpen(t, command, timeout, stderr)
	if err != nil {
		return "", nil, err
	}
	return tunnel.baseURL, tunnel.stop, nil
}

// mcpTunnelOpen starts a tunnel with the command and the timeout and stops
// it at the end of the test.
func mcpTunnelOpen(t *testing.T, command string, timeout time.Duration, stderr io.Writer) (*mcpTunnel, error) {
	t.Helper()
	cfg := mcpTunnelConfig{command: command, timeout: timeout, checkPath: mcpTunnelDefaultCheck}
	tunnel, err := startMcpTunnel(context.Background(), cfg, stderr)
	if tunnel != nil {
		t.Cleanup(tunnel.stop)
	}
	return tunnel, err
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

// TestMcpTunnelEnvHasNoToken: the tunnel process starts with an
// environment that has neither token of pilot mcp, and keeps each other
// value (GH-7082).
//
// mutation pin: pass the full environment to the tunnel command -> the
// test fails on both token values.
func TestMcpTunnelEnvHasNoToken(t *testing.T) {
	const keep = "AWS_PROFILE_PILOT_TEST_GH7082"
	t.Setenv(mcpControlTokenEnv, "test-control-token-gh7082")
	t.Setenv(mcpTokenEnv, "test-read-token-gh7082")
	t.Setenv(keep, "test-profile")
	errOut := &mcpTestBuffer{}
	_, stop, err := mcpTunnelStart(t, "env | sed 's/^/env-line /'; "+mcpTunnelHelper("http", "{port}", "0", "0"), 20*time.Second, errOut)
	if err != nil {
		t.Fatalf("startMcpTunnel: %v (stderr %q)", err, errOut.String())
	}
	stop()
	out := errOut.String()
	if !strings.Contains(out, "tunnel: env-line "+keep+"=test-profile\n") {
		t.Fatalf("stderr = %q, want the line of %s: the tunnel printed no environment", out, keep)
	}
	for _, name := range []string{mcpControlTokenEnv, mcpTokenEnv} {
		if strings.Contains(out, "env-line "+name+"=") {
			t.Errorf("the tunnel environment has %s", name)
		}
	}
	for _, v := range []string{"test-control-token-gh7082", "test-read-token-gh7082"} {
		if strings.Contains(out, v) {
			t.Errorf("the tunnel output holds the token value %q", v)
		}
	}
}

func TestMcpTunnelEnvFilter(t *testing.T) {
	in := []string{"PATH=/bin", mcpTokenEnv + "=a", mcpControlTokenEnv + "=b", mcpTokenEnv + "_OTHER=c", "AWS_REGION=eu-west-1", "EMPTY="}
	got := strings.Join(mcpTunnelEnv(in), " ")
	if want := "PATH=/bin " + mcpTokenEnv + "_OTHER=c AWS_REGION=eu-west-1 EMPTY="; got != want {
		t.Errorf("mcpTunnelEnv = %q, want %q", got, want)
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

// mcpTunnelScript is a tunnel command for the tests of the start again
// (GH-7045): each run appends a line to the count file; a run from laterFrom
// on does what later says ("fail": end with exit status 3 and the line
// "broken tunnel"; "hang": run with no listener; "slow": wait 2 s, then
// serve); every other run serves the fake route on {port} until the stop
// file exists.
type mcpTunnelScript struct {
	command   string
	stopFile  string
	countFile string
}

func newMcpTunnelScript(t *testing.T, laterFrom int, later string) mcpTunnelScript {
	t.Helper()
	dir := t.TempDir()
	sc := mcpTunnelScript{stopFile: filepath.Join(dir, "stop"), countFile: filepath.Join(dir, "runs")}
	cmd := "echo run >> '" + sc.countFile + "'; "
	cond := `if [ "$(wc -l < '` + sc.countFile + `')" -ge ` + strconv.Itoa(laterFrom) + ` ]; then `
	switch later {
	case "fail":
		cmd += cond + "echo broken tunnel >&2; exit 3; fi; "
	case "hang":
		cmd += cond + "exec sleep 30; fi; "
	case "slow":
		cmd += cond + "sleep 2; fi; "
	}
	sc.command = cmd + mcpTunnelHelper("serve", "{port}", "'"+sc.stopFile+"'")
	return sc
}

// runs is the number of the runs of the tunnel command.
func (sc mcpTunnelScript) runs(t *testing.T) int {
	t.Helper()
	data, err := os.ReadFile(sc.countFile)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "\n")
}

// end tells the running tunnel to end and waits for the line of the ended
// tunnel.
func (sc mcpTunnelScript) end(t *testing.T, errOut *mcpTestBuffer) {
	t.Helper()
	const ended = "tunnel: the tunnel command ended\n"
	before := strings.Count(errOut.String(), ended)
	if err := os.WriteFile(sc.stopFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !mcpTunnelEventually(15*time.Second, func() bool { return strings.Count(errOut.String(), ended) > before }) {
		t.Fatalf("stderr = %q, want the line of the ended tunnel", errOut.String())
	}
}

// mcpTunnelClient serves the MCP server over the tunnel with its transport
// to a client session over the in-memory transport.
func mcpTunnelClient(t *testing.T, tunnel *mcpTunnel) func(t *testing.T) (string, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	server := mcpserver.New(mcpserver.Options{BaseURL: tunnel.baseURL, Version: "test", Transport: tunnel.transport()})
	clientT, serverT := mcp.NewInMemoryTransports()
	if _, err := server.Connect(ctx, serverT, nil); err != nil {
		t.Fatalf("server connect: %v", err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0"}, nil).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return func(t *testing.T) (string, bool) {
		t.Helper()
		return mcpTunnelToolCall(t, ctx, cs)
	}
}

// mcpTunnelToolCall calls pilot_status and returns its text and whether it
// is a tool error.
func mcpTunnelToolCall(t *testing.T, ctx context.Context, cs *mcp.ClientSession) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "pilot_status"})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if len(res.Content) != 1 {
		t.Fatalf("result = %+v, want one text", res.Content)
	}
	return res.Content[0].(*mcp.TextContent).Text, res.IsError
}

// mcpTunnelFakeBody is the body of the fake route of the serve helper.
func mcpTunnelFakeBody(port string) string {
	return `{"via":"tunnel","port":"` + port + `"}`
}

// TestMcpTunnelStartsAgain pins GH-7045: when the tunnel ended after it was
// ready, the next tool call starts it again on the same local port and gets
// the body of the daemon.
func TestMcpTunnelStartsAgain(t *testing.T) {
	tests := []struct {
		name string
		via  string
	}{
		{name: "an MCP client session over the in-memory transport", via: "memory"},
		{name: "the pilot mcp command with a real client", via: "command"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sc := newMcpTunnelScript(t, 0, "")
			var call func(t *testing.T) (string, bool)
			var errOut *mcpTestBuffer
			var closeAll func(t *testing.T)
			switch tt.via {
			case "memory":
				errOut = &mcpTestBuffer{}
				tunnel, err := mcpTunnelOpen(t, sc.command, 20*time.Second, errOut)
				if err != nil {
					t.Fatalf("startMcpTunnel: %v (stderr %q)", err, errOut.String())
				}
				call = mcpTunnelClient(t, tunnel)
				closeAll = func(*testing.T) { tunnel.stop() }
			case "command":
				s := mcpTunnelServe(t, "--tunnel-command", sc.command, "--tunnel-timeout", "20s",
					"--config", filepath.Join(t.TempDir(), "absent.yaml"))
				errOut = s.errOut
				call = func(t *testing.T) (string, bool) { return mcpTunnelToolCall(t, s.ctx, s.cs) }
				closeAll = s.closeAndWait
			}

			first, isErr := call(t)
			if isErr || !strings.HasPrefix(first, `{"via":"tunnel","port":"`) {
				t.Fatalf("first call = %q (error %v), want the body of the fake route", first, isErr)
			}
			sc.end(t, errOut)

			again, isErr := call(t)
			if isErr || again != first {
				t.Errorf("call after the end = %q (error %v), want %q: the same body on the same local port", again, isErr, first)
			}
			if n := sc.runs(t); n != 2 {
				t.Errorf("the tunnel command ran %d times, want 2", n)
			}
			closeAll(t)
			text := errOut.String()
			for _, want := range []string{"tunnel: the tunnel command ended\n", "tunnel: starting the tunnel again\n", "tunnel: the tunnel is ready again\n"} {
				if !strings.Contains(text, want) {
					t.Errorf("stderr = %q, want %q", text, want)
				}
			}
			if i, j := strings.Index(text, "starting the tunnel again"), strings.Index(text, "the tunnel is ready again"); i < 0 || j < i {
				t.Errorf("stderr = %q, want the start line before the ready line", text)
			}
		})
	}
}

// TestMcpTunnelCallsAtTheSameTimeStartOnce pins the lock of the start
// again: calls at the same time after the end of the tunnel cause one start,
// and each call gets the body of the daemon.
func TestMcpTunnelCallsAtTheSameTimeStartOnce(t *testing.T) {
	tests := []struct {
		name  string
		calls int
	}{
		{name: "two calls", calls: 2},
		{name: "six calls", calls: 6},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sc := newMcpTunnelScript(t, 0, "")
			errOut := &mcpTestBuffer{}
			tunnel, err := mcpTunnelOpen(t, sc.command, 20*time.Second, errOut)
			if err != nil {
				t.Fatalf("startMcpTunnel: %v (stderr %q)", err, errOut.String())
			}
			port := mcpTunnelPort(t, tunnel.baseURL)
			sc.end(t, errOut)

			client := &http.Client{Transport: tunnel.transport(), Timeout: 40 * time.Second}
			start := make(chan struct{})
			bodies := make([]string, tt.calls)
			errs := make([]error, tt.calls)
			var wg sync.WaitGroup
			for i := range tt.calls {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					resp, err := client.Get(tunnel.baseURL + mcpTunnelDefaultCheck)
					if err != nil {
						errs[i] = err
						return
					}
					defer func() { _ = resp.Body.Close() }()
					body, err := io.ReadAll(resp.Body)
					bodies[i], errs[i] = string(body), err
				}()
			}
			close(start)
			wg.Wait()

			for i := range tt.calls {
				if errs[i] != nil || bodies[i] != mcpTunnelFakeBody(port) {
					t.Errorf("call %d = %q, %v; want %q", i, bodies[i], errs[i], mcpTunnelFakeBody(port))
				}
			}
			if n := sc.runs(t); n != 2 {
				t.Errorf("the tunnel command ran %d times, want 2: one start again for %d calls at the same time", n, tt.calls)
			}
			if n := strings.Count(errOut.String(), "starting the tunnel again"); n != 1 {
				t.Errorf("stderr holds the start line %d times, want 1: %q", n, errOut.String())
			}
		})
	}
}

// TestMcpTunnelStartAgainOutlastsCallTimeout pins the fresh deadline of a
// call that waited for a start again: the timer of the client ends while the
// tunnel starts, and the call still gets the body of the daemon. A client
// timeout of 1 s stands for the 15 s of the caller against a start of 2 s.
func TestMcpTunnelStartAgainOutlastsCallTimeout(t *testing.T) {
	tests := []struct {
		name          string
		clientTimeout time.Duration
	}{
		{name: "a start again longer than the client timeout", clientTimeout: time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sc := newMcpTunnelScript(t, 2, "slow")
			errOut := &mcpTestBuffer{}
			tunnel, err := mcpTunnelOpen(t, sc.command, 20*time.Second, errOut)
			if err != nil {
				t.Fatalf("startMcpTunnel: %v (stderr %q)", err, errOut.String())
			}
			port := mcpTunnelPort(t, tunnel.baseURL)
			sc.end(t, errOut)

			client := &http.Client{Transport: tunnel.transport(), Timeout: tt.clientTimeout}
			began := time.Now()
			resp, err := client.Get(tunnel.baseURL + mcpTunnelDefaultCheck)
			if err != nil {
				t.Fatalf("call after the end: %v (after %s), want the body of the daemon", err, time.Since(began))
			}
			defer func() { _ = resp.Body.Close() }()
			body, err := io.ReadAll(resp.Body)
			if err != nil || string(body) != mcpTunnelFakeBody(port) {
				t.Errorf("body = %q, %v; want %q", body, err, mcpTunnelFakeBody(port))
			}
			if took := time.Since(began); took < tt.clientTimeout {
				t.Errorf("the call took %s, want a start again longer than the client timeout %s", took, tt.clientTimeout)
			}
			if n := sc.runs(t); n != 2 {
				t.Errorf("the tunnel command ran %d times, want 2", n)
			}
		})
	}
}

// TestMcpTunnelStartAgainCancelAfterCallTimeout pins GH-7047: a call that
// waited for a start again longer than the timer of the client still ends on
// a cancel of the tool call that comes after that timer fired, during the
// start or while the daemon holds the request, and not only at the end of
// the fresh deadline (mcpTunnelCallTimeout). The request carries the context
// of the tool call the way the caller of internal/mcpserver marks it. A
// client timeout of 1 s stands for the 15 s of the caller against a start of
// 2 s.
func TestMcpTunnelStartAgainCancelAfterCallTimeout(t *testing.T) {
	const clientTimeout = time.Second
	tests := []struct {
		name        string
		path        string
		cancelAfter time.Duration
	}{
		{name: "a cancel during the start again", path: mcpTunnelDefaultCheck, cancelAfter: 1500 * time.Millisecond},
		{name: "a cancel while the daemon holds the request", path: mcpTunnelHoldPath, cancelAfter: 3500 * time.Millisecond},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sc := newMcpTunnelScript(t, 2, "slow")
			errOut := &mcpTestBuffer{}
			tunnel, err := mcpTunnelOpen(t, sc.command, 20*time.Second, errOut)
			if err != nil {
				t.Fatalf("startMcpTunnel: %v (stderr %q)", err, errOut.String())
			}
			sc.end(t, errOut)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req, err := http.NewRequestWithContext(mcpserver.WithCallContext(ctx), http.MethodGet, tunnel.baseURL+tt.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			client := &http.Client{Transport: tunnel.transport(), Timeout: clientTimeout}
			began := time.Now()
			cancelTimer := time.AfterFunc(tt.cancelAfter, cancel)
			defer cancelTimer.Stop()
			resp, err := client.Do(req)
			if err == nil {
				// The body read ends with the cancel too.
				_, err = io.ReadAll(resp.Body)
				_ = resp.Body.Close()
			}
			took := time.Since(began)
			// The client turns the error into the text of its timeout once its
			// timer fired, so the cause is matched by its text.
			if err == nil || !strings.Contains(err.Error(), context.Canceled.Error()) {
				t.Errorf("call = %v, want %q from the cancel of the tool call", err, context.Canceled)
			}
			if took < tt.cancelAfter {
				t.Errorf("the call ended after %s, before the cancel at %s", took, tt.cancelAfter)
			}
			if limit := tt.cancelAfter + 3*time.Second; took > limit {
				t.Errorf("the call ended after %s, want an end soon after the cancel at %s (not at the fresh deadline of %s)", took, tt.cancelAfter, mcpTunnelCallTimeout)
			}
			if n := sc.runs(t); n != 2 {
				t.Errorf("the tunnel command ran %d times, want 2", n)
			}
		})
	}
}

// TestMcpTunnelFailedStartWaits pins the limits of a failed start again: the
// call gives the tool error of an unreachable daemon, a call inside the wait
// time starts no process, and a call after it tries one more start.
func TestMcpTunnelFailedStartWaits(t *testing.T) {
	const wait = 2 * time.Second
	prev := mcpTunnelRetryWait
	mcpTunnelRetryWait = wait
	t.Cleanup(func() { mcpTunnelRetryWait = prev })

	sc := newMcpTunnelScript(t, 2, "fail")
	errOut := &mcpTestBuffer{}
	tunnel, err := mcpTunnelOpen(t, sc.command, 20*time.Second, errOut)
	if err != nil {
		t.Fatalf("startMcpTunnel: %v (stderr %q)", err, errOut.String())
	}
	call := mcpTunnelClient(t, tunnel)
	sc.end(t, errOut)

	steps := []struct {
		name     string
		pause    time.Duration
		wantRuns int
		wantFast bool
	}{
		{name: "the first call after the end tries one start", wantRuns: 2},
		{name: "a call inside the wait time starts no process", wantRuns: 2, wantFast: true},
		{name: "a call after the wait time tries one more start", pause: wait + 500*time.Millisecond, wantRuns: 3},
	}
	for _, st := range steps {
		time.Sleep(st.pause)
		began := time.Now()
		text, isErr := call(t)
		took := time.Since(began)
		if !isErr || !strings.Contains(text, "daemon not reachable at "+tunnel.baseURL) {
			t.Errorf("%s: result = %q (error %v), want the tool error of an unreachable daemon", st.name, text, isErr)
		}
		if n := sc.runs(t); n != st.wantRuns {
			t.Errorf("%s: the tunnel command ran %d times, want %d", st.name, n, st.wantRuns)
		}
		if st.wantFast && took > time.Second {
			t.Errorf("%s: the call took %s, want an error at once", st.name, took)
		}
	}
	text := errOut.String()
	if n := strings.Count(text, "tunnel: the tunnel did not start again: "); n != 2 {
		t.Errorf("stderr holds the line of a failed start %d times, want 2: %q", n, text)
	}
	if !strings.Contains(text, "its last output: broken tunnel") {
		t.Errorf("stderr = %q, want the last output of the tunnel on the line of the failed start", text)
	}
}

// TestMcpTunnelNoCommandNoTransport pins that an address with no tunnel
// command gets no round tripper of the tunnel and starts no process.
func TestMcpTunnelNoCommandNoTransport(t *testing.T) {
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"running":true}`))
	}))
	t.Cleanup(daemon.Close)
	tests := []struct {
		name    string
		flagURL string
		env     map[string]string
		cfgPath string
	}{
		{name: "the flag --url", flagURL: daemon.URL, cfgPath: filepath.Join(t.TempDir(), "absent.yaml")},
		{name: "the environment value", env: map[string]string{mcpURLEnv: daemon.URL}, cfgPath: filepath.Join(t.TempDir(), "absent.yaml")},
		{name: "the gateway of the config", cfgPath: mcpConfigFile(t, "")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target, err := prepareMcp(tt.flagURL, mcpTunnelFlags(""), tt.cfgPath, mcpEnv(tt.env))
			if err != nil {
				t.Fatalf("prepareMcp: %v", err)
			}
			if target.transport != nil || target.tunnel.command != "" {
				t.Errorf("target = %+v, want no tunnel and no transport", target)
			}
		})
	}

	// A closed daemon gives the tool error and no start of a tunnel.
	s := mcpTunnelServe(t, "--url", daemon.URL, "--config", filepath.Join(t.TempDir(), "absent.yaml"))
	if text, isErr := mcpTunnelToolCall(t, s.ctx, s.cs); isErr || text != `{"running":true}` {
		t.Errorf("result = %q (error %v), want the body of the daemon", text, isErr)
	}
	daemon.Close()
	if text, isErr := mcpTunnelToolCall(t, s.ctx, s.cs); !isErr || !strings.Contains(text, "daemon not reachable at") {
		t.Errorf("result = %q (error %v), want the tool error of an unreachable daemon", text, isErr)
	}
	s.closeAndWait(t)
	if strings.Contains(s.errOut.String(), "tunnel: ") {
		t.Errorf("stderr = %q, want no line of a tunnel", s.errOut.String())
	}
}

// TestMcpTunnelNoStartAfterStop pins that no start again begins after the
// stop of the command, and that the stop ends a start that waits.
func TestMcpTunnelNoStartAfterStop(t *testing.T) {
	tests := []struct {
		name string
		// endFirst ends the tunnel before the stop.
		endFirst bool
		// stopWhileStarting stops while a start again waits for a tunnel that
		// never answers.
		stopWhileStarting bool
		wantRuns          int
	}{
		{name: "a late call after the stop of a running tunnel", wantRuns: 1},
		{name: "a late call after the stop of an ended tunnel", endFirst: true, wantRuns: 1},
		{name: "the stop while a start again waits", endFirst: true, stopWhileStarting: true, wantRuns: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sc := newMcpTunnelScript(t, 2, "hang")
			errOut := &mcpTestBuffer{}
			tunnel, err := mcpTunnelOpen(t, sc.command, 20*time.Second, errOut)
			if err != nil {
				t.Fatalf("startMcpTunnel: %v (stderr %q)", err, errOut.String())
			}
			client := &http.Client{Transport: tunnel.transport(), Timeout: 40 * time.Second}
			get := func() error {
				resp, err := client.Get(tunnel.baseURL + mcpTunnelDefaultCheck)
				if err == nil {
					_ = resp.Body.Close()
				}
				return err
			}
			if tt.endFirst {
				sc.end(t, errOut)
			}
			if tt.stopWhileStarting {
				done := make(chan error, 1)
				go func() { done <- get() }()
				if !mcpTunnelEventually(10*time.Second, func() bool {
					return strings.Contains(errOut.String(), "starting the tunnel again")
				}) {
					t.Fatalf("stderr = %q, want the start line", errOut.String())
				}
				began := time.Now()
				tunnel.stop()
				select {
				case err := <-done:
					if err == nil {
						t.Error("the waiting call got an answer, want an error")
					}
				case <-time.After(10 * time.Second):
					t.Fatal("the waiting call did not end after the stop")
				}
				if took := time.Since(began); took > 8*time.Second {
					t.Errorf("the waiting call ended %s after the stop, want soon", took)
				}
			} else {
				tunnel.stop()
			}

			if err := get(); err == nil {
				t.Error("a late call after the stop got an answer, want an error")
			}
			if n := sc.runs(t); n != tt.wantRuns {
				t.Errorf("the tunnel command ran %d times, want %d", n, tt.wantRuns)
			}
			text := errOut.String()
			if n := strings.Count(text, "starting the tunnel again"); n != tt.wantRuns-1 {
				t.Errorf("stderr holds the start line %d times, want %d: %q", n, tt.wantRuns-1, text)
			}
			if strings.Contains(text, "the tunnel did not start again") {
				t.Errorf("stderr = %q: a start ended by the stop is no failed start", text)
			}
		})
	}
}
