package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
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
	// ControlToken is the bearer token of the control routes of the daemon
	// (GH-7054). Only when it is not empty does the server have the control
	// tools; empty keeps the read tools and their marks as they are.
	ControlToken string
	// Version is the version of the binary.
	Version string
	// Transport is the HTTP round tripper of the calls to the daemon; nil
	// uses the default transport. The call timeout, the rule of no redirect
	// and the answer cap apply with any transport.
	Transport http.RoundTripper
}

// Server instructions: readInstructions without a control token,
// controlInstructions with one.
const (
	readInstructions    = "Read tools for the state of a running Pilot daemon. Each tool calls one GET route of the daemon API and returns its body as text; no tool changes state."
	controlInstructions = "Tools for a running Pilot daemon. The control tools pilot_admission_pause, pilot_admission_resume, pilot_upgrade_start, pilot_approval_decide and pilot_task_retry change state: each calls one POST control route of the daemon API with the control token. Each other tool only reads: it calls one GET route of the daemon API and returns its body as text."
)

// New builds the MCP server with one read-only tool for each entry of the
// tool table and, only with a control token, one tool for each entry of the
// control tool table.
func New(opts Options) *mcp.Server {
	instructions := readInstructions
	if opts.ControlToken != "" {
		instructions = controlInstructions
	}
	server := mcp.NewServer(&mcp.Implementation{Name: serverName, Version: opts.Version}, &mcp.ServerOptions{
		Instructions: instructions,
		// No logging capability: the server has no log messages for the client.
		Capabilities: &mcp.ServerCapabilities{},
	})
	c := newCaller(opts.BaseURL, opts.Token, opts.Transport)
	c.controlToken = opts.ControlToken
	specs := tools
	if opts.ControlToken != "" {
		specs = append(append([]toolSpec(nil), tools...), controlTools...)
	}
	for _, spec := range specs {
		server.AddTool(&mcp.Tool{
			Name:        spec.name,
			Description: spec.description,
			InputSchema: spec.inputSchema(),
			Annotations: spec.annotations(),
		}, spec.handler(c))
	}
	return server
}

// annotations are the marks of the tool: a read tool is read-only and
// idempotent; a control tool is not read-only and sets its destructive and
// idempotent marks itself, never by a default. No tool reaches an open world.
func (t toolSpec) annotations() *mcp.ToolAnnotations {
	openWorld := false
	if !t.control() {
		return &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &openWorld}
	}
	destructive := t.destructive
	return &mcp.ToolAnnotations{
		ReadOnlyHint:    false,
		DestructiveHint: &destructive,
		IdempotentHint:  t.idempotent,
		OpenWorldHint:   &openWorld,
	}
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
			if len(a.enum) > 0 {
				prop["enum"] = a.enum
			}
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

// handler is the one generic handler of the tables: it checks the arguments,
// builds the path and calls the route, a control route with a POST call.
// Every failure is a tool error, never a protocol error.
func (t toolSpec) handler(c *caller) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var raw json.RawMessage
		if req.Params != nil {
			raw = req.Params.Arguments
		}
		var body string
		var err error
		if t.control() {
			body, err = t.callControl(ctx, c, raw)
		} else {
			body, err = t.callRead(ctx, c, raw)
		}
		if err != nil {
			return toolError(err), nil
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: body}}}, nil
	}
}

// callRead sends the GET call of a read tool with the arguments as path and
// query values.
func (t toolSpec) callRead(ctx context.Context, c *caller, raw json.RawMessage) (string, error) {
	path, err := t.path(raw)
	if err != nil {
		return "", err
	}
	return c.get(ctx, path)
}

// callControl sends the POST call of a control tool: the arguments that are
// not path values go into the JSON body, never into the query.
func (t toolSpec) callControl(ctx context.Context, c *caller, raw json.RawMessage) (string, error) {
	route, values, err := t.resolve(raw)
	if err != nil {
		return "", err
	}
	flat := make(map[string]string, len(values))
	for name := range values {
		flat[name] = values.Get(name)
	}
	if t.check != nil {
		if err := t.check(flat); err != nil {
			return "", err
		}
	}
	var payload []byte
	if t.body != nil {
		if payload, err = json.Marshal(t.body(flat)); err != nil {
			return "", fmt.Errorf("build the body of %s: %v", t.name, err)
		}
	}
	return c.post(ctx, route, payload, t.statusErrors, t.notFoundTexts)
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
	route, query, err := t.resolve(raw)
	if err != nil {
		return "", err
	}
	if len(query) > 0 {
		route += "?" + query.Encode()
	}
	return route, nil
}

// resolve checks the raw arguments against the table entry and returns the
// route with its path values and the other given arguments.
func (t toolSpec) resolve(raw json.RawMessage) (string, url.Values, error) {
	given := map[string]json.RawMessage{}
	if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := json.Unmarshal(trimmed, &given); err != nil {
			return "", nil, errors.New("the arguments must be a JSON object")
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
		return "", nil, fmt.Errorf("unknown argument %s", strings.Join(unknown, ", "))
	}

	route := t.route
	query := url.Values{}
	for _, a := range t.args {
		value, ok, err := a.value(given[a.name])
		if err != nil {
			return "", nil, err
		}
		if a.pathKey != "" {
			if !ok || !validPathValue(value) {
				return "", nil, errInvalidID
			}
			route = strings.Replace(route, "{"+a.pathKey+"}", url.PathEscape(value), 1)
			continue
		}
		if !ok {
			if a.required {
				return "", nil, fmt.Errorf("missing argument %s", a.name)
			}
			continue
		}
		if len(a.enum) > 0 && !slices.Contains(a.enum, value) {
			return "", nil, fmt.Errorf("argument %s must be one of %s", a.name, strings.Join(a.enum, ", "))
		}
		query.Set(a.name, value)
	}
	return route, query, nil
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
