package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// callTimeout bounds one call to the daemon API. A variable only so that a
// test can make it small.
var callTimeout = 15 * time.Second

const (
	// maxAnswerBytes caps the body that a tool returns: a larger body would
	// fill the context of the agent that reads it. A body above the cap is
	// cut and the answer ends with answerCutLine.
	maxAnswerBytes = 256 * 1024

	// answerCutLine is the last line of an answer cut at maxAnswerBytes.
	answerCutLine = "[answer cut at 256 KB]"

	// maxErrorBodyRunes is the length of the body that an error answer quotes.
	maxErrorBodyRunes = 500

	// actorHeader names the client of a control call in the audit line of
	// the daemon; actorName is its fixed value.
	actorHeader = "X-Pilot-Actor"
	actorName   = "pilot-mcp"
)

// Fixed error texts of a control call.
var (
	errControlTokenRefused = errors.New("the daemon refused the control token")
	errNoControlRoutes     = errors.New("the daemon has no control routes (they need a control token and run_as_user in its config)")
)

// noAnswerText is the start of the tool error of a control tool that is not
// idempotent when the request was sent and no full answer came (GH-7078).
const noAnswerText = "no answer from the daemon; the call may have been applied: read the state before a second try"

// noAnswerError is an error of a call that came AFTER the whole request
// was written: a time-out or a broken connection while the daemon may act
// on the request. Its text is the text of today ("daemon not reachable
// at ..."); a control tool that is not idempotent replaces it with
// noAnswerText.
type noAnswerError struct{ err error }

func (e *noAnswerError) Error() string { return e.err.Error() }
func (e *noAnswerError) Unwrap() error { return e.err }

// caller sends GET calls with the read token and POST calls with the
// control token to the daemon API.
type caller struct {
	baseURL string
	token   string
	// controlToken is the bearer token of a control call; the read token
	// never goes with one.
	controlToken string
	client       *http.Client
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
	status, body, err := c.do(ctx, http.MethodGet, path, c.token, nil)
	if err != nil {
		return "", err
	}
	switch status {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return "", errors.New("the daemon refused the token")
	default:
		return "", statusError(status, body)
	}
	return answer(body), nil
}

// post sends the control call of t to path with the control token, never
// the read token, and the actor header, and returns the body of a 200 or
// 202 answer. A status in t.statusErrors gives its fixed error text
// (GH-7059). A 404 that the route itself wrote for a missing object
// (routeNotFound) comes back with its body; each other 404 means the
// control routes are absent (GH-7072). For a tool that is not idempotent,
// a time-out or a broken connection after the request was written gives
// noAnswerText with the read tool of t.stateTool (GH-7078); an error before
// that (a refused connection) keeps "daemon not reachable". As with get, no
// error text holds a token.
func (c *caller) post(ctx context.Context, path string, payload []byte, t toolSpec) (string, error) {
	status, body, err := c.do(ctx, http.MethodPost, path, c.controlToken, payload)
	var noAnswer *noAnswerError
	if err != nil && !t.idempotent && errors.As(err, &noAnswer) {
		return "", fmt.Errorf("%s (%s)", noAnswerText, t.stateTool)
	}
	if err != nil {
		return "", err
	}
	fixed := t.statusErrors
	if text, ok := fixed[status]; ok {
		return "", errors.New(text)
	}
	switch status {
	case http.StatusOK, http.StatusAccepted:
	case http.StatusUnauthorized, http.StatusForbidden:
		return "", errControlTokenRefused
	case http.StatusNotFound:
		if routeNotFound(body, t.notFoundTexts) {
			return "", statusError(status, body)
		}
		return "", errNoControlRoutes
	default:
		// A 409 (a state that refuses the change) comes back with the body.
		return "", statusError(status, body)
	}
	return answer(body), nil
}

// do sends one call with the bearer token and returns the status and the
// body, read up to one byte above maxAnswerBytes. An error after the whole
// request was written is a *noAnswerError.
//
// Decision (GH-7078): "written" is the WroteRequest event of a client trace
// with no error. A refused or failed dial never writes the request, so the
// daemon cannot have acted on it. The trace goes into ctx before the call
// context mark, so a Transport that sends a copy under CallContext (the
// tunnel) still reports it.
func (c *caller) do(ctx context.Context, method, path, token string, payload []byte) (int, []byte, error) {
	var reqBody io.Reader
	if payload != nil {
		reqBody = bytes.NewReader(payload)
	}
	var written atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				written.Store(true)
			}
		},
	})
	req, err := http.NewRequestWithContext(WithCallContext(ctx), method, c.baseURL+path, reqBody)
	if err != nil {
		return 0, nil, fmt.Errorf("invalid daemon address %s", c.address())
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if method != http.MethodGet {
		req.Header.Set(actorHeader, actorName)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
	}
	resp, err := c.client.Do(req)
	if err != nil {
		cause := err
		var ue *url.Error
		if errors.As(err, &ue) {
			cause = ue.Err
		}
		err = fmt.Errorf("daemon not reachable at %s: %v", c.address(), cause)
		if written.Load() {
			err = &noAnswerError{err: err}
		}
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswerBytes+1))
	if err != nil {
		// The daemon began its answer: it got the whole request.
		return 0, nil, &noAnswerError{err: fmt.Errorf("daemon not reachable at %s: reading the answer: %v", c.address(), err)}
	}
	return resp.StatusCode, body, nil
}

// routeNotFound reports whether a 404 body is the answer of a control route
// for a missing object, not the 404 of a daemon with no control routes: a
// JSON object with a field result that is not empty (the retry route), or
// one of texts, the plain error texts of the 404 of the route.
func routeNotFound(body []byte, texts []string) bool {
	var answer struct {
		Result string `json:"result"`
	}
	if json.Unmarshal(body, &answer) == nil && answer.Result != "" {
		return true
	}
	trimmed := strings.TrimSpace(string(body))
	for _, t := range texts {
		if trimmed == t {
			return true
		}
	}
	return false
}

// statusError quotes the status and the start of the body of the daemon.
func statusError(status int, body []byte) error {
	return fmt.Errorf("daemon answered %d: %s", status, firstRunes(strings.TrimSpace(string(body)), maxErrorBodyRunes))
}

// answer is the text of a body, cut at maxAnswerBytes.
func answer(body []byte) string {
	if len(body) > maxAnswerBytes {
		return string(cutAtRune(body[:maxAnswerBytes])) + "\n" + answerCutLine
	}
	return string(body)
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
