//go:build unix

package github

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestFileTokenSource_Pipe: a pipe is refused before the open, which would
// block until a writer comes.
func TestFileTokenSource_Pipe(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token.json")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	type result struct {
		token string
		err   error
	}
	done := make(chan result, 1)
	go func() {
		token, _, err := NewFileTokenSource(path).Read()
		done <- result{token, err}
	}()
	select {
	case r := <-done:
		assertTokenFileError(t, r.token, r.err, path, "not a regular file")
	case <-time.After(5 * time.Second):
		t.Fatal("Read blocks on a pipe")
	}
}
