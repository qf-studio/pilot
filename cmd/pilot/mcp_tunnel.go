package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The tunnel of pilot mcp (GH-7016): with --tunnel-command the command opens
// its own port forward to a remote daemon on a free local port, waits until
// the daemon answers through it, and stops it when the command ends. Each MCP
// client starts its own pilot mcp, so each client has its own tunnel on its
// own port; two clients do not share or break a tunnel.
const (
	mcpTunnelCommandEnv = "PILOT_MCP_TUNNEL_COMMAND"
	// mcpTunnelPlaceholder stands for the chosen local port in the tunnel
	// command.
	mcpTunnelPlaceholder    = "{port}"
	mcpTunnelDefaultTimeout = 30 * time.Second
	mcpTunnelDefaultCheck   = "/api/v1/status"
	mcpTunnelLinePrefix     = "tunnel: "
	// mcpTunnelPollEvery is the pause between two calls of the check route.
	mcpTunnelPollEvery = 500 * time.Millisecond
	// mcpTunnelCheckTimeout bounds one call of the check route: a tunnel
	// that accepts the connection but never answers must not hold the wait.
	mcpTunnelCheckTimeout = 2 * time.Second
	// mcpTunnelKillAfter is the time between the terminate signal and the
	// kill of the stop.
	mcpTunnelKillAfter = 3 * time.Second
	// mcpTunnelOutputWait bounds the wait for the last output lines of the
	// tunnel: a process outside its group may hold the pipe open.
	mcpTunnelOutputWait = time.Second
)

var (
	errMcpURLAndTunnel        = errors.New("use --url or --tunnel-command, not both")
	errMcpTunnelNoPlaceholder = errors.New("the tunnel command needs the placeholder " + mcpTunnelPlaceholder)
)

// mcpTunnelConfig is the tunnel of pilot mcp; an empty command is no tunnel.
type mcpTunnelConfig struct {
	command   string
	timeout   time.Duration
	checkPath string
}

// resolveMcpTunnel picks the tunnel command (--tunnel-command, then
// PILOT_MCP_TUNNEL_COMMAND) and checks it against the address flags.
func resolveMcpTunnel(flagURL string, flags mcpTunnelConfig, lookupEnv func(string) (string, bool)) (mcpTunnelConfig, error) {
	getenv := func(key string) string {
		v, _ := lookupEnv(key)
		return strings.TrimSpace(v)
	}
	t := flags
	t.command = strings.TrimSpace(t.command)
	if t.command == "" {
		t.command = getenv(mcpTunnelCommandEnv)
	}
	if t.command == "" {
		return mcpTunnelConfig{}, nil
	}
	if strings.TrimSpace(flagURL) != "" || getenv(mcpURLEnv) != "" {
		return mcpTunnelConfig{}, errMcpURLAndTunnel
	}
	if !strings.Contains(t.command, mcpTunnelPlaceholder) {
		return mcpTunnelConfig{}, errMcpTunnelNoPlaceholder
	}
	if t.timeout <= 0 {
		return mcpTunnelConfig{}, errors.New("--tunnel-timeout must be above zero")
	}
	t.checkPath = strings.TrimSpace(t.checkPath)
	if !strings.HasPrefix(t.checkPath, "/") {
		return mcpTunnelConfig{}, fmt.Errorf("--tunnel-remote-check %q must be a route path that begins with /", t.checkPath)
	}
	return t, nil
}

// mcpTunnel is one running tunnel process.
type mcpTunnel struct {
	cmd *exec.Cmd
	// ready is set once the daemon answered through the tunnel.
	ready      atomic.Bool
	exited     chan struct{} // closed when the tunnel process ended
	outputDone chan struct{} // closed when the output pipe of the tunnel closed
	watchDone  chan struct{} // closed when the watch of the process ended
	stopping   chan struct{} // closed when the stop began
	stopOnce   sync.Once
}

// startMcpTunnel starts the tunnel command on a free local port, waits until
// the daemon answers through it, and returns the local daemon address and
// the stop function. stderr gets the output of the tunnel, each line with the
// prefix "tunnel: "; it must be safe for concurrent writes. The tunnel never
// writes to stdout: stdout carries only protocol messages.
func startMcpTunnel(ctx context.Context, cfg mcpTunnelConfig, stderr io.Writer) (string, func(), error) {
	port, err := mcpFreePort()
	if err != nil {
		return "", nil, err
	}
	baseURL := "http://127.0.0.1:" + strconv.Itoa(port)
	cmd := mcpTunnelProcess(strings.ReplaceAll(cfg.command, mcpTunnelPlaceholder, strconv.Itoa(port)))

	// Decision: the tunnel writes to a pipe of its own, not to an io.Writer:
	// os/exec would copy an io.Writer in a goroutine that Wait waits for, so
	// a child that keeps the pipe open would hold the end of the process.
	// Stdin stays nil: the tunnel reads /dev/null, never the protocol stream.
	r, w, err := os.Pipe()
	if err != nil {
		return "", nil, fmt.Errorf("start the tunnel command: %w", err)
	}
	cmd.Stdout = w
	cmd.Stderr = w
	if err := cmd.Start(); err != nil {
		_ = r.Close()
		_ = w.Close()
		return "", nil, fmt.Errorf("start the tunnel command: %w", err)
	}
	_ = w.Close()

	t := &mcpTunnel{
		cmd:        cmd,
		exited:     make(chan struct{}),
		outputDone: make(chan struct{}),
		watchDone:  make(chan struct{}),
		stopping:   make(chan struct{}),
	}
	go t.copyOutput(r, stderr)
	go func() {
		_ = cmd.Wait()
		close(t.exited)
	}()
	go t.watch(stderr)

	if err := t.waitReady(ctx, baseURL+cfg.checkPath, cfg.timeout); err != nil {
		t.stop()
		return "", nil, err
	}
	return baseURL, t.stop, nil
}

// mcpFreePort asks the system for a free local port.
func mcpFreePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, fmt.Errorf("find a free local port for the tunnel: %w", err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return port, nil
}

// waitReady calls the check route each mcpTunnelPollEvery until an HTTP
// answer of any status arrives, the timeout ends or the tunnel process ends.
// The check sends no token: any answer shows that the daemon is there.
func (t *mcpTunnel) waitReady(ctx context.Context, checkURL string, timeout time.Duration) error {
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	tick := time.NewTicker(mcpTunnelPollEvery)
	defer tick.Stop()
	for {
		if mcpTunnelAnswers(waitCtx, client, checkURL) {
			t.ready.Store(true)
			return nil
		}
		select {
		case <-t.exited:
			status := "an unknown status"
			if t.cmd.ProcessState != nil {
				status = t.cmd.ProcessState.String()
			}
			return fmt.Errorf("the tunnel command ended with %s before the daemon answered", status)
		case <-waitCtx.Done():
			if err := ctx.Err(); err != nil {
				return err
			}
			return fmt.Errorf("no answer from the daemon through the tunnel after %s", timeout)
		case <-tick.C:
		}
	}
}

// mcpTunnelAnswers reports whether an HTTP answer of any status came back
// from checkURL.
func mcpTunnelAnswers(ctx context.Context, client *http.Client, checkURL string) bool {
	ctx, cancel := context.WithTimeout(ctx, mcpTunnelCheckTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, checkURL, nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	return true
}

// copyOutput writes each line of the tunnel output to stderr with the
// prefix "tunnel: ".
func (t *mcpTunnel) copyOutput(r *os.File, stderr io.Writer) {
	defer close(t.outputDone)
	defer func() { _ = r.Close() }()
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadString('\n')
		if line = strings.TrimRight(line, "\r\n"); line != "" {
			_, _ = io.WriteString(stderr, mcpTunnelLinePrefix+line+"\n")
		}
		if err != nil {
			return
		}
	}
}

// watch tells stderr when the tunnel process ends on its own while the
// server runs. The server keeps its stream open: a later tool call gives the
// tool error "daemon not reachable at ADDRESS". There is no restart.
func (t *mcpTunnel) watch(stderr io.Writer) {
	defer close(t.watchDone)
	<-t.exited
	select {
	case <-t.stopping:
		return
	default:
	}
	if !t.ready.Load() {
		// The wait reports an early end as its error.
		return
	}
	// The last lines of the tunnel (the cause of its end) come first.
	mcpTunnelWaitAll(mcpTunnelOutputWait, t.outputDone)
	_, _ = io.WriteString(stderr, mcpTunnelLinePrefix+"the tunnel command ended\n")
}

// mcpTunnelSendSignal sends the signals of the stop; a test replaces it to
// count them.
var mcpTunnelSendSignal = mcpTunnelSignal

// stop ends the process group of the tunnel: a terminate signal, then a kill
// after mcpTunnelKillAfter when the process or a member of its group (the
// holders of the output pipe) still runs. It is safe to call more than once.
func (t *mcpTunnel) stop() {
	t.stopOnce.Do(func() {
		close(t.stopping)
		// Decision: a tunnel whose process ended and whose output pipe closed
		// has no member left, and the system can give its group id to another
		// process group: the stop sends no signal then. While the pipe is
		// open a member of the group can still run, so the stop signals it.
		if mcpTunnelClosed(t.exited) && mcpTunnelClosed(t.outputDone) {
			<-t.watchDone
			return
		}
		_ = mcpTunnelSendSignal(t.cmd, false)
		if !mcpTunnelWaitAll(mcpTunnelKillAfter, t.exited, t.outputDone) {
			_ = mcpTunnelSendSignal(t.cmd, true)
			<-t.exited
			mcpTunnelWaitAll(mcpTunnelOutputWait, t.outputDone)
		}
		<-t.watchDone
	})
}

// mcpTunnelClosed reports whether ch is closed, without a wait.
func mcpTunnelClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// mcpTunnelWaitAll waits until each channel is closed or d passes; it
// reports whether each channel closed.
func mcpTunnelWaitAll(d time.Duration, chans ...<-chan struct{}) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	for _, ch := range chans {
		select {
		case <-ch:
		case <-timer.C:
			return false
		}
	}
	return true
}

// mcpLockedWriter makes writes to one writer safe for concurrent use: the
// tunnel output and the messages of the command share stderr.
type mcpLockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *mcpLockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}
