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

// docsToolRow matches a table row of a tool: a line that starts with | `name` |.
var docsToolRow = regexp.MustCompile("(?m)^\\|\\s*`(pilot_[a-z0-9_]+)`\\s*\\|")

// docsControlHeading starts the section of the control tools (GH-7054).
const docsControlHeading = "## Control Tools"

// TestMCPServerDocsListEachTool keeps the tool lists of the docs page in step
// with the tool tables: each read tool has a row in the tools table of the
// page, each control tool has a row in the table of the section "Control
// Tools", and the page names no tool that the tables do not have.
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
	for _, problem := range docsToolProblems(string(data)) {
		t.Errorf("%s %s", mcpServerDocsPage, problem)
	}
}

// mutation pin: drop the check of the control rows from docsToolProblems ->
// the case "a control row is absent" fails.
func TestMCPServerControlDocsCheck(t *testing.T) {
	readRows := ""
	for _, tool := range tools {
		readRows += "| `" + tool.name + "` | text | none |\n"
	}
	controlRow := func(name string) string { return "| `" + name + "` | text | none |\n" }
	decideRow := controlRow("pilot_approval_decide") + controlRow("pilot_task_retry")
	tests := []struct {
		name string
		page string
		want string // "" = no problem
	}{
		{name: "every row", page: "## Tools\n" + readRows + "\n" + docsControlHeading + "\n" + controlRow("pilot_admission_pause") + controlRow("pilot_admission_resume") + controlRow("pilot_upgrade_start") + decideRow},
		{name: "a control row is absent", page: "## Tools\n" + readRows + "\n" + docsControlHeading + "\n" + controlRow("pilot_admission_pause") + controlRow("pilot_upgrade_start") + decideRow + "\nThe tool pilot_admission_resume ends it.\n", want: "has no row in the section \"Control Tools\" for these control tools: pilot_admission_resume"},
		{name: "no control section", page: "## Tools\n" + readRows + controlRow("pilot_admission_pause") + controlRow("pilot_admission_resume") + controlRow("pilot_upgrade_start") + decideRow, want: "for these control tools: pilot_admission_pause, pilot_admission_resume, pilot_upgrade_start, pilot_approval_decide"},
		{name: "an unknown control tool", page: "## Tools\n" + readRows + "\n" + docsControlHeading + "\n" + controlRow("pilot_admission_pause") + controlRow("pilot_admission_resume") + controlRow("pilot_upgrade_start") + decideRow + controlRow("pilot_upgrade_now"), want: "names tools that the tool tables do not have: pilot_upgrade_now"},
		{name: "a read tool in the control table", page: "## Tools\n" + readRows + "\n" + docsControlHeading + "\n" + controlRow("pilot_admission_pause") + controlRow("pilot_admission_resume") + controlRow("pilot_upgrade_start") + decideRow + controlRow("pilot_status"), want: "rows for tools that are not control tools: pilot_status"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := strings.Join(docsToolProblems(tt.page), "\n")
			if tt.want == "" && got != "" {
				t.Errorf("problems = %q, want none", got)
			}
			if tt.want != "" && !strings.Contains(got, tt.want) {
				t.Errorf("problems = %q, want one holding %q", got, tt.want)
			}
		})
	}
}

// docsToolProblems checks a page against the tool tables and returns one
// text for each problem.
func docsToolProblems(page string) []string {
	readPart, controlPart := page, ""
	if i := strings.Index(page, docsControlHeading); i >= 0 {
		rest := page[i+len(docsControlHeading):]
		end := len(rest)
		if j := strings.Index(rest, "\n## "); j >= 0 {
			end = j
		}
		readPart = page[:i] + rest[end:]
		controlPart = rest[:end]
	}

	var problems []string
	known := make(map[string]bool, len(tools)+len(controlTools))
	if missing := missingRows(readPart, tools, known); len(missing) > 0 {
		problems = append(problems, "has no row for these tools of the tool table: "+strings.Join(missing, ", "))
	}
	if missing := missingRows(controlPart, controlTools, known); len(missing) > 0 {
		problems = append(problems, "has no row in the section \"Control Tools\" for these control tools: "+strings.Join(missing, ", "))
	}

	control := map[string]bool{}
	for _, tool := range controlTools {
		control[tool.name] = true
	}
	notControl := map[string]bool{}
	for _, m := range docsToolRow.FindAllStringSubmatch(controlPart, -1) {
		if known[m[1]] && !control[m[1]] {
			notControl[m[1]] = true
		}
	}
	if len(notControl) > 0 {
		problems = append(problems, "has in the section \"Control Tools\" rows for tools that are not control tools: "+sortedKeys(notControl))
	}

	unknown := map[string]bool{}
	for _, name := range docsToolName.FindAllString(page, -1) {
		if !known[name] {
			unknown[name] = true
		}
	}
	if len(unknown) > 0 {
		problems = append(problems, "names tools that the tool tables do not have: "+sortedKeys(unknown))
	}
	return problems
}

// missingRows returns the tools of specs with no row in text and adds each
// name to known.
func missingRows(text string, specs []toolSpec, known map[string]bool) []string {
	var missing []string
	for _, tool := range specs {
		known[tool.name] = true
		row := regexp.MustCompile("(?m)^\\|\\s*`" + regexp.QuoteMeta(tool.name) + "`\\s*\\|")
		if !row.MatchString(text) {
			missing = append(missing, tool.name)
		}
	}
	return missing
}

func sortedKeys(set map[string]bool) string {
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, ", ")
}
