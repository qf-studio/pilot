package executor

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// GH-6829: with RunAsGatewayLiveListenerOK (the pen test harness next to a
// running daemon) a gateway port held by a listener of another process is
// probed on that listener. The listener of the test stands for the gateway
// of the running daemon.

// liveFirewallConfig is firewallConfig on 127.0.0.1 with
// RunAsGatewayLiveListenerOK set to liveOK.
func liveFirewallConfig(port int, liveOK bool) *ClaudeCodeConfig {
	cfg := firewallConfig(port, "127.0.0.1")
	cfg.RunAsGatewayLiveListenerOK = liveOK
	return cfg
}

// stubGatewayDial makes the agent-user connection to gwAddr end with result;
// the control and metadata connections still run through mock sudo. It
// returns the addresses dialed to gwAddr.
func stubGatewayDial(t *testing.T, gwAddr string, result agentDialResult) *[]string {
	t.Helper()
	var mu sync.Mutex
	var dialed []string
	prev := runAsAgentDial
	runAsAgentDial = func(s *runAsSettings, addr string, timeout time.Duration) (agentDialResult, error) {
		if addr == gwAddr {
			mu.Lock()
			dialed = append(dialed, addr)
			mu.Unlock()
			return result, nil
		}
		return agentDialAs(s, addr, timeout)
	}
	t.Cleanup(func() { runAsAgentDial = prev })
	return &dialed
}

// stubDaemonDial replaces the connection of the daemon user to the live
// listener with one that returns ok; it returns the addresses dialed.
func stubDaemonDial(t *testing.T, ok bool) *[]string {
	t.Helper()
	var dialed []string
	prev := runAsDaemonDial
	runAsDaemonDial = func(addr string, timeout time.Duration) bool {
		dialed = append(dialed, addr)
		return ok
	}
	t.Cleanup(func() { runAsDaemonDial = prev })
	return &dialed
}

func TestRunAsFirewallLiveListenerRejectedPasses(t *testing.T) {
	port := loopbackPort(t, true)
	gwAddr := fmt.Sprintf("127.0.0.1:%d", port)
	dialed := stubGatewayDial(t, gwAddr, agentDialFailed)

	log, _, err := runFirewallPreflightConfig(t, "", liveFirewallConfig(port, true), 0)
	if err != nil || strings.Contains(log.String(), "level=ERROR") {
		t.Fatalf("preflight error %v, want a pass on the live listener:\n%s", err, log.String())
	}
	if len(*dialed) != 1 {
		t.Errorf("agent-user connections to %s: %d, want 1", gwAddr, len(*dialed))
	}
	if !RunAsGatewayLiveListenerUsed() {
		t.Error("RunAsGatewayLiveListenerUsed() = false, want true: the probe used the live listener")
	}
	if !strings.Contains(log.String(), "probed on the live listener") {
		t.Errorf("want an Info line naming the live listener, got:\n%s", log.String())
	}
}

func TestRunAsFirewallLiveListenerReachedRefuses(t *testing.T) {
	port := loopbackPort(t, true)
	stubGatewayDial(t, fmt.Sprintf("127.0.0.1:%d", port), agentDialConnected)

	log, _, err := runFirewallPreflightConfig(t, "", liveFirewallConfig(port, true), 0)
	requireFirewallRefusal(t, log, err, fmt.Sprintf("firewall: the agent user reached the gateway port %d on 127.0.0.1", port))
	if RunAsGatewayLiveListenerUsed() {
		t.Error("RunAsGatewayLiveListenerUsed() = true after a refusal")
	}
}

// Without the value a held port is the refusal of today, with its text.
func TestRunAsFirewallLiveListenerNotAcceptedRefuses(t *testing.T) {
	port := loopbackPort(t, true)
	daemon := stubDaemonDial(t, true)

	log, _, err := runFirewallPreflightConfig(t, rejectPort(port), liveFirewallConfig(port, false), 0)
	want := fmt.Sprintf("run_as_user preflight failed: firewall probe: the daemon cannot listen on the gateway port %d on 127.0.0.1", port)
	if err == nil || err.Error() != want {
		t.Fatalf("preflight error = %v, want %q", err, want)
	}
	requireFirewallRefusal(t, log, err, want[len("run_as_user preflight failed: "):])
	if len(*daemon) != 0 {
		t.Errorf("the daemon user dialed %q, want no connection without the value", *daemon)
	}
}

// mutation pin: drop the connection of the daemon user -> a port in use with
// no listener that answers passes and this test fails.
func TestRunAsFirewallLiveListenerNoAnswerRefuses(t *testing.T) {
	port := loopbackPort(t, true)
	daemon := stubDaemonDial(t, false)
	dialed := stubGatewayDial(t, fmt.Sprintf("127.0.0.1:%d", port), agentDialFailed)

	log, _, err := runFirewallPreflightConfig(t, "", liveFirewallConfig(port, true), 0)
	requireFirewallRefusal(t, log, err, fmt.Sprintf(
		"firewall probe: the gateway port %d on 127.0.0.1 is in use and no listener answered a connection of the daemon user within %s", port, runAsDialTimeout))
	if want := fmt.Sprintf("127.0.0.1:%d", port); len(*daemon) != 1 || (*daemon)[0] != want {
		t.Errorf("the daemon user dialed %q, want %s once", *daemon, want)
	}
	if len(*dialed) != 0 {
		t.Errorf("the agent user dialed the gateway port %d times after no listener answered, want 0", len(*dialed))
	}
}

// Every listen error other than "address already in use" stays a refusal
// with the value set: an address that is not local.
func TestRunAsFirewallLiveListenerOtherListenErrorRefuses(t *testing.T) {
	port := loopbackPort(t, false)
	daemon := stubDaemonDial(t, true)
	cfg := firewallConfig(port, "192.0.2.1")
	cfg.RunAsGatewayLiveListenerOK = true

	log, _, err := runFirewallPreflightConfig(t, "", cfg, 0)
	requireFirewallRefusal(t, log, err, fmt.Sprintf("firewall probe: the daemon cannot listen on the gateway port %d on 192.0.2.1", port))
	if len(*daemon) != 0 {
		t.Errorf("the daemon user dialed %q, want no connection for a listen error other than address in use", *daemon)
	}
}

// mutation pin: drop RunAsGatewayLiveListenerOK from the compare of the kept
// result -> this test fails.
func TestRunAsFirewallPassedResultKeptForSameLiveListenerOnly(t *testing.T) {
	port := loopbackPort(t, false)
	log, sudoLog, err := runFirewallPreflightConfig(t, rejectPort(port), liveFirewallConfig(port, false), 0)
	if err != nil {
		t.Fatalf("first preflight: %v\n%s", err, log.String())
	}
	for _, liveOK := range []bool{true, false} {
		before := firewallProbes(t, sudoLog)
		PreflightRunAsUser(liveFirewallConfig(port, liveOK), "", true, 0)
		if err := RunAsUserPreflightError(); err != nil {
			t.Fatalf("live listener ok %v: preflight error %v", liveOK, err)
		}
		if after := firewallProbes(t, sudoLog); after <= before {
			t.Errorf("live listener ok %v: the probes did not run again after a passed result with the other value (%d connections before, %d after)", liveOK, before, after)
		}
	}
	before := firewallProbes(t, sudoLog)
	PreflightRunAsUser(liveFirewallConfig(port, false), "", true, 0)
	if err := RunAsUserPreflightError(); err != nil || firewallProbes(t, sudoLog) != before {
		t.Errorf("same value: error %v, %d connections (want %d): a passed result is kept", err, firewallProbes(t, sudoLog), before)
	}
}
