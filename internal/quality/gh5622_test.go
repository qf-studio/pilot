package quality

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// GH-5622: a tenant box without `make` must not fail every gate of a repo that
// has a Makefile, and a missing runner (exit 127) must fail fast and distinctly.

func writeProjectFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	return dir
}

func newTestRunnerWithLog(cfg *Config, dir string, makeOnPath bool) (*Runner, *bytes.Buffer) {
	r := NewRunner(cfg, dir)
	var buf bytes.Buffer
	r.log = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	r.lookPath = func(name string) (string, error) {
		if name == "make" && makeOnPath {
			return "/usr/bin/make", nil
		}
		return "", errors.New("not found")
	}
	return r, &buf
}

func TestResolveCommand_MakeFallback(t *testing.T) {
	goMakefile := map[string]string{
		"go.mod":   "module example.com/x\n\ngo 1.21\n",
		"Makefile": "build:\n\tgo build ./...\n\ntest:\n\tgo test ./...\n",
	}

	tests := []struct {
		name       string
		files      map[string]string
		gate       *Gate
		makeOnPath bool
		want       string
		wantWarn   bool
	}{
		{"make on PATH keeps make test", goMakefile, &Gate{Name: "test", Type: GateTest, Command: "make test"}, true, "make test", false},
		{"no make falls back to go test", goMakefile, &Gate{Name: "test", Type: GateTest, Command: "make test"}, false, "go test ./...", true},
		{"no make falls back to go build", goMakefile, &Gate{Name: "build", Type: GateBuild, Command: "make build"}, false, "go build ./...", true},
		{"make with flags still falls back", goMakefile, &Gate{Name: "test", Type: GateTest, Command: "make -j4 test"}, false, "go test ./...", true},
		{"non-make command untouched", goMakefile, &Gate{Name: "test", Type: GateTest, Command: "go test -race ./..."}, false, "go test -race ./...", false},
		{"lint has no native equivalent", goMakefile, &Gate{Name: "lint", Type: GateLint, Command: "make lint"}, false, "make lint", false},
		{"no detectable toolchain keeps make", map[string]string{"Makefile": "test:\n\ttrue\n"}, &Gate{Name: "test", Type: GateTest, Command: "make test"}, false, "make test", false},
		{"absent target with make on PATH falls back to make test", map[string]string{"Makefile": "test:\n\ttrue\n"}, &Gate{Name: "test", Type: GateTest, Command: "make test-changed"}, true, "make test", true},
		{"absent target keeps flags", map[string]string{"Makefile": "test:\n\ttrue\n"}, &Gate{Name: "test", Type: GateTest, Command: "make -j4 test-changed"}, true, "make -j4 test", true},
		{"present target unchanged", map[string]string{"Makefile": "test-changed:\n\ttrue\n"}, &Gate{Name: "test", Type: GateTest, Command: "make test-changed"}, true, "make test-changed", false},
		{
			"node project falls back to npm test",
			map[string]string{"package.json": "{}", "Makefile": "test:\n\tnpm test\n"},
			&Gate{Name: "test", Type: GateTest, Command: "make test"}, false, "npm test", true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeProjectFiles(t, tt.files)
			r, buf := newTestRunnerWithLog(&Config{Enabled: true}, dir, tt.makeOnPath)

			if got := r.resolveCommand(tt.gate); got != tt.want {
				t.Errorf("resolveCommand() = %q, want %q", got, tt.want)
			}
			if gotWarn := strings.Contains(buf.String(), "level=WARN"); gotWarn != tt.wantWarn {
				t.Errorf("WARN logged = %v, want %v; log:\n%s", gotWarn, tt.wantWarn, buf.String())
			}
		})
	}
}

func TestResolveCommand_MissingMakeTarget(t *testing.T) {
	goMod := "module example.com/x\n\ngo 1.21\n"
	tests := []struct {
		name  string
		files map[string]string
		gate  *Gate
		want  string
	}{
		{"no test target falls to native", map[string]string{"go.mod": goMod, "Makefile": "build:\n\ttrue\n"}, &Gate{Name: "test", Type: GateTest, Command: "make test-changed"}, "go test ./..."},
		{"build gate uses make build", map[string]string{"Makefile": "build:\n\ttrue\n"}, &Gate{Name: "build", Type: GateBuild, Command: "make build-changed"}, "make build"},
		{"NAME=value word kept", map[string]string{"Makefile": "test:\n\ttrue\n"}, &Gate{Name: "test", Type: GateTest, Command: "make CI=1 -j4 test-changed"}, "make CI=1 -j4 test"},
		{"lint gate without lint target unchanged", map[string]string{"go.mod": goMod, "Makefile": "test:\n\ttrue\n"}, &Gate{Name: "lint", Type: GateLint, Command: "make lint-changed"}, "make lint-changed"},
		{"bare make unchanged", map[string]string{"go.mod": goMod, "Makefile": "test:\n\ttrue\n"}, &Gate{Name: "test", Type: GateTest, Command: "make"}, "make"},
		{"flags only unchanged", map[string]string{"go.mod": goMod, "Makefile": "test:\n\ttrue\n"}, &Gate{Name: "test", Type: GateTest, Command: "make -j4 FOO=1"}, "make -j4 FOO=1"},
		{"missing Makefile unchanged", map[string]string{"go.mod": goMod}, &Gate{Name: "test", Type: GateTest, Command: "make test-changed"}, "make test-changed"},
		{"include line keeps command", map[string]string{"go.mod": goMod, "Makefile": "include rules.mk\ntest:\n\ttrue\n"}, &Gate{Name: "test", Type: GateTest, Command: "make test-changed"}, "make test-changed"},
		{"non-make prefix unchanged", map[string]string{"go.mod": goMod, "Makefile": "test:\n\ttrue\n"}, &Gate{Name: "test", Type: GateTest, Command: "cd x && make test-changed"}, "cd x && make test-changed"},
		{"-f with separate value unchanged", map[string]string{"go.mod": goMod, "Makefile": "test:\n\ttrue\n"}, &Gate{Name: "test", Type: GateTest, Command: "make -f ci.mk test-changed"}, "make -f ci.mk test-changed"},
		{"-C with separate value unchanged", map[string]string{"go.mod": goMod, "Makefile": "test:\n\ttrue\n"}, &Gate{Name: "test", Type: GateTest, Command: "make -C sub test-changed"}, "make -C sub test-changed"},
		{"-j with separate value unchanged", map[string]string{"go.mod": goMod, "Makefile": "test:\n\ttrue\n"}, &Gate{Name: "test", Type: GateTest, Command: "make -j 4 test-changed"}, "make -j 4 test-changed"},
		{"--jobs with separate value unchanged", map[string]string{"go.mod": goMod, "Makefile": "test:\n\ttrue\n"}, &Gate{Name: "test", Type: GateTest, Command: "make --jobs 4 test-changed"}, "make --jobs 4 test-changed"},
		{"--directory= unchanged", map[string]string{"go.mod": goMod, "Makefile": "test:\n\ttrue\n"}, &Gate{Name: "test", Type: GateTest, Command: "make --directory=sub test-changed"}, "make --directory=sub test-changed"},
		{"-j4 still substituted", map[string]string{"go.mod": goMod, "Makefile": "test:\n\ttrue\n"}, &Gate{Name: "test", Type: GateTest, Command: "make -j4 test-changed"}, "make -j4 test"},
		{"no fallback at all keeps command", map[string]string{"Makefile": "other:\n\ttrue\n"}, &Gate{Name: "test", Type: GateTest, Command: "make test-changed"}, "make test-changed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeProjectFiles(t, tt.files)
			r, _ := newTestRunnerWithLog(&Config{Enabled: true}, dir, true)
			if got := r.resolveCommand(tt.gate); got != tt.want {
				t.Errorf("resolveCommand() = %q, want %q", got, tt.want)
			}
		})
	}

	t.Run("warns once with fields", func(t *testing.T) {
		dir := writeProjectFiles(t, map[string]string{"Makefile": "test:\n\ttrue\n"})
		r, buf := newTestRunnerWithLog(&Config{Enabled: true}, dir, true)
		gate := &Gate{Name: "test", Type: GateTest, Command: "make test-changed"}
		for i := 0; i < 2; i++ {
			if got := r.resolveCommand(gate); got != "make test" {
				t.Fatalf("resolveCommand() = %q", got)
			}
		}
		log := buf.String()
		if n := strings.Count(log, "level=WARN"); n != 1 {
			t.Errorf("WARN logged %d times, want 1; log:\n%s", n, log)
		}
		for _, want := range []string{"configured make target absent", "gate=test", "configured_command=", "fallback_command=", "target=test-changed"} {
			if !strings.Contains(log, want) {
				t.Errorf("log missing %q:\n%s", want, log)
			}
		}
	})
}

func TestResolveCommand_WarnsOncePerGate(t *testing.T) {
	dir := writeProjectFiles(t, map[string]string{
		"go.mod":   "module example.com/x\n\ngo 1.21\n",
		"Makefile": "test:\n\tgo test ./...\n",
	})
	r, buf := newTestRunnerWithLog(&Config{Enabled: true}, dir, false)
	gate := &Gate{Name: "test", Type: GateTest, Command: "make test"}

	for i := 0; i < 3; i++ {
		if got := r.resolveCommand(gate); got != "go test ./..." {
			t.Fatalf("resolveCommand() = %q", got)
		}
	}
	if n := strings.Count(buf.String(), "level=WARN"); n != 1 {
		t.Errorf("WARN logged %d times, want 1; log:\n%s", n, buf.String())
	}
	if gate.Command != "make test" {
		t.Errorf("shared gate config mutated: %q", gate.Command)
	}
}

func TestRunGate_FallbackPassesWithoutMake(t *testing.T) {
	dir := writeProjectFiles(t, map[string]string{
		"go.mod":    "module example.com/x\n\ngo 1.21\n",
		"x.go":      "package x\n",
		"x_test.go": "package x\n\nimport \"testing\"\n\nfunc TestX(t *testing.T) {}\n",
		"Makefile":  "build:\n\tgo build ./...\n\ntest:\n\tgo test ./...\n",
	})
	cfg := &Config{Enabled: true, Gates: []*Gate{
		{Name: "build", Type: GateBuild, Command: "make build", Required: true, Timeout: time.Minute},
		{Name: "test", Type: GateTest, Command: "make test", Required: true, Timeout: time.Minute},
	}}
	r, _ := newTestRunnerWithLog(cfg, dir, false)

	results, err := r.RunAll(context.Background(), "GH-5622")
	if err != nil {
		t.Fatalf("RunAll: %v", err)
	}
	if !results.AllPassed {
		for _, res := range results.Results {
			t.Logf("%s: status=%s cmd=%q exit=%d err=%s out=%s", res.GateName, res.Status, res.Command, res.ExitCode, res.Error, res.Output)
		}
		t.Fatal("expected gates to pass via native fallback")
	}
	if got := results.Results[1].Command; got != "go test ./..." {
		t.Errorf("test gate ran %q, want go test ./...", got)
	}
}

func TestRunGate_Exit127IsRunnerMissingAndNotRetried(t *testing.T) {
	dir := t.TempDir()
	counter := filepath.Join(dir, "count")
	cfg := &Config{Enabled: true, Gates: []*Gate{{
		Name:       "test",
		Type:       GateCustom,
		Command:    "echo x >> " + counter + "; exit 127",
		Required:   true,
		Timeout:    time.Minute,
		MaxRetries: 2,
		RetryDelay: 10 * time.Second, // would dominate the runtime if a retry happened
	}}}
	r, _ := newTestRunnerWithLog(cfg, dir, true)

	start := time.Now()
	res := r.runGate(context.Background(), cfg.Gates[0])
	if time.Since(start) > 5*time.Second {
		t.Error("gate waited out a retry delay on exit 127")
	}

	if res.Status != StatusFailed {
		t.Errorf("status = %s, want failed", res.Status)
	}
	if !errors.Is(res.Err, ErrGateRunnerMissing) || !res.RunnerMissing() {
		t.Errorf("Err = %v, want ErrGateRunnerMissing", res.Err)
	}
	if res.RetryCount != 0 {
		t.Errorf("RetryCount = %d, want 0", res.RetryCount)
	}
	if res.ExitCode != 127 {
		t.Errorf("ExitCode = %d, want 127", res.ExitCode)
	}
	if !strings.Contains(res.Error, cfg.Gates[0].Command) || !strings.Contains(res.Error, "127") {
		t.Errorf("Error %q should name the command and exit code", res.Error)
	}
	data, err := os.ReadFile(counter)
	if err != nil {
		t.Fatalf("read counter: %v", err)
	}
	if n := strings.Count(string(data), "x"); n != 1 {
		t.Errorf("command ran %d times, want 1", n)
	}
}

func TestRunGate_NoRuleToMakeTargetIsRunnerMissingAndNotRetried(t *testing.T) {
	tests := []struct {
		name   string
		stderr string
	}{
		{"GNU make", "make: *** No rule to make target 'test-changed'.  Stop."},
		{"BSD make", "make: don't know how to make test-changed. Stop in /x"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			counter := filepath.Join(dir, "count")
			cfg := &Config{
				Enabled: true,
				Gates: []*Gate{{
					Name:       "test",
					Type:       GateCustom,
					Command:    "echo x >> " + counter + "; echo \"$MSG\" >&2; exit 2",
					Required:   true,
					Timeout:    time.Minute,
					MaxRetries: 2,
					RetryDelay: 10 * time.Second,
				}},
				OnFailure: FailureConfig{Action: ActionRetry, MaxRetries: 2},
			}
			t.Setenv("MSG", tt.stderr)
			r, _ := newTestRunnerWithLog(cfg, dir, true)

			start := time.Now()
			res := r.runGate(context.Background(), cfg.Gates[0])
			if time.Since(start) > 5*time.Second {
				t.Error("gate waited out a retry delay on a missing make target")
			}
			if res.Status != StatusFailed {
				t.Errorf("status = %s, want failed", res.Status)
			}
			if !errors.Is(res.Err, ErrGateTargetMissing) || !res.RunnerMissing() {
				t.Errorf("Err = %v, want ErrGateTargetMissing", res.Err)
			}
			if !strings.Contains(res.Error, "test-changed") {
				t.Errorf("Error %q should name the target", res.Error)
			}
			if res.RetryCount != 0 {
				t.Errorf("RetryCount = %d, want 0", res.RetryCount)
			}
			data, err := os.ReadFile(counter)
			if err != nil {
				t.Fatalf("read counter: %v", err)
			}
			if n := strings.Count(string(data), "x"); n != 1 {
				t.Errorf("command ran %d times, want 1", n)
			}
			checks := &CheckResults{Results: []*Result{res}}
			if ShouldRetry(cfg, checks, 0) {
				t.Error("ShouldRetry = true, want false")
			}
		})
	}
}

func TestRunGate_NoRuleNeededByStillRetries(t *testing.T) {
	dir := t.TempDir()
	counter := filepath.Join(dir, "count")
	cfg := &Config{
		Enabled: true,
		Gates: []*Gate{{
			Name:       "test",
			Type:       GateCustom,
			Command:    "echo x >> " + counter + "; echo \"$MSG\" >&2; exit 2",
			Required:   true,
			Timeout:    time.Minute,
			MaxRetries: 2,
		}},
		OnFailure: FailureConfig{Action: ActionRetry, MaxRetries: 2},
	}
	t.Setenv("MSG", "make: *** No rule to make target 'foo.c', needed by 'test'.  Stop.")
	r, _ := newTestRunnerWithLog(cfg, dir, true)

	res := r.runGate(context.Background(), cfg.Gates[0])
	if res.RunnerMissing() {
		t.Errorf("missing prerequisite file must be an ordinary failure, got Err = %v", res.Err)
	}
	if res.RetryCount != 2 {
		t.Errorf("RetryCount = %d, want 2", res.RetryCount)
	}
	data, err := os.ReadFile(counter)
	if err != nil {
		t.Fatalf("read counter: %v", err)
	}
	if n := strings.Count(string(data), "x"); n != 3 {
		t.Errorf("command ran %d times, want 3", n)
	}
	if !ShouldRetry(cfg, &CheckResults{Results: []*Result{res}}, 0) {
		t.Error("ShouldRetry = false, want true")
	}
}

func TestRunGate_OrdinaryFailureStillRetries(t *testing.T) {
	dir := t.TempDir()
	cfg := &Config{Enabled: true, Gates: []*Gate{{
		Name: "test", Type: GateCustom, Command: "exit 1", Required: true,
		Timeout: time.Minute, MaxRetries: 1,
	}}}
	r, _ := newTestRunnerWithLog(cfg, dir, true)

	res := r.runGate(context.Background(), cfg.Gates[0])
	if res.RunnerMissing() {
		t.Error("exit 1 must not be classified as runner missing")
	}
	if res.RetryCount != 1 {
		t.Errorf("RetryCount = %d, want 1", res.RetryCount)
	}
}

func TestShouldRetry_RunnerMissing(t *testing.T) {
	missing := &Result{Status: StatusFailed, Err: ErrGateRunnerMissing}
	red := &Result{Status: StatusFailed}
	targetMissing := &Result{Status: StatusFailed, Err: fmt.Errorf("%w: wrapped", ErrGateTargetMissing)}
	passed := &Result{Status: StatusPassed}

	cfg := &Config{
		Gates: []*Gate{
			{Name: "build", Required: true},
			{Name: "test", Required: true},
			{Name: "lint", Required: false},
		},
		OnFailure: FailureConfig{Action: ActionRetry, MaxRetries: 2},
	}

	tests := []struct {
		name    string
		results []*Result
		want    bool
	}{
		{"only missing runner: no retry", []*Result{passed, missing, passed}, false},
		{"only missing make target: no retry", []*Result{passed, targetMissing, passed}, false},
		{"missing make target plus red test: still fixable", []*Result{targetMissing, red, passed}, true},
		{"missing runner plus red test: still fixable", []*Result{missing, red, passed}, true},
		{"red test: retry", []*Result{passed, red, passed}, true},
		{"optional gate missing runner, required red: retry", []*Result{passed, red, missing}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ShouldRetry(cfg, &CheckResults{AllPassed: false, Results: tt.results}, 0)
			if got != tt.want {
				t.Errorf("ShouldRetry() = %v, want %v", got, tt.want)
			}
		})
	}
}

// GH-6924: a gate that cannot run in this environment (exit 126, a make recipe
// command that could not start, a refused docker socket) is its own class,
// fails at the first attempt and is never retried. A bare "Permission denied"
// of a test, exit 127 of the gate itself and make "Error 2" are not in it.
func TestRunGate_GateEnvironmentClass(t *testing.T) {
	longDocker := "Cannot connect: dial unix /var/run/docker.sock: connect: permission denied " + strings.Repeat("x", 200)
	tests := []struct {
		name              string
		output            string
		exitCode          int
		wantEnv           bool
		wantCause         string
		wantRunnerMissing bool
	}{
		{
			name:      "gate command exits 126",
			output:    "sh: ./bin/tool: Permission denied",
			exitCode:  126,
			wantEnv:   true,
			wantCause: "sh: ./bin/tool: Permission denied",
		},
		{
			name:      "make recipe tool permission denied",
			output:    "make: bun: Permission denied\nmake: *** [Makefile:4: build] Error 127",
			exitCode:  2,
			wantEnv:   true,
			wantCause: "make: bun: Permission denied",
		},
		{
			name:      "make recipe tool no such file",
			output:    "make: bunx: No such file or directory",
			exitCode:  2,
			wantEnv:   true,
			wantCause: "make: bunx: No such file or directory",
		},
		{
			name:      "make recipe Error 127",
			output:    "building\nmake: *** [Makefile:4: build] Error 127",
			exitCode:  2,
			wantEnv:   true,
			wantCause: "make: *** [Makefile:4: build] Error 127",
		},
		{
			name:      "sub-make recipe Error 126",
			output:    "make[1]: *** [sub.mk:9: test] Error 126\nmake: *** [Makefile:7: test] Error 2",
			exitCode:  2,
			wantEnv:   true,
			wantCause: "make[1]: *** [sub.mk:9: test] Error 126",
		},
		{
			name:      "docker socket permission denied",
			output:    "=== RUN TestDB\n    db_test.go:12: check host \"unix:///var/run/docker.sock\": docker info: permission denied\n--- FAIL: TestDB",
			exitCode:  2,
			wantEnv:   true,
			wantCause: "db_test.go:12: check host \"unix:///var/run/docker.sock\": docker info: permission denied",
		},
		{
			name:      "docker socket PERMISSION DENIED any case",
			output:    "Got PERMISSION DENIED while trying to connect to the Docker daemon socket at unix:///var/run/Docker.Sock",
			exitCode:  1,
			wantEnv:   true,
			wantCause: "Got PERMISSION DENIED while trying to connect to the Docker daemon socket at unix:///var/run/Docker.Sock",
		},
		{
			name:      "cause cut to 160 characters",
			output:    longDocker,
			exitCode:  1,
			wantEnv:   true,
			wantCause: longDocker[:160],
		},
		{
			name:     "bare Permission denied of a test is not the class",
			output:   "--- FAIL: TestOpen\n    open_test.go:9: open /tmp/x: Permission denied\nFAIL",
			exitCode: 1,
		},
		{
			name:     "make Error 2 is not the class",
			output:   "--- FAIL: TestX\nmake: *** [Makefile:4: build] Error 2",
			exitCode: 2,
		},
		{
			name:              "exit 127 of the gate itself stays runner missing",
			output:            "sh: bun: command not found",
			exitCode:          127,
			wantRunnerMissing: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			counter := filepath.Join(dir, "count")
			cfg := &Config{
				Enabled: true,
				Gates: []*Gate{{
					Name:       "build",
					Type:       GateCustom,
					Command:    "echo x >> " + counter + "; printf '%s\\n' \"$MSG\" >&2; exit " + fmt.Sprint(tt.exitCode),
					Required:   true,
					Timeout:    time.Minute,
					MaxRetries: 2,
				}},
				OnFailure: FailureConfig{Action: ActionRetry, MaxRetries: 2},
			}
			t.Setenv("MSG", tt.output)
			r, _ := newTestRunnerWithLog(cfg, dir, true)

			res := r.runGate(context.Background(), cfg.Gates[0])
			if res.Status != StatusFailed {
				t.Fatalf("status = %s, want failed", res.Status)
			}
			cause, env := res.EnvironmentFailure()
			if env != tt.wantEnv {
				t.Fatalf("EnvironmentFailure = %v (Err = %v), want %v", env, res.Err, tt.wantEnv)
			}
			if env != errors.Is(res.Err, ErrGateEnvironment) {
				t.Errorf("errors.Is(Err, ErrGateEnvironment) = %v, want %v", !env, env)
			}
			if cause != tt.wantCause {
				t.Errorf("cause = %q, want %q", cause, tt.wantCause)
			}
			if res.RunnerMissing() != tt.wantRunnerMissing {
				t.Errorf("RunnerMissing = %v, want %v", res.RunnerMissing(), tt.wantRunnerMissing)
			}
			if !tt.wantEnv {
				return
			}
			if res.Command != cfg.Gates[0].Command || !strings.Contains(res.Error, "cannot run in this environment") {
				t.Errorf("Command = %q, Error = %q: want the gate command and the class", res.Command, res.Error)
			}
			if res.RetryCount != 0 {
				t.Errorf("RetryCount = %d, want 0", res.RetryCount)
			}
			data, err := os.ReadFile(counter)
			if err != nil {
				t.Fatalf("read counter: %v", err)
			}
			if n := strings.Count(string(data), "x"); n != 1 {
				t.Errorf("command ran %d times, want 1", n)
			}
		})
	}
}

func TestShouldRetry_GateEnvironment(t *testing.T) {
	env := &Result{Status: StatusFailed, Err: &GateEnvironmentError{Command: "make build", Cause: "make: bun: Permission denied"}}
	red := &Result{Status: StatusFailed}
	passed := &Result{Status: StatusPassed}
	cfg := &Config{
		Gates:     []*Gate{{Name: "build", Required: true}, {Name: "test", Required: true}},
		OnFailure: FailureConfig{Action: ActionRetry, MaxRetries: 2},
	}
	tests := []struct {
		name    string
		results []*Result
		want    bool
	}{
		{"environment only: no retry", []*Result{env, passed}, false},
		{"environment plus red test: no retry", []*Result{env, red}, false},
		{"red test: retry", []*Result{passed, red}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ShouldRetry(cfg, &CheckResults{Results: tt.results}, 0); got != tt.want {
				t.Errorf("ShouldRetry() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestGateEnvironmentCause_CutByRunes pins GH-6929: the cause is cut to 160
// characters, not bytes, so a multi-byte rune at the cut stays whole.
// mutation pin: clipCause cuts the gate environment cause by bytes -> this test fails
func TestGateEnvironmentCause_CutByRunes(t *testing.T) {
	line := "make: " + strings.Repeat("é", 300) + ": Permission denied"
	cause, ok := gateEnvironmentCause(126, line)
	if !ok {
		t.Fatal("gateEnvironmentCause: not in the class")
	}
	if !utf8.ValidString(cause) {
		t.Fatalf("cause is not valid UTF-8: %q", cause)
	}
	if n := utf8.RuneCountInString(cause); n != gateEnvironmentCauseLen {
		t.Errorf("cause has %d characters, want %d", n, gateEnvironmentCauseLen)
	}
	if want := "make: " + strings.Repeat("é", gateEnvironmentCauseLen-6); cause != want {
		t.Errorf("cause = %q, want %q", cause, want)
	}
	if got := ClipGateEnvironmentCause("short"); got != "short" {
		t.Errorf("ClipGateEnvironmentCause(short) = %q", got)
	}
}

// TestShouldRetry_OptionalGateEnvironment pins GH-6929: an optional gate never
// fails the run, so its environment failure does not take the retry from a
// required gate that failed for code.
// mutation pin: EnvironmentFailed skips no optional gate -> this test fails
func TestShouldRetry_OptionalGateEnvironment(t *testing.T) {
	env := &Result{Status: StatusFailed, Err: &GateEnvironmentError{Command: "make e2e", Cause: "permission denied: docker.sock"}}
	red := &Result{Status: StatusFailed}
	cfg := &Config{
		Gates:     []*Gate{{Name: "test", Required: true}, {Name: "e2e", Required: false}},
		OnFailure: FailureConfig{Action: ActionRetry, MaxRetries: 2},
	}
	results := &CheckResults{Results: []*Result{red, env}}
	if EnvironmentFailed(cfg, results) {
		t.Error("EnvironmentFailed = true for an optional gate, want false")
	}
	if !ShouldRetry(cfg, results, 0) {
		t.Error("ShouldRetry = false: the required code failure lost its retry")
	}
	required := &Config{Gates: []*Gate{{Name: "test", Required: true}, {Name: "e2e", Required: true}}, OnFailure: cfg.OnFailure}
	if !EnvironmentFailed(required, results) || ShouldRetry(required, results, 0) {
		t.Error("a required gate environment failure must end the retries")
	}
}
