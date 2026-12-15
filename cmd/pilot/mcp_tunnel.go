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

	"github.com/qf-studio/pilot/internal/mcpserver"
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

// mcpTunnelRestartTimeout bounds the wait for the daemon after a start again
// of the tunnel (GH-7045): a tool call waits for it, so it is shorter than
// the first wait of --tunnel-timeout and long enough for an SSM or SSH
// session to open.
const mcpTunnelRestartTimeout = 20 * time.Second

// mcpTunnelCallTimeout is the fresh time limit of a call that waited for a
// start again; it is the call timeout of internal/mcpserver.
const mcpTunnelCallTimeout = 15 * time.Second

// mcpTunnelLastLines is the number of the last output lines of a tunnel
// process that the line of a failed start again quotes.
const mcpTunnelLastLines = 3

// mcpTunnelRetryWait is the least time between a failed start again and the
// next try: a broken tunnel command must not start a process for each tool
// call. A test makes it small.
var mcpTunnelRetryWait = 5 * time.Second

// mcpTunnel is the tunnel of one pilot mcp: the running tunnel process and
// what a start again on the same local port needs. The daemon address never
// changes while the command runs.
type mcpTunnel struct {
	command  string // the tunnel command with the local port in place of {port}
	port     int
	baseURL  string
	checkURL string
	stderr   io.Writer
	// stopCtx ends when the stop begins; a start again waits under it.
	stopCtx    context.Context
	cancelStop context.CancelFunc

	// restartMu makes tool calls at the same time cause one start again:
	// the other calls wait for it and then use its result.
	restartMu sync.Mutex
	// retryAt is the earliest time of the next start try after a failed
	// one; guarded by restartMu.
	retryAt time.Time

	mu      sync.Mutex // guards proc and stopped
	proc    *mcpTunnelProc
	stopped bool
}

// mcpTunnelProc is one run of the tunnel process.
type mcpTunnelProc struct {
	cmd *exec.Cmd
	// ready is set once the daemon answered through the tunnel.
	ready      atomic.Bool
	exited     chan struct{} // closed when the tunnel process ended
	outputDone chan struct{} // closed when the output pipe of the tunnel closed
	watchDone  chan struct{} // closed when the watch of the process ended
	stopping   chan struct{} // closed when the stop began
	stopOnce   sync.Once

	lastMu sync.Mutex
	last   []string // the last output lines, at most mcpTunnelLastLines
}

// startMcpTunnel starts the tunnel command on a free local port, waits until
// the daemon answers through it, and returns the running tunnel: its baseURL
// is the local daemon address, its stop ends it, and its transport starts it
// again on the same port when it ended. stderr gets the output of the
// tunnel, each line with the prefix "tunnel: "; it must be safe for
// concurrent writes. The tunnel never writes to stdout: stdout carries only
// protocol messages.
func startMcpTunnel(ctx context.Context, cfg mcpTunnelConfig, stderr io.Writer) (*mcpTunnel, error) {
	port, err := mcpFreePort()
	if err != nil {
		return nil, err
	}
	baseURL := "http://127.0.0.1:" + strconv.Itoa(port)
	stopCtx, cancelStop := context.WithCancel(ctx)
	t := &mcpTunnel{
		command:    strings.ReplaceAll(cfg.command, mcpTunnelPlaceholder, strconv.Itoa(port)),
		port:       port,
		baseURL:    baseURL,
		checkURL:   baseURL + cfg.checkPath,
		stderr:     stderr,
		stopCtx:    stopCtx,
		cancelStop: cancelStop,
	}
	p, err := t.startProc()
	if err != nil {
		cancelStop()
		return nil, err
	}
	if err := p.waitReady(ctx, t.checkURL, cfg.timeout); err != nil {
		t.stop()
		return nil, err
	}
	return t, nil
}

// startProc starts one tunnel process on the port of the tunnel and makes it
// the current one. It starts nothing once the stop began.
func (t *mcpTunnel) startProc() (*mcpTunnelProc, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stopped {
		return nil, errors.New("the tunnel stopped")
	}
	cmd := mcpTunnelProcess(t.command)
	cmd.Env = mcpTunnelEnv(os.Environ())

	// Decision: the tunnel writes to a pipe of its own, not to an io.Writer:
	// os/exec would copy an io.Writer in a goroutine that Wait waits for, so
	// a child that keeps the pipe open would hold the end of the process.
	// Stdin stays nil: the tunnel reads /dev/null, never the protocol stream.
	r, w, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("start the tunnel command: %w", err)
	}
	cmd.Stdout = w
	cmd.Stderr = w
	if err := cmd.Start(); err != nil {
		_ = r.Close()
		_ = w.Close()
		return nil, fmt.Errorf("start the tunnel command: %w", err)
	}
	_ = w.Close()

	p := &mcpTunnelProc{
		cmd:        cmd,
		exited:     make(chan struct{}),
		outputDone: make(chan struct{}),
		watchDone:  make(chan struct{}),
		stopping:   make(chan struct{}),
	}
	go p.copyOutput(r, t.stderr)
	go func() {
		_ = cmd.Wait()
		close(p.exited)
	}()
	go p.watch(t.stderr)
	t.proc = p
	return p, nil
}

// mcpTunnelEnv returns env without the read token and the control token of
// pilot mcp (GH-7082): the tunnel command and each child of it (a shell, an
// ssh or aws process) never need them. Each other value stays: an aws
// tunnel can need the AWS values.
func mcpTunnelEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if name == mcpTokenEnv || name == mcpControlTokenEnv {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// up reports whether the current tunnel process runs and the daemon
// answered through it.
func (t *mcpTunnel) up() bool {
	t.mu.Lock()
	p := t.proc
	t.mu.Unlock()
	return p != nil && p.ready.Load() && !mcpTunnelClosed(p.exited)
}

// ensure starts the tunnel again when its process ended, and reports
// whether the call waited for a start again. Calls at the same time cause one
// start; the others wait under restartMu and see its result. After a failed
// start each call fails at once until mcpTunnelRetryWait passed.
func (t *mcpTunnel) ensure() (bool, error) {
	if t.up() {
		return false, nil
	}
	t.restartMu.Lock()
	defer t.restartMu.Unlock()
	if t.up() {
		// Another call started the tunnel again while this one waited.
		return true, nil
	}
	if t.stopCtx.Err() != nil {
		return true, errors.New("the tunnel stopped")
	}
	if wait := time.Until(t.retryAt); wait > 0 {
		return true, fmt.Errorf("the tunnel did not start again; the next try is in %s", wait.Round(time.Second))
	}
	if err := t.restart(); err != nil {
		if t.stopCtx.Err() == nil {
			t.retryAt = time.Now().Add(mcpTunnelRetryWait)
		}
		return true, err
	}
	t.retryAt = time.Time{}
	return true, nil
}

// restart starts the tunnel process again on the same local port and waits
// up to mcpTunnelRestartTimeout until the daemon answers, with the wait rule
// and the output copy of the first start. The caller holds restartMu.
func (t *mcpTunnel) restart() error {
	t.mu.Lock()
	old := t.proc
	t.mu.Unlock()
	if old != nil {
		// The watch of the old process writes its line first; then the
		// stop of the old process ends a member of its group that may
		// still hold the port.
		<-old.watchDone
		old.stop()
	}
	_, _ = io.WriteString(t.stderr, mcpTunnelLinePrefix+"starting the tunnel again\n")
	p, err := t.startProc()
	if err != nil {
		return err
	}
	if err := p.waitReady(t.stopCtx, t.checkURL, mcpTunnelRestartTimeout); err != nil {
		p.stop()
		if t.stopCtx.Err() != nil {
			// The stop of the command began: no line of a failed start.
			return errors.New("the tunnel stopped")
		}
		line := "the tunnel did not start again: " + err.Error()
		if last := p.lastLines(); len(last) > 0 {
			line += "; its last output: " + strings.Join(last, " | ")
		}
		_, _ = io.WriteString(t.stderr, mcpTunnelLinePrefix+line+"\n")
		return fmt.Errorf("the tunnel did not start again: %w", err)
	}
	_, _ = io.WriteString(t.stderr, mcpTunnelLinePrefix+"the tunnel is ready again\n")
	return nil
}

// stop ends the tunnel process that runs at that time; no start again begins
// after it. It is safe to call more than once.
func (t *mcpTunnel) stop() {
	t.mu.Lock()
	t.stopped = true
	t.cancelStop()
	p := t.proc
	t.mu.Unlock()
	if p != nil {
		p.stop()
	}
}

// transport is the round tripper of the MCP caller: it starts the tunnel
// again when its process ended, then sends the request.
func (t *mcpTunnel) transport() http.RoundTripper {
	base := http.DefaultTransport.(*http.Transport).Clone()
	return &mcpTunnelTransport{tunnel: t, base: base}
}

// mcpTunnelTransport starts the tunnel again before a request when the
// tunnel process ended.
type mcpTunnelTransport struct {
	tunnel *mcpTunnel
	base   *http.Transport
}

func (rt *mcpTunnelTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	waited, err := rt.tunnel.ensure()
	if err != nil {
		return nil, err
	}
	if !waited {
		return rt.base.RoundTrip(req)
	}
	// The connections of the old tunnel are gone.
	rt.base.CloseIdleConnections()
	// Decision: the http.Client of the caller starts its timer (15 s)
	// before it calls the round tripper, so the wait for a start again (up
	// to 20 s) runs inside that timer. A call that waited gets a fresh
	// deadline: its request runs under a context free of the timer of the
	// caller, with the same time limit from now. A cancel of the tool call
	// (context.Canceled) still ends it; the end of the old deadline does not.
	// The cancel is watched on the context of the tool call, not on
	// req.Context(): once the timer of the client fired, req.Context() keeps
	// DeadlineExceeded and never shows a later cancel (GH-7047).
	// The client also ends the call through req.Cancel, a channel it closes
	// when its timer fires (this round tripper is no *http.Transport), so the
	// copy of the request drops that channel too.
	call := mcpserver.CallContext(req)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(req.Context()), mcpTunnelCallTimeout)
	stopAfter := context.AfterFunc(call, func() {
		if errors.Is(call.Err(), context.Canceled) {
			cancel()
		}
	})
	fresh := req.WithContext(ctx)
	fresh.Cancel = nil //nolint:staticcheck // the deprecated field is how the client cancels this request
	resp, err := rt.base.RoundTrip(fresh)
	if err != nil {
		stopAfter()
		cancel()
		return nil, err
	}
	resp.Body = &mcpTunnelBody{ReadCloser: resp.Body, done: func() { stopAfter(); cancel() }}
	return resp, nil
}

// mcpTunnelBody ends the fresh deadline of a call when its body closes.
type mcpTunnelBody struct {
	io.ReadCloser
	once sync.Once
	done func()
}

func (b *mcpTunnelBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(b.done)
	return err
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
func (t *mcpTunnelProc) waitReady(ctx context.Context, checkURL string, timeout time.Duration) error {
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
// prefix "tunnel: ", and keeps the last lines.
func (t *mcpTunnelProc) copyOutput(r *os.File, stderr io.Writer) {
	defer close(t.outputDone)
	defer func() { _ = r.Close() }()
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadString('\n')
		if line = strings.TrimRight(line, "\r\n"); line != "" {
			_, _ = io.WriteString(stderr, mcpTunnelLinePrefix+line+"\n")
			t.lastMu.Lock()
			t.last = append(t.last, line)
			if len(t.last) > mcpTunnelLastLines {
				t.last = t.last[len(t.last)-mcpTunnelLastLines:]
			}
			t.lastMu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

// lastLines returns the last output lines of the process.
func (t *mcpTunnelProc) lastLines() []string {
	t.lastMu.Lock()
	defer t.lastMu.Unlock()
	return append([]string(nil), t.last...)
}

// watch tells stderr when the tunnel process ends on its own while the
// server runs. The server keeps its stream open, and the next tool call
// starts the tunnel again on the same local port (GH-7045): a port forward
// that ends when it is idle does not end the tools of the client session.
func (t *mcpTunnelProc) watch(stderr io.Writer) {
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
func (t *mcpTunnelProc) stop() {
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
