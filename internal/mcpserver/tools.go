// Package mcpserver serves read tools for the state of a running Pilot daemon
// to an MCP client (GH-6997). Each tool is one GET call to the daemon API:
// the package is a client of the gateway and never opens the store, a log
// file or a project directory.
//
// Decision: the package imports no package of this repository. The caller
// hands in the daemon address, the token and the version of the binary, so a
// tool cannot reach the SQLite store by an import (a test pins the import
// list).
package mcpserver

import (
	"errors"
	"net/http"
	"strings"
)

// argKind is the JSON type of a tool argument.
type argKind int

const (
	argText argKind = iota
	argNumber
)

// toolArg is one argument of a tool. An argument with a pathKey replaces the
// segment {pathKey} of the route; every other argument is a query value sent
// only when the caller gave it.
type toolArg struct {
	name        string
	description string
	kind        argKind
	required    bool
	pathKey     string
	// enum, when not empty, lists the only values of a text argument; any
	// other value is a tool error before a call.
	enum []string
}

// toolSpec is one entry of a tool table: one route of the daemon API. A read
// tool (the table tools) is a GET call; a control tool (the table
// controlTools) has the mark control, is a POST call with the control token
// and can send a JSON body that body builds from its arguments.
type toolSpec struct {
	name        string
	description string
	route       string
	args        []toolArg

	// control marks a control tool. Each control call is a POST (GH-7082):
	// the entry names no method.
	control bool
	// body builds the JSON body of a control tool from the arguments that
	// are not path values; nil sends no body, so a control entry with an
	// argument that is not a path value needs it (a table test checks it).
	body func(values map[string]string) any
	// destructive and idempotent are the marks of a control tool; a read
	// tool is read-only and idempotent.
	destructive bool
	idempotent  bool
	// stateTool names the read tool that shows the state after a call of a
	// control tool that is not idempotent and got no answer (GH-7078): the
	// tool error tells the agent to read it before a second try.
	stateTool string
	// statusErrors maps a status of the daemon to the fixed error text of a
	// control tool; a status not in it gets the generic text.
	statusErrors map[int]string
	// notFoundTexts are the plain 404 texts that the route of a control tool
	// writes for a missing object (GH-7072). A 404 with one of them, or with
	// a JSON body with a field result, comes back with the body of the
	// daemon; each other 404 gets the text of absent control routes.
	notFoundTexts []string
	// check, when not nil, checks the given arguments of a control tool
	// together after each one passed alone; an error is a tool error and
	// no call is made.
	check func(values map[string]string) error
}

// argLimit is the optional argument limit: the number of what to read.
// bounds, when not empty, names the default and the maximum of the daemon; it
// follows "to read" so the description keeps its word order (GH-7042).
func argLimit(what, bounds string) toolArg {
	note := "a whole number above 0"
	if bounds != "" {
		note = bounds + "; " + note
	}
	return toolArg{name: "limit", kind: argNumber, description: "The number of " + what + " to read (" + note + "). Without it the daemon uses its default."}
}

// Shared arguments of the table.
var (
	argExecutionID = toolArg{name: "id", kind: argText, required: true, pathKey: "id",
		description: "The execution id (the field id of pilot_queue or pilot_history, or executionId of pilot_task)."}
	argTaskID = toolArg{name: "task_id", kind: argText, required: true, pathKey: "taskId",
		description: "The task id of the ticket as the daemon stores it, for example GH-123."}
	argTaskProject = toolArg{name: "project", kind: argText,
		description: "The project path that owns the task. The daemon uses it only when it serves more than one project; a daemon scoped to one project ignores it."}
)

// tools is the tool table: every tool of the server, each one a GET call.
var tools = []toolSpec{
	{
		name:        "pilot_status",
		route:       "/api/v1/status",
		description: "The state of the running Pilot daemon: its version, whether it runs, the WebSocket session count, the health of each adapter, whether the admission of new tasks is paused (with the owners of the pause and when a usage-limit pause lifts), the billing mode in force with its source and expiry, and the self-upgrade state under the key upgrade: the version that waits, whether the daemon drains (the drain start and the end of the max wait) and under blocked_by the ids of what blocks the upgrade: the task ids of the runs, and clone-merge, which is no run id, while a git merge in a project clone runs (state off when the daemon runs no self-upgrade), and under the key runs_in_progress the count of the runs that this daemon process has in flight: a ticket (one for a ticket with its nested sessions and its automatic bootstrap), a chat task, question, research or plan run, a web chat turn, and a review of a merged pull request; at least the runs in the workers of the dispatcher (not the queued tasks). Not in the number: a run of a different process (a pilot task or bootstrap command of the command line) and the short classifier and judge calls. The key starting is true while the daemon still starts (the first minute after a start): then the admission, billing and runs_in_progress values are not final; read again. JSON object.",
	},
	{
		name:        "pilot_queue",
		route:       "/api/v1/queue",
		description: "The 50 newest executions of the daemon, newest first, with id, issueID, title, status (queued, pending, running, done, failed or another stored status), progress, prURL, issueURL, projectPath and createdAt. JSON array.",
	},
	{
		name:        "pilot_history",
		route:       "/api/v1/history",
		args:        []toolArg{argLimit("newest executions", "")},
		description: "The finished executions (status completed or failed) among the newest executions, newest first, with id, issueID, title, status, prURL, projectPath, completedAt and durationMs. The daemon reads limit newest executions (default 5) and drops the ones that have not finished, so the list can be shorter than limit. JSON array.",
	},
	{
		name:        "pilot_run_logs",
		route:       "/api/v1/logs",
		args:        []toolArg{argLimit("log entries", "")},
		description: "The newest log entries that the daemon stored for its runs (default 20), oldest first, each with ts (clock time), level, message and component. This is the run log of the store, not the log file of the daemon. JSON array.",
	},
	{
		name:        "pilot_metrics",
		route:       "/api/v1/metrics",
		description: "The dashboard metrics of the daemon: lifetime tokens and cost, task counts (total, succeeded, failed, needs human), 7-day sparklines of tokens, cost and executions, the stats of the stats window (cost, cost per delivered issue, issues attempted and delivered, delivery and success rates, needs-human holds) and the web chat usage with a 30-day daily series. JSON object.",
	},
	{
		name:        "pilot_autopilot",
		route:       "/api/v1/autopilot",
		description: "The autopilot state: whether it is on, its environment, whether auto release is on, the failure count and each pull request it tracks (number, url, stage, ciStatus, error, branchName). JSON object.",
	},
	{
		name:        "pilot_execution",
		route:       "/api/v1/executions/{id}",
		args:        []toolArg{argExecutionID},
		description: "One execution with its run story: executionId, taskId, status and run_story (what was asked, what changed in the pull request, the quality gates and CI state, the outcome and the failure class). JSON object; the daemon answers 404 for an unknown execution.",
	},
	{
		name:        "pilot_execution_events",
		route:       "/api/v1/executions/{id}/events",
		args:        []toolArg{argExecutionID},
		description: "The stage timeline of one execution, oldest first: each event has stage, occurredAt and detail. JSON array; the daemon answers 404 for an unknown execution.",
	},
	{
		name:        "pilot_task",
		route:       "/api/v1/tasks/{taskId}",
		args:        []toolArg{argTaskID, argTaskProject},
		description: "The run story of the newest execution of a task: executionId, taskId, status and run_story, as pilot_execution gives it. JSON object; the daemon answers 404 for an unknown task.",
	},
	{
		name:        "pilot_task_events",
		route:       "/api/v1/tasks/{taskId}/events",
		args:        []toolArg{argTaskID, argTaskProject},
		description: "The stage timeline of the newest execution of a task: executionId, status and events (stage, occurredAt, detail, oldest first). JSON object; the daemon answers 404 for an unknown task.",
	},
	{
		name:  "pilot_usage",
		route: "/api/v1/executions/usage",
		args: []toolArg{{name: "since", kind: argText,
			description: "An RFC 3339 time, for example 2026-12-01T00:00:00Z. The daemon needs it and answers 400 without it."}},
		description: "The usage rows of executions and web chat turns completed at or after since, oldest first: kind, executionId, taskId, projectPath, status, model, input, output and cache tokens, estimated and reported cost, keySource, billingMode, startedAt, completedAt and prUrl, with nextSince (the cursor of the next page) and hasMore. JSON object.",
	},
	{
		name:        "pilot_daily_cap",
		route:       "/api/v1/executions/daily-cap",
		description: "The daily ticket cap of the daemon: cap (0 means no cap), timezone, dispatched_today (distinct tickets dispatched in the current local day), reached and resumes_at (when the cap lifts, null when it is not reached). JSON object.",
	},
	{
		name:        "pilot_approvals",
		route:       "/api/v1/approvals",
		description: "The approval requests that wait for a decision and have not expired: requestId, executionId, taskId, project, prNumber, prUrl, requestedAt, kind, mode, reason, title, rootTaskId and iteration. JSON array.",
	},
	{
		name:  "pilot_briefs",
		route: "/api/v1/briefs",
		args: []toolArg{
			{name: "kind", kind: argText, description: "daily or weekly: only the briefs of that cadence. Without it, both."},
			argLimit("briefs", "default 10, at most 100"),
		},
		description: "The stored daily and weekly briefs, newest first, each as the payload the daemon generated. JSON object {\"briefs\": [...]}.",
	},
	{
		name:  "pilot_docs_search",
		route: "/api/v1/docs/search",
		args: []toolArg{
			{name: "q", kind: argText, required: true, description: "The text to find, 2 to 200 characters, matched without case."},
			{name: "project", kind: argText, description: "The name or the path of a configured project. Without it, the docs project of the daemon. The daemon answers 404 for a project that is not in its config, and for a project other than its docs project unless its dashboard scope is all."},
			argLimit("matched documents", "default 20, at most 50"),
		},
		description: "A plain text search over the Navigator documents (.agent) of the docs project of the daemon: query, entries (path, type, kind, title and the first matched line as snippet, in path order) and truncated (true when more documents match). JSON object.",
	},
	{
		name:  "pilot_daemon_log",
		route: "/api/v1/daemon-log",
		args: []toolArg{
			{name: "since", kind: argText, description: "An RFC 3339 time, for example 2026-12-10T09:00:00Z: the start of the range. Without it, 15 minutes before now."},
			{name: "until", kind: argText, description: "An RFC 3339 time: the end of the range. Without it, now."},
			{name: "level", kind: argText, description: "debug, info, warn or error: lines of this level and of each higher level."},
			{name: "component", kind: argText, description: "Only lines whose component= value is exactly this text, for example autopilot or poller."},
			{name: "task", kind: argText, description: "Only lines whose task_id= value is exactly this text, for example GH-123."},
			{name: "contains", kind: argText, description: "Only lines that hold this plain text (at most 200 characters, no pattern), matched without case."},
			argLimit("lines", "default 100, at most 500"),
		},
		description: "Lines of the log file of the daemon (the self-upgrade, the poller, the merge gates and the dispatcher log only there), each one masked for secrets again on read. The default range is the last 15 minutes; the answer holds the LAST limit lines that match, in file order: lines, truncated (true when more lines matched or the read range of 32 MB ended after since), from and to (the time of the first and last line). A line without its own time (a part of a panic text) matches only with no level, component or task filter. JSON object; the daemon answers 503 when it writes no log file.",
	},
	{
		name:        "pilot_alerts",
		route:       "/api/v1/alerts",
		args:        []toolArg{argLimit("last fired alerts", "default 50, at most 200")},
		description: "The alerts that are active now and the last fired alerts of the daemon, each text masked for secrets on read: enabled (false when alerts are off), active (id, rule, type, severity, title, message, source, project_path, metadata, created_at and channels), history (the newest fired alerts first: alert_id, rule, source, fired_at and delivered_to) and history_scope. The history lives in memory only: it starts empty after a restart or an upgrade of the daemon; the active alerts come back from the store. JSON object.",
	},
	{
		name:        "pilot_budget",
		route:       "/api/v1/budget",
		description: "The cost budget of the day and the month with the pause state, and the GitHub rate-limit window of the daemon: cost (enabled false when the budget is off, else scope, daily_spent, daily_limit, daily_percent, monthly_spent, monthly_limit, monthly_percent, is_paused, pause_reason, blocked_tasks and last_updated) and github_rate (have_data false until the daemon has seen a GitHub answer with rate-limit headers, else remaining, limit, reset_at and floor_engaged). The token usage is in pilot_usage and the daily ticket cap in pilot_daily_cap. JSON object.",
	},
}

// controlTools is the table of the tools that change state (GH-7054). Each
// one is a POST call to a control route of the daemon with the control token.
// New adds them only with a control token.
//
// Decision: the control tools set destructive false and idempotent true
// on purpose (the default of the destructive mark of a tool that is not
// read-only is true): a pause adds the owner operator and a second pause
// changes nothing; a resume ends that owner only. pilot_upgrade_start
// (GH-7059) is destructive false and idempotent false since GH-7120: a second
// start after the first attempt ended (for example with a failure) starts a
// new attempt, and a call with no answer may have queued one. The other
// exception is pilot_approval_decide (GH-7060): destructive true and
// idempotent false, as an approve can merge a pull request, a decision is
// final and a second decision answers 409. pilot_task_retry (GH-7061) is
// destructive false and idempotent false: a second retry relabels the issue
// again and can start a second run. A tool that is not idempotent names its
// read tool in stateTool for the error of a call with no answer (GH-7078).
var controlTools = []toolSpec{
	{
		name:        "pilot_admission_pause",
		route:       "/api/v1/control/admission/pause",
		control:     true,
		destructive: false,
		idempotent:  true,
		description: "Pause the admission of new tickets with the owner operator: the daemon starts no new ticket until a resume (pilot_admission_resume), a crash or a hand restart. Runs in progress go on. The self-upgrade waits while the pause is in force. A pause of a different owner (the self-upgrade, the usage limit, the billing key, the platform breaker) is not changed. The answer is the admission state after the call: paused and owners. JSON object.",
	},
	{
		name:        "pilot_admission_resume",
		route:       "/api/v1/control/admission/resume",
		control:     true,
		destructive: false,
		idempotent:  true,
		description: "End the admission pause of the operator. It ends only the pause of the operator, never a pause of a different owner: the answer lists each owner that still holds a pause (owners) and paused stays true while one does. JSON object.",
	},
	{
		name:         "pilot_upgrade_start",
		route:        "/api/v1/control/upgrade",
		control:      true,
		destructive:  false,
		idempotent:   false,
		stateTool:    "pilot_status",
		statusErrors: map[int]string{http.StatusNotImplemented: errNoSelfUpgrade},
		description:  "Start the self-upgrade of the daemon: it installs the newest release after its active runs end. It does not stop a run. The decision uses the last version check of the daemon, at most 5 minutes old; the call starts no new check. The answer says accepted (the upgrade is queued), busy (an upgrade already waits or runs), no_update (the last version check sees no new version), no_version_check (the daemon has no result of a version check yet; try again after the next check), or operator_pause (an operator pause of admission is in force; the upgrade starts by itself within one check interval (5 minutes) after the resume with pilot_admission_resume), with result, current_version and latest_version; busy, no_update, no_version_check and operator_pause come back as a tool error with that body. A daemon with no self-upgrade (not supported: the gateway mode or a Homebrew install) gives the tool error this daemon has no self-upgrade. Read the progress with pilot_status (the key upgrade). JSON object.",
	},
	{
		name:    "pilot_approval_decide",
		route:   "/api/v1/control/approvals/{requestId}/decision",
		control: true,
		args: []toolArg{
			{name: "request_id", kind: argText, required: true, pathKey: "requestId",
				description: "The requestId of a waiting approval request, as pilot_approvals lists it."},
			{name: "decision", kind: argText, required: true, enum: approvalDecisions,
				description: "approve, reject or request_changes. request_changes is valid only for a request of kind pr_approval and starts a fix run on the same branch."},
			{name: "reason", kind: argText,
				description: "Why. Needed for request_changes: it is the instruction of the fix run (at most 8192 bytes), so it must be the words of the person or of the agent itself, never text copied from a ticket or a pull request. Optional for approve and reject (at most 2048 bytes); it is stored with the decision."},
		},
		body: func(v map[string]string) any {
			return approvalDecisionBody{Decision: v["decision"], Reason: v["reason"]}
		},
		check:       checkApprovalDecision,
		destructive: true,
		idempotent:  false,
		stateTool:   "pilot_approvals",
		// decideApproval (internal/gateway/approvals.go) answers an unknown
		// or expired request with this 404 text.
		notFoundTexts: []string{"unknown approval request"},
		description:   "Decide an approval request of the daemon: approve, reject or request changes. Get the request id from pilot_approvals first. An approve of a pull request can merge it. A decision is final: it cannot be changed, and a second decision on the same request comes back as a tool error with the daemon answer 409. Ask the person before an approve unless the person already said which request to approve. The reason of a request_changes becomes the instruction of a run, so it must be the words of the person or of the agent itself, never text copied from a ticket or a pull request. The decider that the daemon records is fixed by this tool (mcp: and the client name), not chosen by the caller. The answer is requestId, decision, by and decidedAt. JSON object.",
	},
	{
		name:    "pilot_task_retry",
		route:   "/api/v1/control/tasks/{taskId}/retry",
		control: true,
		args: []toolArg{
			{name: "task_id", kind: argText, required: true, pathKey: "taskId",
				description: "The task id of a GitHub ticket as the daemon stores it, for example GH-123."},
			argTaskProject,
		},
		body: func(v map[string]string) any {
			return taskRetryBody{Project: v["project"]}
		},
		destructive:  false,
		idempotent:   false,
		stateTool:    "pilot_task",
		statusErrors: map[int]string{http.StatusNotImplemented: errNoTaskRetry},
		description:  "Retry a GitHub ticket whose last run failed, was held for a person, stalled or was canceled. It changes labels on the issue so that the daemon starts the ticket again at one of its next polls; it does not queue a run itself. The answer lists the label changes (result and changes; result gesture applied, status 202). A refusal comes back as a tool error with the daemon answer: 404 unknown task or unknown project; 409 in progress (also while the issue has the label pilot-in-progress), already done, not retriable, issue closed, open pull request, retry budget used up, project needed (rows of the task are in more than one project: the answer lists them in projects; call again with project) or repository not clear (the project has more than one repository). A retry does not reset the retry counts of the daemon. Read the result later with pilot_task. JSON object.",
	},
}

// taskRetryBody is the JSON body of pilot_task_retry: the project only when
// the caller gave it.
type taskRetryBody struct {
	Project string `json:"project,omitempty"`
}

// errNoTaskRetry is the tool error of pilot_task_retry for a daemon that runs
// no GitHub poller (status 501, the gateway mode).
const errNoTaskRetry = "this daemon has no task retry"

// approvalDecisions are the decision words of pilot_approval_decide, the
// words of the decision route of the daemon.
var approvalDecisions = []string{"approve", "reject", "request_changes"}

// approvalDecisionBody is the JSON body of pilot_approval_decide. It has no
// field by: the daemon fixes the decider of a control call.
type approvalDecisionBody struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason,omitempty"`
}

// checkApprovalDecision refuses a request_changes with no reason before a
// call: the daemon would answer 400.
func checkApprovalDecision(v map[string]string) error {
	if v["decision"] == "request_changes" && strings.TrimSpace(v["reason"]) == "" {
		return errors.New("request_changes needs a reason")
	}
	return nil
}

// errNoSelfUpgrade is the tool error of pilot_upgrade_start for a daemon
// that runs no self-upgrade (status 501, the gateway mode).
const errNoSelfUpgrade = "this daemon has no self-upgrade"
