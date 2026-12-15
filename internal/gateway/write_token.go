package gateway

import (
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/qf-studio/pilot/internal/logging"
)

// writeTokenRequiredBody is the answer of a route that changes state to a
// caller that the middleware accepted with a token that is not the write
// token (GH-7083).
const writeTokenRequiredBody = `{"error":"this route needs the write token","code":"write_token_required"}`

// routeAccess says which token a route of the API group needs (GH-7083).
type routeAccess int

const (
	// accessRead: the token of the middleware is enough.
	accessRead routeAccess = iota
	// accessWrite: the route changes state; with a write token in force
	// only the write token passes.
	accessWrite
	// accessWriteExceptGET: like accessWrite for each method but GET, for a
	// route with no method filter whose GET only reads.
	accessWriteExceptGET
)

// apiRoute is one registration of the API group: the pattern as the mux
// got it and the access of the route.
type apiRoute struct {
	Pattern string
	Access  routeAccess
}

// apiRouteMux is the mux of the API group (GH-7083). Each route goes in
// through handle, which wraps a route that changes state in the write
// token gate and records the pattern, so a test can walk each route and
// a new route cannot miss the gate unseen.
type apiRouteMux struct {
	mux        *http.ServeMux
	writeToken string
	routes     []apiRoute
}

func (m *apiRouteMux) handle(pattern string, h http.HandlerFunc, access routeAccess) {
	var handler http.Handler = h
	switch access {
	case accessWrite:
		handler = writeTokenGate(m.writeToken, h, false)
	case accessWriteExceptGET:
		handler = writeTokenGate(m.writeToken, h, true)
	}
	m.mux.Handle(pattern, handler)
	m.routes = append(m.routes, apiRoute{Pattern: pattern, Access: access})
}

func (m *apiRouteMux) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mux.ServeHTTP(w, r)
}

// SetWriteToken sets the write token of the gateway (GH-7083). It must be
// called before Start: newMux reads it when it registers the routes, and the
// middleware reads it with no lock. An empty token, or one of spaces only,
// leaves each route as before. Both daemon start sites call it through
// config.(*Config).NewGatewayServer.
func (s *Server) SetWriteToken(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.TrimSpace(token) == "" {
		token = ""
	}
	s.writeToken = token
	if s.auth != nil {
		s.auth.writeToken = s.writeTokenLocked()
	}
}

// writeTokenInForce returns the write token when the gate is on, else "".
func (s *Server) writeTokenInForce() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.writeTokenLocked()
}

// writeTokenLocked is writeTokenInForce with s.mu held.
//
// Decision: the write token is in force only behind the api-token
// middleware. With claude-code or no auth there is no bearer check to
// extend, and the loopback rule of claude-code stays as it is.
func (s *Server) writeTokenLocked() string {
	if s.writeToken == "" || s.auth == nil || s.auth.config == nil || s.auth.config.Type != AuthTypeAPIToken {
		return ""
	}
	return s.writeToken
}

// logWriteTokenState writes the on/off line of the daemon start.
func logWriteTokenState(token string) {
	state := "off"
	if token != "" {
		state = "on"
	}
	logging.WithComponent("gateway").Info("write token: "+state, slog.String("state", state))
}

// writeTokenGate wraps a route that changes state. With no write token it
// returns next as it is. With a write token, a bearer equal to it (constant
// time) reaches next; each other bearer that the middleware accepted — the
// read token — gets 403 with writeTokenRequiredBody. A request with no
// header never gets here: the middleware answers 401 first. With exceptGET
// a GET goes to next with no check.
func writeTokenGate(token string, next http.Handler, exceptGET bool) http.Handler {
	if token == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if exceptGET && r.Method == http.MethodGet {
			next.ServeHTTP(w, r)
			return
		}
		if got := extractBearerToken(r); got != "" && secureCompare(got, token) {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, writeTokenRequiredBody+"\n")
	})
}
