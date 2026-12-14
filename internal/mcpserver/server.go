package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// serverName is the name that the server gives the MCP client.
const serverName = "pilot"

// errInvalidID is the tool error for a path argument that is empty, holds a
// slash or is a dot segment: such a value would call another route.
var errInvalidID = errors.New("invalid id")

// Options configures the server.
type Options struct {
	// BaseURL is the address of the daemon gateway, for example
	// http://127.0.0.1:9090.
	BaseURL string
	// Token is the bearer token of the daemon API; empty sends no header.
	Token string
	// Version is the version of the binary.
	Version string
	// Transport is the HTTP round tripper of the calls to the daemon; nil
	// uses the default transport. The call timeout, the rule of no redirect
	// and the answer cap apply with any transport.
	Transport http.RoundTripper
}

// New builds the MCP server with one read-only tool for each entry of the
// tool table.
func New(opts Options) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: serverName, Version: opts.Version}, &mcp.ServerOptions{
		Instructions: "Read tools for the state of a running Pilot daemon. Each tool calls one GET route of the daemon API and returns its body as text; no tool changes state.",
		// No logging capability: the server has no log messages for the client.
		Capabilities: &mcp.ServerCapabilities{},
	})
	c := newCaller(opts.BaseURL, opts.Token, opts.Transport)
	openWorld := false
	for _, spec := range tools {
		server.AddTool(&mcp.Tool{
			Name:        spec.name,
			Description: spec.description,
			InputSchema: spec.inputSchema(),
			Annotations: &mcp.ToolAnnotations{
				ReadOnlyHint:   true,
				IdempotentHint: true,
				OpenWorldHint:  &openWorld,
			},
		}, spec.handler(c))
	}
	return server
}

// inputSchema is the JSON schema of the arguments of the tool.
func (t toolSpec) inputSchema() map[string]any {
	props := map[string]any{}
	required := []string{}
	for _, a := range t.args {
		prop := map[string]any{"description": a.description}
		switch a.kind {
		case argNumber:
			prop["type"] = "integer"
			prop["minimum"] = 1
		default:
			prop["type"] = "string"
		}
		props[a.name] = prop
		if a.required {
			required = append(required, a.name)
		}
	}
	schema := map[string]any{
		"type":                 "object",
		"properties":           props,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

// handler is the one generic handler of the table: it checks the arguments,
// builds the path and calls the route. Every failure is a tool error, never
// a protocol error.
func (t toolSpec) handler(c *caller) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var raw json.RawMessage
		if req.Params != nil {
			raw = req.Params.Arguments
		}
		path, err := t.path(raw)
		if err != nil {
			return toolError(err), nil
		}
		body, err := c.get(ctx, path)
		if err != nil {
			return toolError(err), nil
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: body}}}, nil
	}
}

func toolError(err error) *mcp.CallToolResult {
	res := &mcp.CallToolResult{}
	res.SetError(err)
	return res
}

// path checks the raw arguments against the table entry and returns the
// route with its path values and its query. An optional argument is a query
// value only when the caller gave it.
func (t toolSpec) path(raw json.RawMessage) (string, error) {
	given := map[string]json.RawMessage{}
	if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := json.Unmarshal(trimmed, &given); err != nil {
			return "", errors.New("the arguments must be a JSON object")
		}
	}
	known := map[string]bool{}
	for _, a := range t.args {
		known[a.name] = true
	}
	var unknown []string
	for name := range given {
		if !known[name] {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return "", fmt.Errorf("unknown argument %s", strings.Join(unknown, ", "))
	}

	route := t.route
	query := url.Values{}
	for _, a := range t.args {
		value, ok, err := a.value(given[a.name])
		if err != nil {
			return "", err
		}
		if a.pathKey != "" {
			if !ok || !validPathValue(value) {
				return "", errInvalidID
			}
			route = strings.Replace(route, "{"+a.pathKey+"}", url.PathEscape(value), 1)
			continue
		}
		if !ok {
			if a.required {
				return "", fmt.Errorf("missing argument %s", a.name)
			}
			continue
		}
		query.Set(a.name, value)
	}
	if len(query) > 0 {
		route += "?" + query.Encode()
	}
	return route, nil
}

// value decodes one argument; ok is false when the caller did not give it.
func (a toolArg) value(raw json.RawMessage) (value string, ok bool, err error) {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return "", false, nil
	}
	switch a.kind {
	case argNumber:
		var n json.Number
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&n); err != nil {
			return "", false, fmt.Errorf("argument %s must be a whole number above 0", a.name)
		}
		i, err := n.Int64()
		if err != nil || i < 1 {
			return "", false, fmt.Errorf("argument %s must be a whole number above 0", a.name)
		}
		return fmt.Sprint(i), true, nil
	default:
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return "", false, fmt.Errorf("argument %s must be text", a.name)
		}
		if a.pathKey == "" && strings.TrimSpace(s) == "" {
			return "", false, nil
		}
		return s, true, nil
	}
}

// validPathValue reports whether value may stand as one segment of a route:
// not empty, no slash and not a dot segment.
func validPathValue(value string) bool {
	return strings.TrimSpace(value) != "" && !strings.ContainsAny(value, `/\`) && value != "." && value != ".."
}
