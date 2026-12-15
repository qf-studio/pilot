package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qf-studio/pilot/internal/executor"
)

// navigatorCmdFakeBackend is a bootstrap model: write, when set, is written
// under the working directory of the session; each path of calls gets a Write
// tool_use event.
type navigatorCmdFakeBackend struct {
	calls []string
	write map[string]string
}

func (b *navigatorCmdFakeBackend) Name() string      { return "navigator-cmd-fake" }
func (b *navigatorCmdFakeBackend) IsAvailable() bool { return true }

func (b *navigatorCmdFakeBackend) Execute(_ context.Context, opts executor.ExecuteOptions) (*executor.BackendResult, error) {
	for _, rel := range b.calls {
		if opts.EventHandler != nil {
			opts.EventHandler(executor.BackendEvent{
				Type:      executor.EventTypeToolUse,
				ToolName:  "Write",
				ToolInput: map[string]interface{}{"file_path": filepath.Join(opts.ProjectPath, rel)},
			})
		}
	}
	for rel, content := range b.write {
		full := filepath.Join(opts.ProjectPath, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			return nil, err
		}
	}
	return &executor.BackendResult{Success: true, Output: "done"}, nil
}

// GH-7096: the summary lists only changed files, says "No file changed" for
// none, counts the write calls without effect, and the command ends with exit
// code 1 when the session ran and no file changed.
func TestNavigatorCmd_BootstrapSummaryAndExitCode(t *testing.T) {
	const arch = ".agent/system/architecture.md"
	tests := []struct {
		name     string
		backend  *navigatorCmdFakeBackend
		wantErr  bool
		want     []string
		wantNone []string
	}{
		{
			name:     "a write call whose write fails",
			backend:  &navigatorCmdFakeBackend{calls: []string{".agent/DEVELOPMENT-README.md"}},
			wantErr:  true,
			want:     []string{"No file changed", "1 write calls had no effect"},
			wantNone: []string{"Files written", "DEVELOPMENT-README.md"},
		},
		{
			name:     "one file changed",
			backend:  &navigatorCmdFakeBackend{calls: []string{arch}, write: map[string]string{arch: "# Architecture\n"}},
			want:     []string{"Files written (1):", "  " + arch},
			wantNone: []string{"No file changed", "had no effect"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			project := t.TempDir()
			runner := executor.NewRunnerWithBackend(tc.backend)
			var out bytes.Buffer

			err := runNavigatorBootstrap(context.Background(), runner, project, &out)
			if tc.wantErr {
				if err == nil || exitCodeOf(err) != 1 {
					t.Fatalf("err = %v (exit code %d), want exit code 1", err, exitCodeOf(err))
				}
			} else if err != nil {
				t.Fatalf("err = %v, want nil", err)
			}
			for _, w := range tc.want {
				if !strings.Contains(out.String(), w) {
					t.Errorf("summary lacks %q:\n%s", w, out.String())
				}
			}
			for _, w := range tc.wantNone {
				if strings.Contains(out.String(), w) {
					t.Errorf("summary has %q:\n%s", w, out.String())
				}
			}
		})
	}
}
