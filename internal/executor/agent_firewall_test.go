package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// GH-6431 (TASK-651): the firewall probe of the preflight. The connections
// run for real through mockSudoAgent (as the test user, who has no firewall);
// a reject rule is a line of the mock or a replaced runAsAgentDial.

// loopbackPort returns a port on 127.0.0.1: a free one (open false) or the
// port of a listener that stays open for the test (open true). The port is
// reserved for the test (reserveTestPort).
func loopbackPort(t *testing.T, open bool) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	reserveTestPort(t, port)
	if open {
		t.Cleanup(func() { _ = l.Close() })
	} else if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

// reservedTestPorts counts, per port number, the running tests that took the
// port from loopbackPort or freePortOn (GH-6930).
var reservedTestPorts = struct {
	sync.Mutex
	ports map[int]int
}{ports: map[int]int{}}

// reserveTestPort records port for t until the end of t: the control
// listener of the preflight does not take it (avoidReservedPorts). A port
// that a test closed can come back from the kernel, and a rule of the mock
// sudo for it would refuse the control connection.
func reserveTestPort(t *testing.T, port int) {
	reservedTestPorts.Lock()
	reservedTestPorts.ports[port]++
	reservedTestPorts.Unlock()
	t.Cleanup(func() {
		reservedTestPorts.Lock()
		defer reservedTestPorts.Unlock()
		if reservedTestPorts.ports[port]--; reservedTestPorts.ports[port] <= 0 {
			delete(reservedTestPorts.ports, port)
		}
	})
}

func testPortReserved(port int) bool {
	reservedTestPorts.Lock()
	defer reservedTestPorts.Unlock()
	return reservedTestPorts.ports[port] > 0
}

// avoidReservedPortsTries bounds the listens of avoidReservedPorts.
const avoidReservedPortsTries = 20

// avoidReservedPorts wraps listen for runAsControlListen: while the kernel
// gives a reserved port (reserveTestPort), it closes that listener and
// listens again, up to avoidReservedPortsTries times; then it fails the test
// and returns an error.
func avoidReservedPorts(t *testing.T, listen func(network, address string) (net.Listener, error)) func(network, address string) (net.Listener, error) {
	return func(network, address string) (net.Listener, error) {
		var last int
		for try := 0; try < avoidReservedPortsTries; try++ {
			l, err := listen(network, address)
			if err != nil {
				return nil, err
			}
			last = l.Addr().(*net.TCPAddr).Port
			if !testPortReserved(last) {
				return l, nil
			}
			_ = l.Close()
		}
		err := fmt.Errorf("control listener: the kernel gave a port reserved by a test %d times in a row (last %d)", avoidReservedPortsTries, last)
		t.Error(err)
		return nil, err
	}
}

// stubControlListen sets runAsControlListen to avoidReservedPorts over its
// present value for the time of the test.
func stubControlListen(t *testing.T) {
	t.Helper()
	prev := runAsControlListen
	runAsControlListen = avoidReservedPorts(t, prev)
	t.Cleanup(func() { runAsControlListen = prev })
}

// runFirewallPreflight runs the preflight on a stubbed host with the real
// firewall check, mock sudo with extra and gatewayPort on 127.0.0.1 in the
// config. The metadata address is the loopback port metadataPort, a closed
// one when 0. The log has the Debug lines. The mock sudo has run once through
// PATH before the preflight (warmMockSudo), and its log is empty then.
func runFirewallPreflight(t *testing.T, extra string, gatewayPort, metadataPort int) (log *bytes.Buffer, sudoLog string, err error) {
	t.Helper()
	return runFirewallPreflightHost(t, extra, gatewayPort, "127.0.0.1", metadataPort)
}

// firewallConfig is the config of runFirewallPreflightHost.
func firewallConfig(gatewayPort int, gatewayHost string) *ClaudeCodeConfig {
	return &ClaudeCodeConfig{RunAsUser: "pilot-agent", RunAsGroup: "pilot-agents",
		RunAsGatewayPort: gatewayPort, RunAsGatewayHost: gatewayHost}
}

// runFirewallPreflightHost is runFirewallPreflight with gatewayHost as the
// gateway host of the config.
func runFirewallPreflightHost(t *testing.T, extra string, gatewayPort int, gatewayHost string, metadataPort int) (log *bytes.Buffer, sudoLog string, err error) {
	t.Helper()
	return runFirewallPreflightConfig(t, extra, firewallConfig(gatewayPort, gatewayHost), metadataPort)
}

// runFirewallPreflightConfig is runFirewallPreflight with cfg as the config.
func runFirewallPreflightConfig(t *testing.T, extra string, cfg *ClaudeCodeConfig, metadataPort int) (log *bytes.Buffer, sudoLog string, err error) {
	t.Helper()
	setRunAsStateForTest(t, nil, "")
	sudoLog = mockSudoAgent(t, "", extra)
	// GH-6962: the first run of the mock through PATH is not inside the time
	// limit of a probe; the log line of this run is removed.
	warmMockSudo(t)
	if err := os.Remove(sudoLog); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	stubRunAsHost(t, "linux", "1000", map[string]string{"pilot-agent": t.TempDir()})
	runAsFirewallCheck = checkRunAsFirewall
	stubControlListen(t)
	if metadataPort == 0 {
		metadataPort = loopbackPort(t, false)
	}
	prev := runAsMetadataAddr
	runAsMetadataAddr = fmt.Sprintf("127.0.0.1:%d", metadataPort)
	t.Cleanup(func() { runAsMetadataAddr = prev })
	log = &bytes.Buffer{}
	prevLog := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prevLog) })
	PreflightRunAsUser(cfg, "", true, 0)
	return log, sudoLog, RunAsUserPreflightError()
}

// firewallProbes counts the connections of the probe that ran through mock
// sudo.
func firewallProbes(t *testing.T, sudoLog string) int {
	t.Helper()
	var n int
	for _, c := range sudoCalls(t, sudoLog) {
		if strings.Contains(c, "/dev/tcp/") {
			n++
		}
	}
	return n
}

// rejectPort is mock sudo code that fails the probe of port on 127.0.0.1.
func rejectPort(port int) string {
	return rejectAddr("127.0.0.1", port)
}

// rejectAddr is mock sudo code that fails the connection of the probe of
// port on ip: the probe runs and prints the start line and the marker with
// status 1, as bash does for a refused connection.
func rejectAddr(ip string, port int) string {
	return fmt.Sprintf(`case "$*" in *"/dev/tcp/%s/%d;"*) echo %s; echo %s1; exit 0 ;; esac`, ip, port, runAsProbeStart, runAsProbeMarker)
}

// gatewayProbesOn returns, sorted, the addresses on which a probe of the
// sudo log connected to port.
func gatewayProbesOn(t *testing.T, sudoLog string, port int) []string {
	t.Helper()
	var out []string
	for _, c := range sudoCalls(t, sudoLog) {
		_, rest, ok := strings.Cut(c, "/dev/tcp/")
		if !ok {
			continue
		}
		addr, _, _ := strings.Cut(rest, ";")
		if i := strings.LastIndex(addr, "/"); i > 0 && addr[i+1:] == fmt.Sprint(port) {
			out = append(out, addr[:i])
		}
	}
	sort.Strings(out)
	return out
}

// slowPort is mock sudo code that holds the probe of port on 127.0.0.1 for
// longer than the time limit after the start line of the probe, as a
// connection with no answer. The kill of the cancel reaches the mock as
// `-PGID` (the mock drops everything up to the first "--") and is run here.
func slowPort(port int) string {
	return fmt.Sprintf(`case "$1" in -[0-9]*) kill -s KILL -- "$1"; exit $? ;; esac
case "$*" in *"/dev/tcp/127.0.0.1/%d"*) echo %s; sleep 10; exit 1 ;; esac`, port, runAsProbeStart)
}

// hungPort is slowPort without the start line: a sudo that hangs for the
// probe of port on 127.0.0.1 and prints nothing.
func hungPort(port int) string {
	return fmt.Sprintf(`case "$1" in -[0-9]*) kill -s KILL -- "$1"; exit $? ;; esac
case "$*" in *"/dev/tcp/127.0.0.1/%d"*) sleep 10; exit 1 ;; esac`, port)
}

func requireFirewallRefusal(t *testing.T, log *bytes.Buffer, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("preflight error = %v, want a refusal naming %q", err, want)
	}
	if n := strings.Count(log.String(), "level=ERROR"); n != 1 || !strings.Contains(log.String(), want) {
		t.Errorf("want one Error line naming %q, got:\n%s", want, log.String())
	}
}

// mutation pin: without the control connection a probe tool that does not
// work reads as a blocked metadata address and gateway port, the preflight
// passes and this test fails.
func TestRunAsFirewallBrokenProbeToolRefuses(t *testing.T) {
	log, _, err := runFirewallPreflight(t, `[ "$1" = bash ] && exit 1`, loopbackPort(t, false), 0)
	requireFirewallRefusal(t, log, err, "the probe tool (bash /dev/tcp) does not work")
}

func TestRunAsFirewallGatewayPortReachedRefuses(t *testing.T) {
	port := loopbackPort(t, false)
	log, _, err := runFirewallPreflight(t, "", port, 0)
	requireFirewallRefusal(t, log, err, fmt.Sprintf("reached the gateway port %d", port))
}

func TestRunAsFirewallMetadataReachedRefuses(t *testing.T) {
	gw, md := loopbackPort(t, false), loopbackPort(t, true)
	log, _, err := runFirewallPreflight(t, rejectPort(gw), gw, md)
	requireFirewallRefusal(t, log, err, fmt.Sprintf("reached the metadata address 127.0.0.1:%d", md))
}

func TestRunAsFirewallGatewayPortTakenRefuses(t *testing.T) {
	port := loopbackPort(t, true)
	log, _, err := runFirewallPreflight(t, rejectPort(port), port, 0)
	requireFirewallRefusal(t, log, err, fmt.Sprintf("cannot listen on the gateway port %d", port))
}

// A reject rule for the gateway port as a replaced dial function; the control
// and metadata connections still run as the agent user through mock sudo.
func TestRunAsFirewallGatewayPortBlockedPasses(t *testing.T) {
	port := loopbackPort(t, false)
	gwAddr := fmt.Sprintf("127.0.0.1:%d", port)
	var mu sync.Mutex
	var dialed []string
	prev := runAsAgentDial
	runAsAgentDial = func(s *runAsSettings, addr string, timeout time.Duration) (agentDialResult, error) {
		mu.Lock()
		dialed = append(dialed, addr)
		mu.Unlock()
		if addr == gwAddr {
			if l, err := net.Listen("tcp", gwAddr); err == nil {
				_ = l.Close()
				t.Errorf("no listener of the daemon on the gateway port %d during the probe", port)
			}
			return agentDialFailed, nil
		}
		return agentDialAs(s, addr, timeout)
	}
	t.Cleanup(func() { runAsAgentDial = prev })

	log, sudoLog, err := runFirewallPreflight(t, "", port, 0)
	if err != nil || strings.Contains(log.String(), "level=ERROR") || strings.Contains(log.String(), "level=WARN") {
		t.Fatalf("preflight error %v, want a pass without Error or Warn line:\n%s", err, log.String())
	}
	sort.Strings(dialed)
	if len(dialed) != 3 || !strings.Contains(strings.Join(dialed, " "), gwAddr) {
		t.Errorf("dialed %q, want the control, metadata and gateway connections", dialed)
	}
	var probes int
	for _, c := range sudoCalls(t, sudoLog) {
		if strings.Contains(c, "-u pilot-agent") && strings.Contains(c, "-- bash --norc --noprofile -p -c echo "+runAsProbeStart+"; : 2>/dev/null </dev/tcp/127.0.0.1/") {
			probes++
		}
	}
	if probes != 2 {
		t.Errorf("want the control and metadata connections as the agent user through sudo, got %q", sudoCalls(t, sudoLog))
	}
	l, lerr := net.Listen("tcp", gwAddr)
	if lerr != nil {
		t.Fatalf("gateway port %d still held after the probe: %v", port, lerr)
	}
	_ = l.Close()
}

// GH-6455: every entry point but the daemon start passes no gateway port:
// the gateway part is skipped with one Debug line, no Warn.
func TestRunAsFirewallGatewayPortZeroDebug(t *testing.T) {
	log, sudoLog, err := runFirewallPreflight(t, "", 0, 0)
	if err != nil {
		t.Fatalf("preflight error %v\n%s", err, log.String())
	}
	var lines []string
	for _, l := range strings.Split(log.String(), "\n") {
		if strings.Contains(l, "the gateway port is not probed") {
			lines = append(lines, l)
		}
	}
	if strings.Contains(log.String(), "level=WARN") || len(lines) != 1 || !strings.Contains(lines[0], "level=DEBUG") {
		t.Errorf("want one Debug line and no Warn line for the gateway port, got:\n%s", log.String())
	}
	var probes int
	for _, c := range sudoCalls(t, sudoLog) {
		if strings.Contains(c, "/dev/tcp/") {
			probes++
		}
	}
	if probes != 2 {
		t.Errorf("want the control and metadata connections only, got %q", sudoCalls(t, sudoLog))
	}
}

// The probe is the last check of the preflight, gets the gateway port of the
// config, and does not run after a failed check.
func TestRunAsFirewallIsTheLastCheck(t *testing.T) {
	for _, dataFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("data_dir_fails=%v", dataFails), func(t *testing.T) {
			setRunAsStateForTest(t, nil, "")
			_ = mockSudo(t, 0)
			stubRunAsHost(t, "linux", "1000", map[string]string{"pilot-agent": t.TempDir()})
			var order []string
			runAsWorkspaceCheck = func(*runAsSettings) string { order = append(order, "workspace"); return "" }
			runAsDataDirCheck = func(*runAsSettings) string {
				order = append(order, "data")
				if dataFails {
					return "data dir stub"
				}
				return ""
			}
			port := 0
			runAsFirewallCheck = func(s *runAsSettings) string {
				order = append(order, "firewall")
				port = s.gatewayPort
				return "firewall: stub"
			}
			PreflightRunAsUser(&ClaudeCodeConfig{RunAsUser: "pilot-agent", RunAsGroup: "pilot-agents",
				RunAsGatewayPort: 9091}, "", true, 0)
			err := RunAsUserPreflightError()
			want := "workspace,data,firewall"
			if dataFails {
				want = "workspace,data"
			}
			if got := strings.Join(order, ","); got != want {
				t.Fatalf("checks ran as %s, want %s", got, want)
			}
			if !dataFails && (port != 9091 || err == nil || !strings.Contains(err.Error(), "firewall: stub")) {
				t.Errorf("gateway port %d, error %v: want port 9091 and the refusal of the probe", port, err)
			}
		})
	}
}

func TestRunAsFirewallNotRunWithOptionEmpty(t *testing.T) {
	setRunAsStateForTest(t, nil, "")
	sudoLog := mockSudoAgent(t, "", "")
	prevCheck, prevDial := runAsFirewallCheck, runAsAgentDial
	ran := false
	runAsFirewallCheck = func(*runAsSettings) string { ran = true; return "unexpected" }
	runAsAgentDial = func(*runAsSettings, string, time.Duration) (agentDialResult, error) {
		ran = true
		return agentDialFailed, nil
	}
	t.Cleanup(func() { runAsFirewallCheck, runAsAgentDial = prevCheck, prevDial })
	PreflightRunAsUser(&ClaudeCodeConfig{RunAsGatewayPort: 9091}, "", true, 0)
	if ran {
		t.Error("the firewall probe ran with run_as_user empty")
	}
	if err := RunAsUserPreflightError(); err != nil {
		t.Errorf("preflight with the option empty: %v", err)
	}
	if _, err := os.Stat(sudoLog); err == nil {
		t.Errorf("sudo ran with the option empty: %q", sudoCalls(t, sudoLog))
	}
}

// GH-6455: a reject rule of the host script answers with a TCP reset, so a
// gateway connection with no answer by the time limit proves no rule.
// mutation pin: count a timeout at the gateway port as blocked -> the
// preflight passes and this test fails.
// GH-6962: the limit is 1.5 seconds, so a slow start of the mock sudo on a
// loaded host does not read as a probe that did not run; slowPort holds the
// probe for 10 seconds, above the limit.
func TestRunAsFirewallGatewayTimeoutRefuses(t *testing.T) {
	prev := runAsDialTimeout
	runAsDialTimeout = 1500 * time.Millisecond
	t.Cleanup(func() { runAsDialTimeout = prev })
	port := loopbackPort(t, false)
	slow := slowPort(port)
	start := time.Now()
	log, _, err := runFirewallPreflight(t, slow, port, 0)
	requireFirewallRefusal(t, log, err, fmt.Sprintf("no answer from the gateway port %d on 127.0.0.1", port))
	if d := time.Since(start); d > 8*time.Second {
		t.Errorf("preflight took %s: the probe did not stop at the time limit", d)
	}
}

// For the metadata address a timeout stays a block.
// GH-6962: the limit is 1.5 seconds, below the 10 seconds of slowPort.
func TestRunAsFirewallMetadataTimeoutPasses(t *testing.T) {
	prev := runAsDialTimeout
	runAsDialTimeout = 1500 * time.Millisecond
	t.Cleanup(func() { runAsDialTimeout = prev })
	gw, md := loopbackPort(t, false), loopbackPort(t, true)
	log, _, err := runFirewallPreflight(t, rejectPort(gw)+"\n"+slowPort(md), gw, md)
	if err != nil {
		t.Fatalf("preflight error %v, want a pass:\n%s", err, log.String())
	}
}

// GH-6516: no answer from the metadata address is a block only after the
// start line of the probe: a sudo that hangs for the time limit and prints
// nothing never tried a connection.
// mutation pin: drop the start line condition of agentDialAs -> the hung
// case passes and this test fails.
// GH-6530: the first run of a new mock script takes up to a second on a
// loaded host, before its start line; the start_line case runs the mock once
// before the measured call and has a limit of 2 seconds.
// GH-6962: both cases run the mock once before the measured call; the
// no_start_line case has a limit of 1.5 seconds, below the 10 seconds of
// hungPort.
func TestRunAsFirewallMetadataNoStartRefuses(t *testing.T) {
	for name, started := range map[string]bool{"no_start_line": false, "start_line": true} {
		t.Run(name, func(t *testing.T) {
			prev := runAsDialTimeout
			runAsDialTimeout = 1500 * time.Millisecond
			t.Cleanup(func() { runAsDialTimeout = prev })
			gw, md := loopbackPort(t, false), loopbackPort(t, true)
			slow := hungPort(md)
			if started {
				slow = slowPort(md)
				runAsDialTimeout = 2 * time.Second
			}
			s := &runAsSettings{user: "pilot-agent", group: "pilot-agents", gid: -1, home: t.TempDir()}
			_ = mockSudoAgent(t, "", slow)
			warmMockSudo(t)
			want := agentDialNotRun
			if started {
				want = agentDialNoAnswer
			}
			if got, _ := agentDialAs(s, fmt.Sprintf("127.0.0.1:%d", md), runAsDialTimeout); got != want {
				t.Errorf("agentDialAs of the metadata address = %d, want %d", got, want)
			}

			log, _, err := runFirewallPreflight(t, rejectPort(gw)+"\n"+slow, gw, md)
			if started {
				if err != nil {
					t.Fatalf("preflight error %v, want a pass:\n%s", err, log.String())
				}
				return
			}
			requireFirewallRefusal(t, log, err, fmt.Sprintf("the probe of the metadata address 127.0.0.1:%d did not run", md))
		})
	}
}

// GH-6516: the probe shell reads no start file of the agent user.
func TestRunAsFirewallProbeShellReadsNoStartFile(t *testing.T) {
	gw := loopbackPort(t, false)
	log, sudoLog, err := runFirewallPreflight(t, rejectPort(gw), gw, 0)
	if err != nil {
		t.Fatalf("preflight error %v\n%s", err, log.String())
	}
	var probes int
	for _, c := range sudoCalls(t, sudoLog) {
		if !strings.Contains(c, "/dev/tcp/") {
			continue
		}
		probes++
		if !strings.Contains(c, "-- bash --norc --noprofile -p -c ") {
			t.Errorf("probe %q: want bash with --norc, --noprofile and -p", c)
		}
	}
	if probes != 3 {
		t.Errorf("want the control, metadata and gateway connections, got %q", sudoCalls(t, sudoLog))
	}
}

// GH-6516: a probe that writes more than runAsProbeOutputLimit bytes did not
// run, a valid marker after the output too.
func TestRunAsFirewallProbeOutputLimit(t *testing.T) {
	gw, md := loopbackPort(t, false), loopbackPort(t, false)
	big := fmt.Sprintf(`echo %s; head -c 1048576 /dev/zero | tr '\0' x; echo; echo %s1; exit 0`, runAsProbeStart, runAsProbeMarker)
	start := time.Now()
	log, _, err := runFirewallPreflight(t, rejectPort(gw)+"\n"+onAddr(md, big), gw, md)
	requireFirewallRefusal(t, log, err, fmt.Sprintf("the probe of the metadata address 127.0.0.1:%d did not run", md))
	if d := time.Since(start); d > 8*time.Second {
		t.Errorf("preflight took %s", d)
	}
}

// GH-6516: a gateway port above 65535 is refused at once, with the port in
// the message, before any listener or probe.
func TestRunAsFirewallGatewayPortAboveRangeRefuses(t *testing.T) {
	start := time.Now()
	log, sudoLog, err := runFirewallPreflight(t, "", 70000, 0)
	requireFirewallRefusal(t, log, err, "the gateway port 70000 is above 65535")
	if strings.Contains(err.Error(), "cannot listen") {
		t.Errorf("preflight error %v: want the port range refusal, not a listen failure", err)
	}
	if n := firewallProbes(t, sudoLog); n != 0 {
		t.Errorf("want no probe, got %q", sudoCalls(t, sudoLog))
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("preflight took %s, want a refusal with no wait", d)
	}
}

// GH-6477: the tests shorten runAsDialTimeout; the control connection keeps
// its own limit, so a slow mock sudo under -race does not read as a probe
// tool that does not work.
// mutation pin: bound the control connection by runAsDialTimeout -> this
// test fails.
// GH-6962: runAsDialTimeout is 1.5 seconds, so the metadata probe of a
// warm mock sudo starts within it on a loaded host (at 200 milliseconds it
// did not, and read as a probe that did not run); the control connection
// sleeps 2 seconds, above the 1.5 seconds and below its own limit of 3
// seconds (runAsControlDialTimeout).
func TestRunAsFirewallControlDialKeepsItsLimit(t *testing.T) {
	prev := runAsDialTimeout
	runAsDialTimeout = 1500 * time.Millisecond
	t.Cleanup(func() { runAsDialTimeout = prev })
	gw, md := loopbackPort(t, false), loopbackPort(t, false)
	// Every connection but the gateway and metadata ones (the control one)
	// answers after more than runAsDialTimeout.
	slowControl := fmt.Sprintf(`case "$1" in -[0-9]*) kill -s KILL -- "$1"; exit $? ;; esac
case "$*" in *"/dev/tcp/127.0.0.1/%d;"*) echo %s; echo %s1; exit 0 ;; *"/dev/tcp/127.0.0.1/%d;"*) ;; *"/dev/tcp/"*) sleep 2 ;; esac`, gw, runAsProbeStart, runAsProbeMarker, md)
	log, sudoLog, err := runFirewallPreflight(t, slowControl, gw, md)
	if err != nil {
		t.Fatalf("preflight error %v, want a pass:\n%s", err, log.String())
	}
	if n := firewallProbes(t, sudoLog); n != 3 {
		t.Errorf("want the control, metadata and gateway connections, got %q", sudoCalls(t, sudoLog))
	}
}

// GH-6455: a failed result is not kept (pilot start --replace: the port was
// held by the old daemon); a passed one is.
// GH-7271: the port is free after held closes, and the kernel can give it to
// the control listener of the second preflight, where the mock rejects it. So
// the port is reserved, and the listen stub gives it to that listener first.
// mutation pin: drop reserveTestPort -> this test fails.
func TestRunAsFirewallFailedResultIsNotKept(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := held.Addr().(*net.TCPAddr).Port
	reserveTestPort(t, port)
	heldAddr := held.Addr().String()
	released, gavePort := false, false
	prev := runAsControlListen
	runAsControlListen = func(network, address string) (net.Listener, error) {
		if released && !gavePort {
			gavePort = true
			address = heldAddr
		}
		return prev(network, address)
	}
	t.Cleanup(func() { runAsControlListen = prev })
	log, sudoLog, err := runFirewallPreflight(t, rejectPort(port), port, 0)
	requireFirewallRefusal(t, log, err, fmt.Sprintf("cannot listen on the gateway port %d", port))
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	released = true
	before := firewallProbes(t, sudoLog)

	PreflightRunAsUser(firewallConfig(port, "127.0.0.1"), "", true, 0)
	if err := RunAsUserPreflightError(); err != nil {
		t.Fatalf("second preflight with the same settings: %v, want the probes run again and a pass", err)
	}
	if !gavePort {
		t.Fatalf("the control listener of the second preflight was not offered the port %d", port)
	}
	afterPass := firewallProbes(t, sudoLog)
	if afterPass <= before {
		t.Fatalf("the probes did not run again after a failed result (%d connections before, %d after)", before, afterPass)
	}

	PreflightRunAsUser(firewallConfig(port, "127.0.0.1"), "", true, 0)
	if err := RunAsUserPreflightError(); err != nil || firewallProbes(t, sudoLog) != afterPass {
		t.Errorf("third preflight: error %v, %d connections (want %d): a passed result is kept", err, firewallProbes(t, sudoLog), afterPass)
	}
}

// secondProbeAddr returns a local IPv4 address other than 127.0.0.1 that the
// test can listen on: 127.0.0.2 (all of 127.0.0.0/8 is local on Linux), else
// the first local IPv4 address of the host.
func secondProbeAddr(t *testing.T) string {
	t.Helper()
	for _, ip := range append([]string{"127.0.0.2"}, localIPv4s()...) {
		if l, err := net.Listen("tcp", net.JoinHostPort(ip, "0")); err == nil {
			_ = l.Close()
			return ip
		}
	}
	t.Fatal("no local IPv4 address other than 127.0.0.1 to listen on")
	return ""
}

// freePortOn returns a port that is free on every host of hosts.
func freePortOn(t *testing.T, hosts ...string) int {
	t.Helper()
	for try := 0; try < 20; try++ {
		first, err := net.Listen("tcp", net.JoinHostPort(hosts[0], "0"))
		if err != nil {
			t.Fatal(err)
		}
		port := first.Addr().(*net.TCPAddr).Port
		ls, free := []net.Listener{first}, true
		for _, h := range hosts[1:] {
			l, err := net.Listen("tcp", net.JoinHostPort(h, fmt.Sprint(port)))
			if err != nil {
				free = false
				break
			}
			ls = append(ls, l)
		}
		for _, l := range ls {
			_ = l.Close()
		}
		if free {
			reserveTestPort(t, port)
			return port
		}
	}
	t.Fatalf("no port free on all of %q", hosts)
	return 0
}

// GH-6455: with a gateway host that is not a loopback address the gateway
// port on a non-loopback local address must be closed too. GH-6477: the
// local address is stubbed, so the test runs on a runner with no
// non-loopback IPv4 address too, and the port is free on both addresses.
// mutation pin: probe the gateway port on 127.0.0.1 only for a gateway host
// 0.0.0.0 -> this test fails (on every runner, it no longer skips).
func TestRunAsFirewallNonLoopbackGatewayHost(t *testing.T) {
	ip := secondProbeAddr(t)
	stubLocalIPv4s(t, ip)
	for _, blocked := range []bool{false, true} {
		t.Run(fmt.Sprintf("blocked=%v", blocked), func(t *testing.T) {
			port := freePortOn(t, "127.0.0.1", ip)
			extra := rejectPort(port)
			if blocked {
				extra += "\n" + rejectAddr(ip, port)
			}
			log, sudoLog, err := runFirewallPreflightHost(t, extra, port, "0.0.0.0", 0)
			if !blocked {
				requireFirewallRefusal(t, log, err, fmt.Sprintf("reached the gateway port %d on %s", port, ip))
				return
			}
			if err != nil || strings.Contains(log.String(), "level=WARN") {
				t.Fatalf("preflight error %v, want a pass without Warn line:\n%s", err, log.String())
			}
			if n := firewallProbes(t, sudoLog); n != 4 {
				t.Errorf("want the control, metadata and two gateway connections, got %q", sudoCalls(t, sudoLog))
			}
		})
	}
}

// stubLocalIPv4s replaces the local IPv4 addresses of the host.
func stubLocalIPv4s(t *testing.T, ips ...string) {
	t.Helper()
	prev := runAsLocalIPv4s
	runAsLocalIPv4s = func() []string { return ips }
	t.Cleanup(func() { runAsLocalIPv4s = prev })
}

// GH-6480: a literal IPv4 host is probed on that address alone, the second
// local address and 127.0.0.2 too; a wildcard, an empty host or a host name
// on 127.0.0.1 and every local address.
// mutation pin: return only the first non-loopback address for each host ->
// this test fails.
func TestGatewayProbeAddrs(t *testing.T) {
	stubLocalIPv4s(t, "10.0.0.5", "10.0.0.6")
	for host, want := range map[string]string{
		"10.0.0.6":      "10.0.0.6",
		"10.0.0.5":      "10.0.0.5",
		"127.0.0.2":     "127.0.0.2",
		"127.0.0.1":     "127.0.0.1",
		"192.0.2.9":     "192.0.2.9",
		"0.0.0.0":       "127.0.0.1 10.0.0.5 10.0.0.6",
		"":              "127.0.0.1 10.0.0.5 10.0.0.6",
		"::":            "127.0.0.1 10.0.0.5 10.0.0.6",
		"pilot.example": "127.0.0.1 10.0.0.5 10.0.0.6",
		"localhost":     "127.0.0.1 10.0.0.5 10.0.0.6",
		"::1":           "127.0.0.1",
		"2001:db8::1":   "127.0.0.1",
	} {
		if got := strings.Join(gatewayProbeAddrs(host), " "); got != want {
			t.Errorf("gatewayProbeAddrs(%q) = %q, want %q", host, got, want)
		}
	}
}

// GH-6477: a link-local address is not a local address of the probe.
// mutation pin: take every non-loopback address, link-local included ->
// this test fails.
func TestRunAsFirewallLocalIPv4sOfSkipsLinkLocal(t *testing.T) {
	ipNet := func(cidr string) net.Addr {
		ip, n, err := net.ParseCIDR(cidr)
		if err != nil {
			t.Fatal(err)
		}
		n.IP = ip
		return n
	}
	for _, tc := range []struct {
		addrs []string
		want  string
	}{
		{[]string{"127.0.0.1/8", "169.254.10.20/16", "10.0.0.5/24", "10.0.1.7/24"}, "10.0.0.5 10.0.1.7"},
		{[]string{"::1/128", "fe80::1/64", "169.254.10.20/16", "192.168.1.4/24", "2001:db8::1/64"}, "192.168.1.4"},
		{[]string{"127.0.0.1/8", "169.254.10.20/16"}, ""},
	} {
		var addrs []net.Addr
		for _, a := range tc.addrs {
			addrs = append(addrs, ipNet(a))
		}
		if got := strings.Join(localIPv4sOf(addrs), " "); got != tc.want {
			t.Errorf("localIPv4sOf(%q) = %q, want %q", tc.addrs, got, tc.want)
		}
	}
}

// With no non-loopback local address that part is skipped with one Warn
// line; the loopback part still runs.
func TestRunAsFirewallNonLoopbackGatewayHostNoAddressWarns(t *testing.T) {
	stubLocalIPv4s(t)
	port := loopbackPort(t, false)
	log, sudoLog, err := runFirewallPreflightHost(t, rejectPort(port), port, "0.0.0.0", 0)
	if err != nil {
		t.Fatalf("preflight error %v\n%s", err, log.String())
	}
	if n := strings.Count(log.String(), "level=WARN"); n != 1 || !strings.Contains(log.String(), "no non-loopback IPv4 address") {
		t.Errorf("want one Warn line for the missing address, got:\n%s", log.String())
	}
	if n := firewallProbes(t, sudoLog); n != 3 {
		t.Errorf("want the control, metadata and loopback gateway connections, got %q", sudoCalls(t, sudoLog))
	}
}

func TestLoopbackGatewayHost(t *testing.T) {
	for host, want := range map[string]bool{
		"127.0.0.1": true, "127.0.0.2": true, "localhost": true, "::1": true,
		"0.0.0.0": false, "": false, "10.0.0.5": false, "pilot.example": false,
	} {
		if got := loopbackGatewayHost(host); got != want {
			t.Errorf("loopbackGatewayHost(%q) = %v, want %v", host, got, want)
		}
	}
}

// notRunProbes are mock sudo ends of a probe that never reports a connection
// try: the probe is killed, bash is missing (127), sudo fails for the agent
// user before bash runs.
var notRunProbes = map[string]string{
	"killed":    `kill -s KILL $$`,
	"exit127":   `echo "bash: command not found" >&2; exit 127`,
	"sudo_fail": `echo "sudo: unable to fork: Resource temporarily unavailable" >&2; exit 1`,
}

// onAddr is mock sudo code that runs body for the probe of port on
// 127.0.0.1.
func onAddr(port int, body string) string {
	return fmt.Sprintf(`case "$*" in *"/dev/tcp/127.0.0.1/%d;"*) %s ;; esac`, port, body)
}

// GH-6480: a probe of the gateway port that did not run proves no reject
// rule and is a refusal; the control connection still connects.
// mutation pin: count a probe with no marker as a failed connection -> this
// test fails.
func TestRunAsFirewallGatewayProbeNotRunRefuses(t *testing.T) {
	for name, body := range notRunProbes {
		t.Run(name, func(t *testing.T) {
			port := loopbackPort(t, false)
			log, sudoLog, err := runFirewallPreflight(t, onAddr(port, body), port, 0)
			requireFirewallRefusal(t, log, err, fmt.Sprintf("the probe of the gateway port %d on 127.0.0.1 did not run", port))
			if n := firewallProbes(t, sudoLog); n != 3 {
				t.Errorf("want the control, metadata and gateway connections, got %q", sudoCalls(t, sudoLog))
			}
		})
	}
}

// GH-6480: the same for the metadata address.
func TestRunAsFirewallMetadataProbeNotRunRefuses(t *testing.T) {
	for name, body := range notRunProbes {
		t.Run(name, func(t *testing.T) {
			gw, md := loopbackPort(t, false), loopbackPort(t, false)
			log, _, err := runFirewallPreflight(t, rejectPort(gw)+"\n"+onAddr(md, body), gw, md)
			requireFirewallRefusal(t, log, err, fmt.Sprintf("the probe of the metadata address 127.0.0.1:%d did not run", md))
		})
	}
}

// GH-6480: the control connection reads the marker too: a probe that exits
// 0 without it does not prove a connection.
func TestRunAsFirewallControlWithoutMarkerRefuses(t *testing.T) {
	gw, md := loopbackPort(t, false), loopbackPort(t, false)
	extra := rejectPort(gw) + "\n" + rejectPort(md) + "\n" + `case "$*" in *"/dev/tcp/"*) exit 0 ;; esac`
	log, _, err := runFirewallPreflight(t, extra, gw, md)
	requireFirewallRefusal(t, log, err, "the probe tool (bash /dev/tcp) does not work")
}

// GH-6516: the status is exactly 0 or 1, as bash prints it; the start line
// is not a status line. GH-6530: exactly one start line, the whole line,
// comes before exactly one status line.
// mutation pin: read the status with strconv.Atoi -> the case 01 fails.
func TestRunAsFirewallProbeMarkerResult(t *testing.T) {
	start := runAsProbeStart + "\n"
	for out, want := range map[string]agentDialResult{
		start + runAsProbeMarker + "0\n":            agentDialConnected,
		start + runAsProbeMarker + "1\n":            agentDialFailed,
		"motd\n" + start + runAsProbeMarker + "1\n": agentDialFailed,
		start + "motd\n" + runAsProbeMarker + "0\n": agentDialConnected,
		"":                                     agentDialNotRun,
		start:                                  agentDialNotRun,
		runAsProbeMarker + "0\n":               agentDialNotRun,
		runAsProbeMarker + "1\n":               agentDialNotRun,
		"motd\n" + runAsProbeMarker + "1\n":    agentDialNotRun,
		runAsProbeMarker + "1\n" + start:       agentDialNotRun,
		runAsProbeMarker + "0\n" + start:       agentDialNotRun,
		"x" + start + runAsProbeMarker + "0\n": agentDialNotRun,
		runAsProbeStart + "x\n" + runAsProbeMarker + "1\n":          agentDialNotRun,
		start + start + runAsProbeMarker + "1\n":                    agentDialNotRun,
		start + runAsProbeMarker + "\n":                             agentDialNotRun,
		start + runAsProbeMarker + "x\n":                            agentDialNotRun,
		start + runAsProbeMarker + "01\n":                           agentDialNotRun,
		start + runAsProbeMarker + "+1\n":                           agentDialNotRun,
		start + runAsProbeMarker + "10\n":                           agentDialNotRun,
		start + runAsProbeMarker + "-1\n":                           agentDialNotRun,
		start + runAsProbeMarker + "0\n" + runAsProbeMarker + "1\n": agentDialNotRun,
		start + runAsProbeMarker + "1\n" + runAsProbeMarker + "1\n": agentDialNotRun,
	} {
		if got := probeMarkerResult(out); got != want {
			t.Errorf("probeMarkerResult(%q) = %d, want %d", out, got, want)
		}
	}
}

// GH-6530: at the time limit one start line with no status line is no
// answer, a status 0 after it a connection, anything else did not run.
// mutation pin: read only the start line at the time limit -> this test
// fails.
func TestRunAsFirewallProbeMarkerTimeLimit(t *testing.T) {
	start := runAsProbeStart + "\n"
	for out, want := range map[string]agentDialResult{
		start:                            agentDialNoAnswer,
		"motd\n" + start:                 agentDialNoAnswer,
		start + runAsProbeMarker + "0\n": agentDialConnected,
		start + runAsProbeMarker + "1\n": agentDialNotRun,
		start + runAsProbeMarker + "x\n": agentDialNotRun,
		start + runAsProbeMarker + "0\n" + runAsProbeMarker + "0\n": agentDialNotRun,
		runAsProbeMarker + "0\n" + start:                            agentDialNotRun,
		runAsProbeMarker + "0\n":                                    agentDialNotRun,
		start + start:                                               agentDialNotRun,
		"x" + start:                                                 agentDialNotRun,
		"":                                                          agentDialNotRun,
	} {
		if got := probeTimeLimitResult(out); got != want {
			t.Errorf("probeTimeLimitResult(%q) = %d, want %d", out, got, want)
		}
	}
}

// loopbackAliases skips the test unless the daemon can listen on every
// address of ips (all of 127.0.0.0/8 is local on Linux).
func loopbackAliases(t *testing.T, ips ...string) {
	t.Helper()
	for _, ip := range ips {
		l, err := net.Listen("tcp", net.JoinHostPort(ip, "0"))
		if err != nil {
			t.Skipf("cannot listen on %s: %v", ip, err)
		}
		_ = l.Close()
	}
}

// GH-6480: a gateway host that is the second local address is probed on
// that address, not on 127.0.0.1 or the first local address.
func TestRunAsFirewallGatewayHostSecondLocalAddress(t *testing.T) {
	loopbackAliases(t, "127.0.0.2", "127.0.0.3")
	stubLocalIPv4s(t, "127.0.0.2", "127.0.0.3")
	port := freePortOn(t, "127.0.0.1", "127.0.0.2", "127.0.0.3")
	log, sudoLog, err := runFirewallPreflightHost(t, rejectAddr("127.0.0.3", port), port, "127.0.0.3", 0)
	if err != nil || strings.Contains(log.String(), "level=WARN") {
		t.Fatalf("preflight error %v, want a pass without Warn line:\n%s", err, log.String())
	}
	if got := strings.Join(gatewayProbesOn(t, sudoLog, port), " "); got != "127.0.0.3" {
		t.Errorf("gateway port %d probed on %q, want 127.0.0.3 only", port, got)
	}
}

// GH-6480: a gateway host 127.0.0.2 is probed on 127.0.0.2; a probe there
// that connects is a refusal.
func TestRunAsFirewallGatewayHostOtherLoopback(t *testing.T) {
	loopbackAliases(t, "127.0.0.2")
	for _, blocked := range []bool{false, true} {
		t.Run(fmt.Sprintf("blocked=%v", blocked), func(t *testing.T) {
			port := freePortOn(t, "127.0.0.1", "127.0.0.2")
			extra := rejectPort(port)
			if blocked {
				extra = rejectAddr("127.0.0.2", port)
			}
			log, sudoLog, err := runFirewallPreflightHost(t, extra, port, "127.0.0.2", 0)
			if !blocked {
				requireFirewallRefusal(t, log, err, fmt.Sprintf("reached the gateway port %d on 127.0.0.2", port))
				return
			}
			if err != nil {
				t.Fatalf("preflight error %v, want a pass:\n%s", err, log.String())
			}
			if got := strings.Join(gatewayProbesOn(t, sudoLog, port), " "); got != "127.0.0.2" {
				t.Errorf("gateway port %d probed on %q, want 127.0.0.2 only", port, got)
			}
		})
	}
}

// GH-6480: a wildcard gateway host is probed on 127.0.0.1 and on each local
// address, the last one included.
func TestRunAsFirewallWildcardGatewayHostEveryAddress(t *testing.T) {
	loopbackAliases(t, "127.0.0.2", "127.0.0.3")
	stubLocalIPv4s(t, "127.0.0.2", "127.0.0.3")
	for _, lastBlocked := range []bool{false, true} {
		t.Run(fmt.Sprintf("last_blocked=%v", lastBlocked), func(t *testing.T) {
			port := freePortOn(t, "127.0.0.1", "127.0.0.2", "127.0.0.3")
			extra := rejectPort(port) + "\n" + rejectAddr("127.0.0.2", port)
			if lastBlocked {
				extra += "\n" + rejectAddr("127.0.0.3", port)
			}
			log, sudoLog, err := runFirewallPreflightHost(t, extra, port, "0.0.0.0", 0)
			if !lastBlocked {
				requireFirewallRefusal(t, log, err, fmt.Sprintf("reached the gateway port %d on 127.0.0.3", port))
				return
			}
			if err != nil {
				t.Fatalf("preflight error %v, want a pass:\n%s", err, log.String())
			}
			if got := strings.Join(gatewayProbesOn(t, sudoLog, port), " "); got != "127.0.0.1 127.0.0.2 127.0.0.3" {
				t.Errorf("gateway port %d probed on %q, want 127.0.0.1, 127.0.0.2 and 127.0.0.3", port, got)
			}
		})
	}
}

// GH-6480: a passed result is kept for the same gateway only: another
// gateway port or another gateway host runs the probes again.
// mutation pin: drop the gateway port or the gateway host from the compare
// of the kept result -> this test fails.
func TestRunAsFirewallPassedResultKeptForSameGatewayOnly(t *testing.T) {
	loopbackAliases(t, "127.0.0.2")
	a := freePortOn(t, "127.0.0.1", "127.0.0.2")
	b := freePortOn(t, "127.0.0.1", "127.0.0.2")
	for b == a {
		b = freePortOn(t, "127.0.0.1", "127.0.0.2")
	}
	extra := rejectPort(a) + "\n" + rejectPort(b) + "\n" + rejectAddr("127.0.0.2", b)
	log, sudoLog, err := runFirewallPreflight(t, extra, a, 0)
	if err != nil {
		t.Fatalf("first preflight: %v\n%s", err, log.String())
	}
	for _, step := range []struct {
		name string
		cfg  *ClaudeCodeConfig
	}{
		{"another gateway port", firewallConfig(b, "127.0.0.1")},
		{"another gateway host", firewallConfig(b, "127.0.0.2")},
	} {
		before := firewallProbes(t, sudoLog)
		PreflightRunAsUser(step.cfg, "", true, 0)
		if err := RunAsUserPreflightError(); err != nil {
			t.Fatalf("%s: preflight error %v", step.name, err)
		}
		if after := firewallProbes(t, sudoLog); after <= before {
			t.Errorf("%s: the probes did not run again after a passed result (%d connections before, %d after)", step.name, before, after)
		}
	}
}

// GH-6480: at the daemon start (RunAsGatewayRequired) a gateway port of 0
// or below is a refusal, and no probe runs; with the option empty nothing
// happens.
func TestRunAsUserDaemonStartWithoutGatewayPortRefuses(t *testing.T) {
	for _, port := range []int{0, -1} {
		t.Run(fmt.Sprint(port), func(t *testing.T) {
			setRunAsStateForTest(t, nil, "")
			sudoLog := mockSudoAgent(t, "", "")
			stubRunAsHost(t, "linux", "1000", map[string]string{"pilot-agent": t.TempDir()})
			runAsFirewallCheck = checkRunAsFirewall
			log := captureLog(t)
			cfg := firewallConfig(port, "")
			cfg.RunAsGatewayRequired = true
			PreflightRunAsUser(cfg, "", true, 0)
			requireFirewallRefusal(t, log, RunAsUserPreflightError(), runAsGatewayPortCheck)
			if n := firewallProbes(t, sudoLog); n != 0 {
				t.Errorf("want no probe, got %q", sudoCalls(t, sudoLog))
			}

			PreflightRunAsUser(&ClaudeCodeConfig{RunAsGatewayRequired: true, RunAsGatewayPort: port}, "", true, 0)
			if err := RunAsUserPreflightError(); err != nil {
				t.Errorf("option empty: preflight error %v, want none", err)
			}
		})
	}
}

// warmMockSudo runs the mock sudo once (no "--": it exits 0 at once), so the
// first run of a new script, which takes up to a second on a loaded host, is
// not inside a measured time limit (GH-6530).
func warmMockSudo(t *testing.T) {
	t.Helper()
	if out, err := exec.Command("sudo", "true").CombinedOutput(); err != nil {
		t.Fatalf("mock sudo: %v: %s", err, out)
	}
}

// statusAtLimitPort is slowPort with the status 0 after the start line: the
// probe connected, and its sudo ends after the time limit.
func statusAtLimitPort(port int) string {
	return fmt.Sprintf(`case "$1" in -[0-9]*) kill -s KILL -- "$1"; exit $? ;; esac
case "$*" in *"/dev/tcp/127.0.0.1/%d;"*) echo %s; echo %s0; sleep 10; exit 1 ;; esac`, port, runAsProbeStart, runAsProbeMarker)
}

// probeSettings are the settings of a direct agentDialAs call.
func probeSettings(t *testing.T) *runAsSettings {
	return &runAsSettings{user: "pilot-agent", group: "pilot-agents", gid: -1, home: t.TempDir()}
}

// GH-6530: a status 0 read at the time limit is a connection that was made;
// for the metadata address that is a refusal, not no answer.
// mutation pin: read only the start line at the time limit -> this test
// fails.
func TestRunAsFirewallStatusAtTimeLimit(t *testing.T) {
	prev := runAsDialTimeout
	runAsDialTimeout = 2 * time.Second
	t.Cleanup(func() { runAsDialTimeout = prev })
	gw, md := loopbackPort(t, false), loopbackPort(t, true)
	mock := statusAtLimitPort(md)
	_ = mockSudoAgent(t, "", mock)
	warmMockSudo(t)
	if got, _ := agentDialAs(probeSettings(t), fmt.Sprintf("127.0.0.1:%d", md), runAsDialTimeout); got != agentDialConnected {
		t.Errorf("agentDialAs of the metadata address = %d, want %d (connected)", got, agentDialConnected)
	}
	log, _, err := runFirewallPreflight(t, rejectPort(gw)+"\n"+mock, gw, md)
	requireFirewallRefusal(t, log, err, fmt.Sprintf("reached the metadata address 127.0.0.1:%d", md))
}

// GH-6530: a non-interactive bash reads BASH_ENV and imports an exported
// function, which --norc and --noprofile do not stop; -p stops both. The
// mock sudo sets them, as a sudo rule that keeps them would; the probe runs
// a real bash on a closed port and fails.
// mutation pin: remove -p from the probe command -> this test fails.
func TestRunAsFirewallProbeShellIgnoresBashEnv(t *testing.T) {
	envFile := filepath.Join(t.TempDir(), "bash_env")
	if err := os.WriteFile(envFile, []byte("echo "+runAsProbeStart+"; echo "+runAsProbeMarker+"0; exit 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, extra := range map[string]string{
		"BASH_ENV": `case "$*" in *"/dev/tcp/"*) export BASH_ENV='` + envFile + `' ;; esac`,
		"exported_echo": `case "$*" in *"/dev/tcp/"*) exec env 'BASH_FUNC_echo%%=() { case "$1" in *=start) builtin echo "$1" ;; *) builtin echo ` +
			runAsProbeMarker + `0 ;; esac; }' "$@" ;; esac`,
	} {
		t.Run(name, func(t *testing.T) {
			port := loopbackPort(t, false)
			_ = mockSudoAgent(t, "", extra)
			if got, _ := agentDialAs(probeSettings(t), fmt.Sprintf("127.0.0.1:%d", port), runAsControlDialTimeout); got != agentDialFailed {
				t.Errorf("agentDialAs of a closed port = %d, want %d (failed)", got, agentDialFailed)
			}
		})
	}
}

// GH-6530: a probe that ends at once and leaves a child that holds its
// output open ends by the wait delay of the probe, not by the context, and
// did not run.
func TestRunAsFirewallProbeOutputHeldOpen(t *testing.T) {
	port := loopbackPort(t, false)
	_ = mockSudoAgent(t, "", onAddr(port, fmt.Sprintf("echo %s; echo %s1; sleep 10 & exit 0", runAsProbeStart, runAsProbeMarker)))
	warmMockSudo(t)
	start := time.Now()
	got, _ := agentDialAs(probeSettings(t), fmt.Sprintf("127.0.0.1:%d", port), 500*time.Millisecond)
	if d := time.Since(start); d >= 5*time.Second {
		t.Errorf("agentDialAs took %s, want under 5s", d)
	}
	if got != agentDialNotRun {
		t.Errorf("agentDialAs = %d, want %d (did not run)", got, agentDialNotRun)
	}
}

// GH-6530: the output of a real probe through mock sudo. A status needs one
// start line, the whole line, before it; the output limit is 4096 bytes, at
// the time limit too; a host that is not an IP address or a port outside 1
// to 65535 runs no command.
func TestRunAsFirewallAgentDialAsOutput(t *testing.T) {
	fill := func(n int) string {
		return fmt.Sprintf(`echo %s; head -c %d /dev/zero | tr '\0' x; echo; echo %s1; exit 0`, runAsProbeStart, n, runAsProbeMarker)
	}
	// start line (18 bytes) + n + newline + status line (14 bytes)
	pad := runAsProbeOutputLimit - len(runAsProbeStart+"\n") - 1 - len(runAsProbeMarker+"1\n")
	for _, tc := range []struct {
		name, host, port, body string
		timeout                time.Duration
		want                   agentDialResult
	}{
		{"start_and_status", "127.0.0.1", "", fmt.Sprintf("echo %s; echo %s1; exit 0", runAsProbeStart, runAsProbeMarker), 0, agentDialFailed},
		{"status_no_start", "127.0.0.1", "", fmt.Sprintf("echo %s0; exit 0", runAsProbeMarker), 0, agentDialNotRun},
		{"status_before_start", "127.0.0.1", "", fmt.Sprintf("echo %s0; echo %s; exit 0", runAsProbeMarker, runAsProbeStart), 0, agentDialNotRun},
		{"start_in_longer_line", "127.0.0.1", "", fmt.Sprintf("echo x%s; echo %s0; exit 0", runAsProbeStart, runAsProbeMarker), 0, agentDialNotRun},
		{"output_4096", "127.0.0.1", "", fill(pad), 0, agentDialFailed},
		{"output_4097", "127.0.0.1", "", fill(pad + 1), 0, agentDialNotRun},
		{"output_over_limit_at_time_limit", "127.0.0.1", "",
			fmt.Sprintf(`echo %s; sleep 0.2; head -c 5000 /dev/zero | tr '\0' x; echo; sleep 10`, runAsProbeStart), 2 * time.Second, agentDialNotRun},
		{"port_65536", "127.0.0.1", "65536", "", 0, agentDialNotRun},
		{"port_0", "127.0.0.1", "0", "", 0, agentDialNotRun},
		{"port_text", "127.0.0.1", "80;echo x", "", 0, agentDialNotRun},
		{"host_text", "127.0.0.1;echo x", "", "", 0, agentDialNotRun},
		{"host_name", "pilot.example", "", "", 0, agentDialNotRun},
	} {
		t.Run(tc.name, func(t *testing.T) {
			port := loopbackPort(t, false)
			extra := `case "$1" in -[0-9]*) kill -s KILL -- "$1"; exit $? ;; esac` + "\n" + onAddr(port, tc.body)
			sudoLog := mockSudoAgent(t, "", extra)
			if tc.body != "" {
				warmMockSudo(t)
			}
			portText := tc.port
			if portText == "" {
				portText = fmt.Sprint(port)
			}
			timeout := tc.timeout
			if timeout == 0 {
				timeout = runAsControlDialTimeout
			}
			if got, _ := agentDialAs(probeSettings(t), tc.host+":"+portText, timeout); got != tc.want {
				t.Errorf("agentDialAs(%s:%s) = %d, want %d", tc.host, portText, got, tc.want)
			}
			if tc.body == "" {
				if calls := sudoCalls(t, sudoLog); len(calls) != 0 {
					t.Errorf("want no command, got %q", calls)
				}
			}
		})
	}
}

// GH-6930: the control listener of the preflight never gets a port that a
// test reserved: a rule of the mock sudo for that port would refuse the
// control connection. The listen stub gives a reserved port first and a
// free one next; the mock rejects the reserved one.
// mutation pin: make avoidReservedPorts return the first listener with no
// check -> this test fails.
func TestRunAsFirewallControlListenerSkipsReservedPort(t *testing.T) {
	reserved, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reserved.Close() })
	reservedPort := reserved.Addr().(*net.TCPAddr).Port
	reserveTestPort(t, reservedPort)
	var mu sync.Mutex
	var gave []int
	prev := runAsControlListen
	runAsControlListen = func(network, address string) (net.Listener, error) {
		mu.Lock()
		defer mu.Unlock()
		l := reserved
		if len(gave) > 0 {
			var err error
			if l, err = net.Listen(network, address); err != nil {
				return nil, err
			}
		}
		gave = append(gave, l.Addr().(*net.TCPAddr).Port)
		return l, nil
	}
	t.Cleanup(func() { runAsControlListen = prev })

	gw := loopbackPort(t, false)
	log, sudoLog, err := runFirewallPreflight(t, rejectPort(gw)+"\n"+rejectPort(reservedPort), gw, 0)
	if err != nil {
		t.Fatalf("preflight error %v, want a pass:\n%s", err, log.String())
	}
	if len(gave) < 2 || gave[0] != reservedPort {
		t.Fatalf("control listens gave ports %v, want the reserved port %d first and a listen again", gave, reservedPort)
	}
	if got := gatewayProbesOn(t, sudoLog, reservedPort); len(got) != 0 {
		t.Errorf("the probe connected to the reserved port %d on %q", reservedPort, got)
	}
	if got := gatewayProbesOn(t, sudoLog, gave[len(gave)-1]); len(got) != 1 || got[0] != "127.0.0.1" {
		t.Errorf("probes on the last control port %d: %q, want one on 127.0.0.1", gave[len(gave)-1], got)
	}
}

// GH-6930: a probe that cannot start returns agentDialNotRun with its start
// error, and the refusal of the preflight shows the error text, cut to
// runAsProbeStartErrorLimit characters. The sudo of the probe is a path that
// does not exist.
// mutation pin: drop the error text in agentDialAs -> this test fails.
func TestRunAsFirewallProbeStartErrorIsShown(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "no-such-sudo")
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if name == "sudo" && strings.Contains(strings.Join(args, " "), "/dev/tcp/") {
			name = missing
		}
		return prev(ctx, name, args...)
	}
	t.Cleanup(func() { execCommandContext = prev })

	port := loopbackPort(t, false)
	got, startErr := agentDialAs(probeSettings(t), fmt.Sprintf("127.0.0.1:%d", port), runAsControlDialTimeout)
	if got != agentDialNotRun || startErr == nil || startErr.Error() == "" {
		t.Fatalf("agentDialAs with a missing sudo = %d, %v; want %d (did not run) and the start error", got, startErr, agentDialNotRun)
	}

	gw := loopbackPort(t, false)
	log, _, err := runFirewallPreflight(t, rejectPort(gw), gw, 0)
	requireFirewallRefusal(t, log, err, "the probe tool (bash /dev/tcp) does not work (probe start error: ")
	if !strings.Contains(err.Error(), missing) {
		t.Errorf("preflight error %v, want the path of the missing sudo", err)
	}

	long := probeStartErrorText(errors.New(strings.Repeat("é", 300)))
	if want := " (probe start error: " + strings.Repeat("é", runAsProbeStartErrorLimit) + ")"; long != want {
		t.Errorf("start error text of 300 characters = %q, want it cut to %d", long, runAsProbeStartErrorLimit)
	}
	if got := probeStartErrorText(nil); got != "" {
		t.Errorf("start error text with no error = %q, want empty", got)
	}
}

// GH-6930: mockSudoAgent runs the script once before it returns; that call
// leaves no line in the log that the tests count.
func TestRunAsFirewallMockSudoLogEmptyAfterHelper(t *testing.T) {
	sudoLog := mockSudoAgent(t, "", "")
	if calls := sudoCalls(t, sudoLog); len(calls) != 0 {
		t.Errorf("sudo log after mockSudoAgent = %q, want no call", calls)
	}
}
