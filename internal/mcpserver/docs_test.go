package mcpserver

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// mcpServerDocsPage is the docs page of the MCP server, relative to the
// package directory (GH-7015).
var mcpServerDocsPage = filepath.Join("..", "..", "docs", "content", "features", "mcp-server.mdx")

// docsToolName matches a text of the shape pilot_<word> in the page.
var docsToolName = regexp.MustCompile(`\bpilot_[a-z0-9_]+`)

// TestMCPServerDocsListEachTool keeps the tool list of the docs page in step
// with the tool table: each tool of the table has a row in the tools table of
// the page, and the page names no tool that the table does not have.
//
// Decision: a tool counts as listed only with its own table row (a line that
// starts with | `name` |), not with a mention in the prose, so a removed row
// fails the test even when a note still names the tool.
func TestMCPServerDocsListEachTool(t *testing.T) {
	docsDir := filepath.Join("..", "..", "docs")
	if _, err := os.Stat(docsDir); os.IsNotExist(err) {
		t.Skipf("no docs directory beside the module root (%s): the docs page cannot be checked", docsDir)
	}
	data, err := os.ReadFile(mcpServerDocsPage)
	if err != nil {
		t.Fatalf("read the docs page of the MCP server: %v", err)
	}
	page := string(data)

	known := make(map[string]bool, len(tools))
	var missing []string
	for _, tool := range tools {
		known[tool.name] = true
		row := regexp.MustCompile("(?m)^\\|\\s*`" + regexp.QuoteMeta(tool.name) + "`\\s*\\|")
		if !row.MatchString(page) {
			missing = append(missing, tool.name)
		}
	}
	if len(missing) > 0 {
		t.Errorf("%s has no row for these tools of the tool table: %s", mcpServerDocsPage, strings.Join(missing, ", "))
	}

	unknownSet := map[string]bool{}
	for _, name := range docsToolName.FindAllString(page, -1) {
		if !known[name] {
			unknownSet[name] = true
		}
	}
	if len(unknownSet) > 0 {
		unknown := make([]string, 0, len(unknownSet))
		for name := range unknownSet {
			unknown = append(unknown, name)
		}
		sort.Strings(unknown)
		t.Errorf("%s names tools that the tool table does not have: %s", mcpServerDocsPage, strings.Join(unknown, ", "))
	}
}
