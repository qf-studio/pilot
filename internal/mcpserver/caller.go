package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// callTimeout bounds one call to the daemon API.
	callTimeout = 15 * time.Second

	// maxAnswerBytes caps the body that a tool returns: a larger body would
	// fill the context of the agent that reads it. A body above the cap is
	// cut and the answer ends with answerCutLine.
	maxAnswerBytes = 256 * 1024

	// answerCutLine is the last line of an answer cut at maxAnswerBytes.
	answerCutLine = "[answer cut at 256 KB]"

	// maxErrorBodyRunes is the length of the body that an error answer quotes.
	maxErrorBodyRunes = 500
)

// caller sends GET calls to the daemon API.
type caller struct {
	baseURL string
	token   string
	client  *http.Client
}

// newCaller builds the caller; a nil transport is the default transport.
func newCaller(baseURL, token string, transport http.RoundTripper) *caller {
	return &caller{
		baseURL: strings.TrimRight(baseURL, "/"),
		token:   token,
		client: &http.Client{
			Transport: transport,
			Timeout:   callTimeout,
			// A tool calls one fixed route: a redirect is an answer to report,
			// not a call to follow.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// callContextKey is the key of the context of a tool call in the context of
// its request to the daemon.
type callContextKey struct{}

// WithCallContext returns ctx marked as the context of a tool call: a
// request made under the result gives ctx back through CallContext. The
// caller marks the context of each call before the HTTP client adds its time
// limit.
func WithCallContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, callContextKey{}, ctx)
}

// CallContext returns the context of the tool call that sent req: it ends on
// a cancel of the call and has none of the time limit that the HTTP client
// puts on req.Context(). Once that time limit passed, req.Context() keeps its
// DeadlineExceeded and no longer shows a later cancel of the call (GH-7047);
// a Transport that waits watches this context instead. A request that did
// not come from a tool gives req.Context().
func CallContext(req *http.Request) context.Context {
	if ctx, ok := req.Context().Value(callContextKey{}).(context.Context); ok {
		return ctx
	}
	return req.Context()
}

// address is the daemon address for an error text, without a user or a
// password.
func (c *caller) address() string {
	u, err := url.Parse(c.baseURL)
	if err != nil {
		return c.baseURL
	}
	u.User = nil
	return u.String()
}

// get calls path (the route with its query) and returns the body of a 200
// answer. Every error text is fixed text, the address, a status and the
// body of the daemon: the token is in none of them.
func (c *caller) get(ctx context.Context, path string) (string, error) {
	req, err := http.NewRequestWithContext(WithCallContext(ctx), http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return "", fmt.Errorf("invalid daemon address %s", c.address())
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		cause := err
		var ue *url.Error
		if errors.As(err, &ue) {
			cause = ue.Err
		}
		return "", fmt.Errorf("daemon not reachable at %s: %v", c.address(), cause)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswerBytes+1))
	if err != nil {
		return "", fmt.Errorf("daemon not reachable at %s: reading the answer: %v", c.address(), err)
	}

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return "", errors.New("the daemon refused the token")
	default:
		return "", fmt.Errorf("daemon answered %d: %s", resp.StatusCode, firstRunes(strings.TrimSpace(string(body)), maxErrorBodyRunes))
	}

	if len(body) > maxAnswerBytes {
		return string(cutAtRune(body[:maxAnswerBytes])) + "\n" + answerCutLine, nil
	}
	return string(body), nil
}

// firstRunes returns the first n runes of s.
func firstRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// cutAtRune drops the bytes of a rune that the cut at the byte cap split.
func cutAtRune(b []byte) []byte {
	for i := 0; i < utf8.UTFMax-1 && len(b) > 0; i++ {
		if r, size := utf8.DecodeLastRune(b); r != utf8.RuneError || size > 1 {
			break
		}
		b = b[:len(b)-1]
	}
	return b
}
