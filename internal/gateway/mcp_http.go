package gateway

import (
	"net/http"
	"net/http/httptest"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/qf-studio/pilot/internal/mcpserver"
)

const (
	// mcpPath is the path of MCP over HTTP on the main mux (GH-7049).
	mcpPath = "/mcp"

	// mcpMaxBodyBytes bounds the body of a request to mcpPath. A JSON-RPC
	// message of a read tool is a few KB; 1 MB leaves room for any of them
	// and keeps a client from making the daemon read a large body.
	mcpMaxBodyBytes = 1 << 20

	// mcpInProcessRemoteAddr is the RemoteAddr of the request that the
	// in-process transport builds. It is an address of TEST-NET-1 (RFC 5737),
	// not a loopback address, so the loopback rule of the claude-code auth
	// can never accept it: the inner call passes the auth middleware only
	// with the bearer token.
	mcpInProcessRemoteAddr = "192.0.2.1:0"

	// mcpInProcessBaseURL is the base address of the tool calls of the /mcp
	// route. The in-process transport serves them; no call leaves the
	// process, so the host is a name that resolves nowhere.
	mcpInProcessBaseURL = "http://pilot-gateway.in-process"
)

// mcpHTTPToken reports whether the /mcp route may exist and returns the
// gateway token: the gateway has an authenticator of the type api-token with
// a token that is not empty. Otherwise ok is false and reason is for the log;
// the reason never holds the token.
func (s *Server) mcpHTTPToken() (token string, ok bool, reason string) {
	switch {
	case s.auth == nil || s.auth.config == nil:
		return "", false, "the gateway has no auth"
	case s.auth.config.Type != AuthTypeAPIToken:
		return "", false, "the gateway auth type is not " + string(AuthTypeAPIToken)
	case s.auth.config.Token == "":
		return "", false, "the gateway token is empty"
	}
	return s.auth.config.Token, true, ""
}

// mcpHTTPHandler builds the handler of the /mcp route: the MCP server of
// internal/mcpserver, built one time, behind the streamable HTTP handler of
// the MCP library. Its tools call the API routes in the process, through
// mcpTransport, so each access rule and each redaction of a route applies.
func (s *Server) mcpHTTPHandler(apiMux http.Handler, token string) http.Handler {
	s.mu.RLock()
	version := s.version
	s.mu.RUnlock()

	server := mcpserver.New(mcpserver.Options{
		BaseURL:   mcpInProcessBaseURL,
		Token:     token,
		Version:   version,
		Transport: s.mcpTransport(apiMux, token),
	})
	// Decision: stateless mode — the daemon keeps no MCP session data that a
	// restart would lose, and no tool sends a request to the client. The DNS
	// rebinding protection of the library stays on (DisableLocalhostProtection
	// is false).
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{
		Stateless:           true,
		MaxRequestBodyBytes: mcpMaxBodyBytes,
	})
	// Decision: the cross-origin protection of net/http with no trusted
	// origin wraps the handler. The option CrossOriginProtection of
	// StreamableHTTPOptions does the same check but is deprecated in v1.9.1,
	// which names this wrap as its replacement.
	return mcpAuthGate(token, http.NewCrossOriginProtection().Handler(handler))
}

// mcpTransport returns the round tripper of the tool calls: it serves each
// call in the process through the same chain as a caller from the network,
// the auth middleware and then the API mux, with the given bearer token.
func (s *Server) mcpTransport(apiMux http.Handler, token string) http.RoundTripper {
	return &inProcessTransport{handler: s.auth.Middleware(apiMux), token: token}
}

// mcpAuthGate checks the bearer token of a request to /mcp in constant time
// before the request reaches next, and bounds the request body. No header or
// a wrong token gives 401 with WWW-Authenticate: Bearer. The loopback rule
// does not apply on this path.
func mcpAuthGate(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := extractBearerToken(r)
		if got == "" || !secureCompare(got, token) {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, mcpMaxBodyBytes)
		}
		next.ServeHTTP(w, r)
	})
}

// inProcessTransport is an http.RoundTripper that serves a request with
// handler in the process and returns the recorded answer: the tool layer
// makes no network call to the gateway itself.
type inProcessTransport struct {
	handler http.Handler
	token   string
}

// RoundTrip serves req with the handler. The inner request has the fixed
// non-loopback RemoteAddr and the bearer token of the transport.
func (t *inProcessTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer func() { _ = req.Body.Close() }()
	}
	inner := req.Clone(req.Context())
	inner.RemoteAddr = mcpInProcessRemoteAddr
	inner.RequestURI = req.URL.RequestURI()
	inner.Header.Set("Authorization", "Bearer "+t.token)

	rec := httptest.NewRecorder()
	t.handler.ServeHTTP(rec, inner)
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}
