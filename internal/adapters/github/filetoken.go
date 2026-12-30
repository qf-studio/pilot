package github

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/qf-studio/pilot/internal/executor/secretpatterns"
)

// maxTokenFileSize is the largest token file FileTokenSource reads, in bytes
// (16 KiB, GH-7325).
const maxTokenFileSize = 16 << 10

// ErrTokenFile matches, through errors.Is, each error of FileTokenSource.Read.
var ErrTokenFile = errors.New("github token file")

// FileTokenSource reads a GitHub token from a file that an external process
// replaces with a rename (GH-7325). The file is JSON with the fields token and
// expires_at (RFC 3339); unknown fields are ignored.
type FileTokenSource struct {
	path string
}

// NewFileTokenSource returns a source for the token file at path. It does not
// read the file.
func NewFileTokenSource(path string) *FileTokenSource {
	return &FileTokenSource{path: path}
}

// Read returns the token of the file and its expiry. It opens the path at each
// call and keeps no file open, because the writer renames a new file over it.
// The token is registered for redaction before it is returned.
//
// Each error matches ErrTokenFile and names the path and the cause. No error
// holds a part of the content, so the text of the JSON decoder and the value
// of expires_at are left out.
func (s *FileTokenSource) Read() (string, time.Time, error) {
	content, err := s.readContent()
	if err != nil {
		return "", time.Time{}, s.fail(err)
	}

	var file struct {
		Token     string `json:"token"`
		ExpiresAt string `json:"expires_at"`
	}
	if json.Unmarshal(content, &file) != nil {
		return "", time.Time{}, s.fail(errors.New("the content is not a JSON object with the texts token and expires_at"))
	}
	if file.Token == "" {
		return "", time.Time{}, s.fail(errors.New("token is missing"))
	}
	if strings.ContainsFunc(file.Token, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return "", time.Time{}, s.fail(errors.New("token has white space or a control character"))
	}
	if file.ExpiresAt == "" {
		return "", time.Time{}, s.fail(errors.New("expires_at is missing"))
	}
	expiresAt, err := time.Parse(time.RFC3339, file.ExpiresAt)
	if err != nil {
		return "", time.Time{}, s.fail(errors.New("expires_at is not an RFC 3339 time"))
	}
	if !expiresAt.After(time.Now()) {
		return "", time.Time{}, s.fail(errors.New("expires_at is not in the future"))
	}

	secretpatterns.RegisterRotatingSecretValue("github token file "+s.path, file.Token)
	return file.Token, expiresAt, nil
}

// readContent returns the bytes of the file, at most maxTokenFileSize.
func (s *FileTokenSource) readContent() ([]byte, error) {
	// Checked before the open: the open of a pipe blocks until a writer comes.
	info, err := os.Stat(s.path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	if info.Size() > maxTokenFileSize {
		return nil, fmt.Errorf("larger than %d bytes", maxTokenFileSize)
	}
	f, err := os.Open(s.path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, maxTokenFileSize))
}

// fail wraps cause with ErrTokenFile and the path. The path of an *fs.PathError
// is dropped, so the text names it once.
func (s *FileTokenSource) fail(cause error) error {
	var pathErr *fs.PathError
	if errors.As(cause, &pathErr) {
		cause = pathErr.Err
	}
	return fmt.Errorf("%w %s: %w", ErrTokenFile, s.path, cause)
}
