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

// docsControlHeadingLine matches docsControlHeading as a whole line
// (GH-7082), not as a part of a line.
var docsControlHeadingLine = regexp.MustCompile("(?m)^" + regexp.QuoteMeta(docsControlHeading) + "[ \t]*$")

// cliCommandsPage is the docs page of the CLI commands, relative to the
// package directory (GH-7078).
var cliCommandsPage = filepath.Join("..", "..", "docs", "content", "cli", "commands.mdx")

// cliControlTokenRow starts the row of the control token in the table of
// the environment values of pilot mcp on the CLI page.
const cliControlTokenRow = "| `PILOT_MCP_CONTROL_TOKEN` |"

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

// TestMCPServerDocsCLIControlTools keeps the list of the control tools in
// the row of PILOT_MCP_CONTROL_TOKEN on the CLI page in step with the table
// of the control tools (GH-7078).
func TestMCPServerDocsCLIControlTools(t *testing.T) {
	docsDir := filepath.Join("..", "..", "docs")
	if _, err := os.Stat(docsDir); os.IsNotExist(err) {
		t.Skipf("no docs directory beside the module root (%s): the CLI page cannot be checked", docsDir)
	}
	data, err := os.ReadFile(cliCommandsPage)
	if err != nil {
		t.Fatalf("read the CLI page: %v", err)
	}
	for _, problem := range cliControlToolProblems(string(data)) {
		t.Errorf("%s %s", cliCommandsPage, problem)
	}
}

// mutation pin: drop the check of the missing names from
// cliControlToolProblems -> the case "a control tool is absent" fails.
func TestMCPServerDocsCLIControlToolsCheck(t *testing.T) {
	var all []string
	for _, tool := range controlTools {
		all = append(all, "`"+tool.name+"`")
	}
	row := func(names []string) string {
		return "| Name | Use |\n|---|---|\n" + cliControlTokenRow + " Only with it does the server have the control tools " + strings.Join(names, ", ") + "; |\n"
	}
	tests := []struct {
		name string
		page string
		want string // "" = no problem
	}{
		{name: "each control tool", page: row(all)},
		{name: "a control tool is absent", page: row(all[:len(all)-1]), want: "does not name these control tools: " + controlTools[len(controlTools)-1].name},
		{name: "a read tool in the list", page: row(append(append([]string(nil), all...), "`pilot_status`")), want: "names tools that are not control tools: pilot_status"},
		{name: "no row", page: "| `PILOT_MCP_TOKEN` | the read token |\n", want: "has no row " + cliControlTokenRow},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := strings.Join(cliControlToolProblems(tt.page), "\n")
			if tt.want == "" && got != "" {
				t.Errorf("problems = %q, want none", got)
			}
			if tt.want != "" && !strings.Contains(got, tt.want) {
				t.Errorf("problems = %q, want one holding %q", got, tt.want)
			}
		})
	}
}

// cliControlToolProblems checks the row of the control token on the CLI
// page against the table of the control tools.
func cliControlToolProblems(page string) []string {
	var line string
	for _, l := range strings.Split(page, "\n") {
		if strings.HasPrefix(l, cliControlTokenRow) {
			line = l
			break
		}
	}
	if line == "" {
		return []string{"has no row " + cliControlTokenRow}
	}
	var problems []string
	control := map[string]bool{}
	var missing []string
	for _, tool := range controlTools {
		control[tool.name] = true
		if !strings.Contains(line, "`"+tool.name+"`") {
			missing = append(missing, tool.name)
		}
	}
	if len(missing) > 0 {
		problems = append(problems, "row "+cliControlTokenRow+" does not name these control tools: "+strings.Join(missing, ", "))
	}
	other := map[string]bool{}
	for _, name := range docsToolName.FindAllString(line, -1) {
		if !control[name] {
			other[name] = true
		}
	}
	if len(other) > 0 {
		problems = append(problems, "row "+cliControlTokenRow+" names tools that are not control tools: "+sortedKeys(other))
	}
	return problems
}

// mutation pin: drop the check of the control rows from docsToolProblems ->
// the case "a control row is absent" fails. Drop the check of the rows
// outside the section -> the cases "a control tool in the read table" and
// "... after the control section" fail (GH-7082).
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
		{name: "a control tool in the read table", page: "## Tools\n" + readRows + controlRow("pilot_upgrade_start") + "\n" + docsControlHeading + "\n" + controlRow("pilot_admission_pause") + controlRow("pilot_admission_resume") + controlRow("pilot_upgrade_start") + decideRow, want: "has rows outside the section \"Control Tools\" for these control tools: pilot_upgrade_start"},
		{name: "a control tool in a table after the control section", page: "## Tools\n" + readRows + "\n" + docsControlHeading + "\n" + controlRow("pilot_admission_pause") + controlRow("pilot_admission_resume") + controlRow("pilot_upgrade_start") + decideRow + "\n## Limits\n" + controlRow("pilot_task_retry"), want: "has rows outside the section \"Control Tools\" for these control tools: pilot_task_retry"},
		{name: "the heading as a part of a line", page: "## Tools\n" + readRows + "\nSee " + docsControlHeading + " below.\n" + controlRow("pilot_admission_pause") + controlRow("pilot_admission_resume") + controlRow("pilot_upgrade_start") + decideRow, want: "for these control tools: pilot_admission_pause, pilot_admission_resume, pilot_upgrade_start, pilot_approval_decide"},
		{name: "a longer heading", page: "## Tools\n" + readRows + "\n" + docsControlHeading + " Of Old\n" + controlRow("pilot_admission_pause") + controlRow("pilot_admission_resume") + controlRow("pilot_upgrade_start") + decideRow, want: "for these control tools: pilot_admission_pause, pilot_admission_resume, pilot_upgrade_start, pilot_approval_decide"},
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
	if loc := docsControlHeadingLine.FindStringIndex(page); loc != nil {
		i := loc[0]
		rest := page[loc[1]:]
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
	outside := map[string]bool{}
	for _, m := range docsToolRow.FindAllStringSubmatch(readPart, -1) {
		if control[m[1]] {
			outside[m[1]] = true
		}
	}
	if len(outside) > 0 {
		problems = append(problems, "has rows outside the section \"Control Tools\" for these control tools: "+sortedKeys(outside))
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
