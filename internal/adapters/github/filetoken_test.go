package github

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/executor/secretpatterns"
)

const fakeFileToken = "test-file-token-0001"

func tokenFileContent(token string, expiresAt time.Time) string {
	return fmt.Sprintf(`{"token":%q,"expires_at":%q}`, token, expiresAt.Format(time.RFC3339))
}

// renameTokenFile replaces path the way the writer does: a new file renamed
// over the old one.
func renameTokenFile(t *testing.T, path, content string) {
	t.Helper()
	next := path + ".next"
	if err := os.WriteFile(next, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatal(err)
	}
}

func TestFileTokenSource(t *testing.T) {
	secretpatterns.ResetSecretValuesForTest()
	t.Cleanup(secretpatterns.ResetSecretValuesForTest)
	future := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	futureText := future.Format(time.RFC3339)

	tests := []struct {
		name    string
		content string
		wantErr string // "" = the token is read
	}{
		{"good file", tokenFileContent(fakeFileToken, future), ""},
		{"unknown fields are ignored", `{"token":"` + fakeFileToken + `","expires_at":"` + futureText + `","permissions":{"contents":"write"}}`, ""},
		{"not json", fakeFileToken, "not a JSON object"},
		{"empty file", "", "not a JSON object"},
		{"content after the object", tokenFileContent(fakeFileToken, future) + fakeFileToken, "not a JSON object"},
		{"token is no text", `{"token":123456789,"expires_at":"` + futureText + `"}`, "not a JSON object"},
		{"no token", `{"expires_at":"` + futureText + `"}`, "token is missing"},
		{"token with a space", tokenFileContent(fakeFileToken+" x", future), "white space"},
		{"token with a line end", tokenFileContent(fakeFileToken+"\n", future), "white space"},
		{"token with a control character", `{"token":"` + fakeFileToken + `\u0007","expires_at":"` + futureText + `"}`, "control character"},
		{"no expires_at", `{"token":"` + fakeFileToken + `"}`, "expires_at is missing"},
		{"expires_at in another format", `{"token":"` + fakeFileToken + `","expires_at":"Fri Jan 1 2100"}`, "not an RFC 3339 time"},
		{"token written into expires_at", `{"token":"` + fakeFileToken + `","expires_at":"` + fakeFileToken + `"}`, "not an RFC 3339 time"},
		{"expired", tokenFileContent(fakeFileToken, time.Now().Add(-time.Minute)), "not in the future"},
		{"larger than the limit", `{"pad":"` + strings.Repeat("x", maxTokenFileSize) + `",` + tokenFileContent(fakeFileToken, future)[1:], "larger than"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "token.json")
			if err := os.WriteFile(path, []byte(tt.content), 0o600); err != nil {
				t.Fatal(err)
			}
			token, expiresAt, err := NewFileTokenSource(path).Read()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Read: %v", err)
				}
				if token != fakeFileToken || !expiresAt.Equal(future) {
					t.Fatalf("Read = %q, %v, want %q, %v", token, expiresAt, fakeFileToken, future)
				}
				if got := secretpatterns.Redact("t=" + token); strings.Contains(got, token) {
					t.Errorf("the token is not masked after the read: %q", got)
				}
				return
			}
			assertTokenFileError(t, token, err, path, tt.wantErr)
			for _, part := range []string{fakeFileToken, futureText, "Fri Jan", "123456789", "xxx"} {
				if strings.Contains(err.Error(), part) {
					t.Errorf("the error holds %q of the content: %v", part, err)
				}
			}
		})
	}

	t.Run("missing file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "token.json")
		token, _, err := NewFileTokenSource(path).Read()
		assertTokenFileError(t, token, err, path, "")
		if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the error does not name the cause: %v", err)
		}
		if n := strings.Count(err.Error(), path); n != 1 {
			t.Errorf("the error names the path %d times: %v", n, err)
		}
	})
	t.Run("directory", func(t *testing.T) {
		path := t.TempDir()
		token, _, err := NewFileTokenSource(path).Read()
		assertTokenFileError(t, token, err, path, "not a regular file")
	})
	t.Run("unreadable file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "token.json")
		if err := os.WriteFile(path, []byte(tokenFileContent(fakeFileToken, future)), 0o000); err != nil {
			t.Fatal(err)
		}
		if f, err := os.Open(path); err == nil {
			_ = f.Close()
			t.Skip("this user reads a file without a read permission")
		}
		token, _, err := NewFileTokenSource(path).Read()
		assertTokenFileError(t, token, err, path, "")
		if !errors.Is(err, fs.ErrPermission) {
			t.Errorf("the error does not name the cause: %v", err)
		}
	})
}

func assertTokenFileError(t *testing.T, token string, err error, path, cause string) {
	t.Helper()
	if err == nil {
		t.Fatal("Read gave no error")
	}
	if token != "" {
		t.Errorf("Read gave token %q with an error", token)
	}
	if !errors.Is(err, ErrTokenFile) {
		t.Errorf("the error does not match ErrTokenFile: %v", err)
	}
	if !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), cause) {
		t.Errorf("error = %q, want the path %q and the cause %q", err, path, cause)
	}
}

// mutation pin: Read keeps the file open between two reads -> this test fails
func TestFileTokenSource_FollowsRename(t *testing.T) {
	t.Cleanup(secretpatterns.ResetSecretValuesForTest)
	path := filepath.Join(t.TempDir(), "token.json")
	src := NewFileTokenSource(path)
	for _, want := range []string{"test-file-token-0001", "test-file-token-0002"} {
		renameTokenFile(t, path, tokenFileContent(want, time.Now().Add(time.Hour)))
		got, _, err := src.Read()
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		if got != want {
			t.Fatalf("Read = %q, want %q", got, want)
		}
	}
}
