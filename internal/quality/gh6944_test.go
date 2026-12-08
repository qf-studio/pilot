package quality

import "testing"

// TestGateEnvironmentCause_DockerNotReachable pins GH-6944: a gate whose tests
// cannot reach Docker (the socket is refused, missing, or has no daemon behind
// it) cannot run in this environment, and the matched line is the cause. A
// passing gate is never in the class, and "no such file or directory" or
// "connection refused" without "docker.sock" stays a code failure. A test line
// that names a file with "docker.sock" in it is in the class: the accepted cost
// of a match by text.
// mutation pin: keep only the "permission denied" case -> this test fails
func TestGateEnvironmentCause_DockerNotReachable(t *testing.T) {
	const (
		noSocket    = "dial unix /var/run/docker.sock: connect: no such file or directory"
		noDaemon    = "Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?"
		refused     = "dial unix /var/run/docker.sock: connect: connection refused"
		goldenFile  = "open testdata/docker.sock.golden: no such file or directory"
		bareNoFile  = "open testdata/x.golden: no such file or directory"
		bareRefused = "dial tcp 127.0.0.1:5432: connect: connection refused"
	)
	tests := []struct {
		name      string
		output    string
		exitCode  int
		wantEnv   bool
		wantCause string
	}{
		{name: "socket missing", output: "=== RUN TestDB\n" + noSocket + "\n--- FAIL: TestDB", exitCode: 1, wantEnv: true, wantCause: noSocket},
		{name: "daemon not running", output: "=== RUN TestDB\n" + noDaemon + "\n--- FAIL: TestDB", exitCode: 1, wantEnv: true, wantCause: noDaemon},
		{name: "connection refused", output: "=== RUN TestDB\n" + refused + "\n--- FAIL: TestDB", exitCode: 2, wantEnv: true, wantCause: refused},
		{name: "daemon not running any case", output: "CANNOT CONNECT TO THE DOCKER DAEMON", exitCode: 1, wantEnv: true, wantCause: "CANNOT CONNECT TO THE DOCKER DAEMON"},
		{name: "socket missing exit 0", output: noSocket, exitCode: 0},
		{name: "daemon not running exit 0", output: noDaemon, exitCode: 0},
		{name: "connection refused exit 0", output: refused, exitCode: 0},
		{name: "golden file named docker.sock is the accepted cost", output: goldenFile, exitCode: 1, wantEnv: true, wantCause: goldenFile},
		{name: "no such file without docker.sock", output: bareNoFile, exitCode: 1},
		{name: "connection refused without docker.sock", output: bareRefused, exitCode: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cause, ok := gateEnvironmentCause(tt.exitCode, tt.output)
			if ok != tt.wantEnv {
				t.Fatalf("gateEnvironmentCause ok = %v (cause %q), want %v", ok, cause, tt.wantEnv)
			}
			if cause != tt.wantCause {
				t.Errorf("cause = %q, want %q", cause, tt.wantCause)
			}
		})
	}
}
