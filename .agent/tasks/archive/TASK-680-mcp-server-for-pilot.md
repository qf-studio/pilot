# TASK-680: MCP server for Pilot — an agent on the operator's machine connects to a running daemon and reads its state through MCP tools; the roadmap to control tools

**Status**: ✅ **COMPLETE 12-22 08:20Z, archived: the laptop of the founder reaches the box through the MCP entry since 12-15.** Before: ✅ **12-15 14:10Z: the founder's laptop runs v2.343.0 (the founder upgraded it), and the Claude Code session reaches the box through the MCP entry with the tunnel flag: after `/mcp` reconnect the tools answer, with `pilot_alerts` and `pilot_budget`; the connection stayed alive over the restart of the daemon for v2.343.0.** Before: ✅ **12-15 12:02Z: the founder's laptop runs the binary v2.342.0 (`pilot upgrade`, 2.338.1 before) and the MCP client entry of Claude Code is now `pilot mcp --tunnel-command` with the SSM port forward command, added with `pilot mcp install` (the old wrapper entry is removed). Live proof of the tunnel restart (#7045) on the laptop against the box: a status call, then a kill of the tunnel process, then the next status call answers after 1.6 seconds through a new tunnel on the same local port ("the tunnel command ended", "starting the tunnel again", "the tunnel is ready again"). A session that started before the change keeps its old server process until its MCP connection is started again.** Before: ✅ **12-14 15:41Z: box proof of the read roadmap. The release v2.342.0 (the train, 15:25Z) holds alerts, budget, the tunnel restart and HTTP `/mcp`; the box installed it at 15:37Z ("upgrade verified complete ... from=2.341.0 to=v2.342.0"). With the binary v2.342.0 through its own tunnel: 18 tools; `pilot_alerts` answers (enabled, no active alert, an empty history); `pilot_budget` answers (the cost budget is off on the box; the GitHub rate window has data); `pilot_status` shows the upgrade state `idle` with both versions. One flaw seen: for about one minute after a restart the state answer shows `"state":"off"`, because the gateway answers before the start code sets the upgrade source; no ticket yet. Open: the upgrade of the founder's laptop binary and client entry; a client proof of HTTP `/mcp` needs a daemon with a gateway token.** Before: ✅ **12-14 15:06Z: each code ticket of the route is merged: the tunnel restart (#7045, PR 7046, with the post-merge fix PR 7048) and HTTP `/mcp` (#7049, PR 7051, merged 14:57Z). Open: the release that holds alerts, budget, the tunnel restart and HTTP `/mcp`; the box proof of the new tools; the upgrade of the founder's laptop binary and client entry. The control tools are TASK-683.** Before: 🚀 **12-14 14:21Z: the founder confirmed the rule of HTTP `/mcp`: the path exists only with a gateway token (auth type api-token). The ticket is dispatched (`pilot` + `no-decompose`): [#7049](https://github.com/qf-studio/pilot/issues/7049). It needs #7045 first, because both use the round tripper field of the MCP server options.** Before: ✅ **12-14 12:39Z: laptop proof of the set-up commands with the binary v2.341.0 (a download into a temporary directory; the installed binary of the laptop is v2.338.1 and was not changed). `pilot mcp install --tunnel-command ... --dry-run` prints the claude line and the JSON entry with no token. `pilot mcp --tunnel-command` with an SSM port forward command opens its tunnel on a free port, answers initialize, lists 16 tools, and `pilot_status` returns the box version 2.341.0 with the upgrade state; at the end of stdin the command exits with code 0 and leaves no tunnel process. Open: the upgrade of the laptop binary and the change of the client entry (the founder's machine).** Before: ✅ **12-14 12:38Z: the three read tickets are merged: the upgrade state (#7035, PR 7039, released in v2.341.0; box proof 12-14: the state answer of the box has the key `upgrade` with the state `idle`), alerts (#7036, PR 7040) and budget (#7037, PR 7043); alerts and budget wait for the next release. PR 7040 was held on a conflict in `internal/gateway/server.go` with PR 7039 (both tickets ran at the same time and each added a source at the same place); the session merged main into the branch by hand, the autopilot took the pull request back and merged it. Lesson: two tickets that add a source to the gateway server run one after the other. 🚀 One ticket dispatched with the founder's go ("do what's needed to make MCP work"): `pilot mcp` starts its tunnel again when the tunnel ended ([#7045](https://github.com/qf-studio/pilot/issues/7045)). Cause: on 12-13 the SSM port forward of the laptop ended and each tool failed until a hand restart of the forward. Held: HTTP `/mcp` (M12), until the founder's answer about the token rule.** Before: 🚀 **12-13 13:35Z: three tickets dispatched with the founder's go (`pilot` + `no-decompose`): the upgrade state in the state answer ([#7035](https://github.com/qf-studio/pilot/issues/7035)), the alerts route and tool ([#7036](https://github.com/qf-studio/pilot/issues/7036)), the budget route and tool ([#7037](https://github.com/qf-studio/pilot/issues/7037), after #7036). Held: HTTP `/mcp` (M12), until the founder's question about the gateway token has its answer.** Before: 📝 **12-13 13:30Z: the release v2.340.0 is tagged by hand with the founder's go (the tunnel command, `pilot mcp install`, the three review points). Four leg texts are written after a research of the code: M9 (the upgrade state in the state answer), M10 (alerts), M11 (budget, after M10) and M12 (HTTP `/mcp`, only with a gateway token). Open: the founder's go for the dispatch, the box upgrade, the proof of `pilot mcp install` on the founder's laptop.** Before: ✅ **12-12 20:03Z: the follow-up ticket is merged and reviewed, no defect (#7028, PR 7031). On main and not released yet: the tunnel command (#7016), `pilot mcp install` (#7017) and the three review points (#7028). Open: the next release, the proof of `pilot mcp install` on the founder's laptop, then the later steps of the route (the upgrade state in the state answer, alerts and budget tools, HTTP `/mcp`, control tools).** Before: 🚀 **12-12 19:22Z: one follow-up ticket dispatched with the founder's go (`pilot` + `no-decompose`): three review points of the MCP set-up ([#7028](https://github.com/qf-studio/pilot/issues/7028)).** Before: ✅ **12-12 16:05Z: the three set-up tickets are merged and reviewed: the public docs page (#7015, PR 7022, released in v2.339.0), the tunnel command of `pilot mcp` (#7016, PR 7024) and `pilot mcp install` (#7017, PR 7026); the last two wait for the next release. The review of PR 7026 found one minor defect (the printed claude command with `--token-env` has the option -e before the server name; proved with the real command). A follow-up leg with three review points is written and waits for the founder's go.** Before: 🚀 **12-12 14:43Z: the public docs page of the MCP server is merged and reviewed, no defect (#7015, PR 7022, merged 14:41Z): the page, a section in the CLI reference, one README line and a test that keeps the tool list of the page complete. The tunnel command (#7016) runs; `pilot mcp install` (#7017) is next.** Before: 🚀 **12-12 12:40Z: three tickets dispatched with the founder's go of 12-12 (`pilot` + `no-decompose`), in this order: the page of the MCP server on the public docs site ([#7015](https://github.com/qf-studio/pilot/issues/7015)); `pilot mcp` opens its own tunnel from a tunnel command ([#7016](https://github.com/qf-studio/pilot/issues/7016)); `pilot mcp install` adds the server to an MCP client ([#7017](https://github.com/qf-studio/pilot/issues/7017)).** The founder's laptop has the server in Claude Code since 12-12 (the release binary v2.338.1 and a local helper that opens the tunnel). Before: ✅ **12-11 15:11Z: release v2.338.1 (12-11 15:04Z) holds the two follow-up tickets, and the box runs it. The box proof of the scope is done with no operator step: the start script of the box already had `--dashboard-scope all` (polling mode did not use it before), and after the upgrade the queue route gives rows of three projects. Open: the later steps of the route (the upgrade state in the state answer, alerts and budget routes, the set-up command, HTTP `/mcp`, control tools).** Before: ✅ **12-11 13:10Z: the two follow-up tickets are merged and reviewed, no defect: the token of the config stays with the gateway of the config (#7003, PR 7006) and the start flag for the dashboard scope works in polling mode (#7004, PR 7007). Open: the release that holds them (the train of 12-11 15:00Z), the founder's go for the box start with `--dashboard-scope all`, then the later steps of the route.** Before: 🚀 **12-11 11:58Z: two follow-up tickets dispatched with the founder's go (`pilot` + `no-decompose`): the token of the config stays with the gateway of the config ([#7003](https://github.com/qf-studio/pilot/issues/7003)), and the start flag for the dashboard scope works in polling mode ([#7004](https://github.com/qf-studio/pilot/issues/7004)). The second ticket has a different shape than the question to the founder: the daemon has the flag `--dashboard-scope all` and a rule that a server with a project scope serves no other project, so the ticket brings the flag to polling mode and adds no query value.** Before: ✅ **12-11 11:24Z: the founder box proof is done. A laptop session read the box (v2.338.0) through an SSM port forward with `pilot mcp --url`: 16 tools, each with the read-only mark; state, queue, history, one ticket, autopilot and the daemon log by time, component and text. Found: the queue, history and ticket tools give only the project of the dashboard (a box with several projects shows one); a ticket of a different project answers 404 without the argument project. Open: two follow-up tickets wait for the founder (the token source; all projects in the queue and history), then the later steps of the route.** Before: ✅ **12-10 13:28Z: both tickets are merged and reviewed, no defect: the command `pilot mcp` (#6997, PR 6999) and the read route for the daemon log with the tool `pilot_daemon_log` (#6998, PR 7001). Open: the release that holds them, the founder box proof through a port forward, a follow-up on the token source (waits for the founder), the later steps of the route.** Before: 🚀 **12-10 12:31Z: the command `pilot mcp` with 15 read tools is merged and reviewed, no defect (#6997, PR 6999, merged 12:30Z). The read route for the daemon log (#6998) started at 12:31Z. One finding of the review comes from the ticket text: with `--url` and no `PILOT_MCP_TOKEN`, the command sends the token of the local config to the given address; a follow-up ticket waits for the founder's go.** Before: 🚀 **12-10 11:49Z: two tickets dispatched with the founder's go (`pilot` + `no-decompose`): the command `pilot mcp` with 15 read tools ([#6997](https://github.com/qf-studio/pilot/issues/6997)), the read route for the daemon log with its tool ([#6998](https://github.com/qf-studio/pilot/issues/6998), after the first).** Before: 📝 12-10: plan written with the founder's decisions.
**Created**: 2026-12-10
**Assignee**: Navigator session (research, plan), then Pilot

---

## Context

**Problem**: an operator or an agent session that needs the state of a running daemon has no stable way to get it. On the founder box each read is a new shell script that goes through AWS SSM, greps `daemon.log`, queries the SQLite file and calls the metrics port. The session of 2026-12-09 wrote four such scripts in two hours (the upgrade lines, the liveness of a run, the cause of a closed pull request, the proof of a config value). Each new session builds the same reads again. The CLI read commands open the SQLite file directly, so a command that runs as a different user reads an empty ledger.

**Goal**: an MCP client on the operator's machine (each client that starts a local command) connects to a running Pilot daemon, local or on a remote host, and reads its state with a fixed set of tools. Read tools come first. Control tools come second, behind a separate token. Pilot gets no new auth system.

**Decisions of the founder (2026-12-10)**:

1. The server is a thin layer on the daemon API. It makes no database edit and has no second path to the SQLite file or to a log file. One source of truth stays.
2. Read tools come first. Control tools come second. More tools come later.
3. The transport is secure and easy, also when the daemon is on AWS or a similar host.
4. Pilot gets no users, no logins and no OAuth. Identity comes from layers that exist (the table below).
5. The first target is each MCP client on the operator's machine. A client that connects from the cloud (Claude on the web as a connector) is out of the first version: it needs a public HTTPS address and OAuth.

**Who proves identity**:

| Connection | Identity | New auth code in the daemon |
|---|---|---|
| `pilot mcp` on the machine of the daemon | The OS user that starts the command, plus the token of the config when one is set | None |
| `pilot mcp` on the operator's machine, the daemon on a remote host | The tunnel (AWS IAM for an SSM port forward, or SSH keys), plus the bearer token of the gateway | None |
| HTTP `/mcp` on the gateway (later stage) | The bearer token of the gateway (`auth.type: api-token`) | One rule: the route does not exist with an empty token |
| A cloud client (later, a separate decision) | The console, which has a user login and a proxy to the daemon | None in the daemon |

**The shape**: the command `pilot mcp` is an MCP server over stdio and a CLIENT of the daemon API. It gets the address of the daemon from the config or from a flag. For a daemon on AWS, the operator starts an SSM port forward of the gateway port and gives `pilot mcp` the local address. The command opens no database and no log file. Each tool maps to one route of the API.

**Facts from the research (2026-12-10, origin/main)**:

- The repository has no MCP server code, no MCP client code and no MCP dependency. No earlier task or decision is about an MCP server. The only MCP item is the config key `claude_code.mcp_config_path`, which the executor passes to an agent run; its default is empty on purpose (GH-2432).
- The routes of the API are registered in `internal/gateway/server.go` on the API mux: status, queue, history, logs, metrics, autopilot, approvals, executions (one row, its events, usage, daily-cap), tasks (one ticket, its events), briefs, docs (tree, file, summary, search). The route `/api/v1/tasks` with no ticket is a placeholder with an empty list.
- The route `/api/v1/logs` serves the table `execution_logs` (the function handleDashboardLogs in `internal/gateway/dashboard.go`), not the daemon log file. The lines of the self-upgrade, of the size limit and of the poller exist only in the daemon log file.
- The answer of `/api/v1/status` holds the version, the adapter health and the admission state (`admission_paused`, `admission_pause_owners`, `admission_resumes_at`). It holds no upgrade state.
- Auth: one bearer token (`internal/gateway/auth.go`). With an empty token, GatewayAuthConfig returns nil and the API is open; the loopback bind is the only protection. The middleware wraps only `/api/v1/`. The type Token has a scope check that no code calls. The API has no organisation concept.
- The CLI has one function that calls the daemon over HTTP with the token: fetchStatusBody in `cmd/pilot/commands.go`, with the address from gatewayBaseURL in `cmd/pilot/billing_mode.go`. The commands `pilot logs`, `pilot metrics`, `pilot budget` and `pilot trace` open the SQLite file directly.
- Redaction: the functions Redact and RedactBytes in `internal/executor/secretpatterns/patterns.go` mask known shapes and each configured secret value. The log writer calls them when it writes a line (`internal/logging/logging.go`). The gateway handlers do not call them when they read.
- Control: only the approval decision has a route. The admission pause and the self-upgrade have internal triggers only. `pilot task cancel` refuses a run that is in progress; the daemon keeps no handle to stop it.
- The Go library: the module github.com/modelcontextprotocol/go-sdk has the version v1.9.1 (read from the module proxy on 2026-12-10). It needs Go 1.25.0, the same as this repository. Its package mcp has a server, a stdio transport, in-memory transports for tests, a streamable HTTP handler and a read-only mark for a tool.
- With `run_as_user`, the firewall of the box closes the gateway port to the agent user, and a preflight probe proves it (`internal/executor/agent_command.go`). An agent run thus cannot reach the API that `pilot mcp` calls.

---

## Known Pitfalls & Patterns

- **PITFALL** (95%, mem-300): an agent session with the uid of the daemon read each secret of the daemon (2026-08-03), and a secret in a URL went into 134 log lines. → No tool takes a file path, no tool returns a config value, the token goes in a header, and the daemon log route redacts each line again when it reads (leg M2).
- **PITFALL** (ssm-runs-as-root-cli-reads-empty-ledger): a CLI command that opens the SQLite file as a different user reads an empty ledger. → `pilot mcp` opens no store; each tool calls the daemon (leg M1).
- **PITFALL** (base-presence gate): the daemon reads each backticked token of the shape `x/y.ext` in a ticket text as a file that must exist on main. → The leg texts put only existing files in backticks.
- **RISK** (this plan): ticket text and run output come back through the read tools. An agent that also holds control tools can act on that text. → The control stage uses a separate token, and each tool of the first version carries the read-only mark.
- **RISK** (this plan): an agent run of Pilot that gets this server can read other runs. → The server never goes into `claude_code.mcp_config_path`; `pilot mcp` refuses to start inside an agent run (leg M1); the firewall of `run_as_user` is the main barrier.

---

## Acceptance Criteria

- [ ] An MCP client on a laptop, through an SSM port forward to the founder box, gets the queue, the run history, one run with its error text, the autopilot pull requests and the admission state, with no SSM script.
- [ ] The same client gets lines of the daemon log by time, level, component and ticket.
- [ ] A secret canary in a line of the daemon log comes back masked.
- [ ] `pilot mcp` opens no SQLite file and no log file (proved by a test and by a read of the code).
- [ ] `pilot mcp` refuses to start inside an agent run.
- [ ] The answer of each tool has a size limit, and a cut answer says so.

---

## Route

### Phase 1: Read tools over stdio
- [x] 1. The command `pilot mcp` gives an MCP client the read tools for the routes that exist: state, queue, history, runs, tickets, autopilot, usage, approvals, briefs, docs search (#6997)
- [x] 2. The founder box proof: a laptop session reads the box through an SSM port forward; the check also shows whether the gateway of the box has a token (operator and session, needs 1)

### Phase 2: The read gaps of the API
- [x] 3. A new read route gives lines of the daemon log by time, level, component and ticket, with redaction on read, and a tool calls it (#6998, needs 1)
- [x] 4. The state answer shows the upgrade state: the version that waits, the drain, the run that it waits for (#7035, needs 1)
- [x] 5. A read route and a tool for the active alerts and the last fired alerts (#7036, needs 1)
- [x] 5e. A read route and a tool for the cost budget and the GitHub rate-limit window (#7037, needs 5)
- [x] 5a. The command `pilot mcp` sends the token of the config only to the gateway of the config (#7003)
- [x] 5b. The start flag for the dashboard scope works in polling mode, so a daemon with several projects can serve all of them in the queue, history and ticket routes (#7004)
- [x] 5c. The founder box serves all projects in the queue, history and ticket routes (no operator step was necessary: its start command already had the flag)

### Phase 3: Easy set-up
- [x] 5d. The public docs site gets a page for the MCP server and a section for the command; a test keeps the tool list of the page complete (#7015)
- [x] 6a. `pilot mcp` opens its own tunnel to a remote daemon from a tunnel command with a free local port, and stops it at the end (#7016, needs 5d)
- [x] 6b. `pilot mcp install` adds the server to an MCP client: it prints the entry or runs the add command of Claude Code (#7017, needs 6a)
- [x] 6c. Three review points of the set-up tickets: the env option of the printed command after the server name, no signal to an ended process group, a docs sentence on a token in the shell history (#7028, needs 6b)
- [x] 6d. `pilot mcp` starts its tunnel again at the next tool call when the tunnel ended (#7045, needs 6a)
- [x] 7. HTTP `/mcp` on the gateway for a client that cannot start a command; the route does not exist with an empty token (#7049, needs 1, 6d)

### Phase 4: Control tools (a second task, after one week of use of phase 1)
- [ ] 8. New API routes and tools: pause and resume of admission, start of the upgrade, retry of a ticket, the approval decision; a separate control token; one audit line for each call (the plan is TASK-683)

### Later (each a separate decision)
- [ ] 9. A connector for a cloud client through the console (public HTTPS and OAuth in the console, not in the daemon)
- [ ] 10. Stop of a run that is in progress (the daemon needs a handle of the run first)

### Side tracks
- [x] The ports of the box (read 12-11): the gateway listens on 127.0.0.1:9091 (`gateway.port` of the box config); 9090 is the code default and no process listens there. The auth type of the box is `claude-code` (loopback callers only, no token); a call through the port forward arrives from loopback and gets status 200

### Waits for you
- (nothing)

---

## Founder box proof (2026-12-11 11:23Z)

The set-up: an SSM port forward from the local port 19091 to the port 9091 of the box (document AWS-StartPortForwardingSession), and the binary of main with `pilot mcp --url` on the local address. No token and no SSH server were necessary.

- The server answers the handshake and lists 16 tools; each one has the read-only mark.
- `pilot_status` gives the version 2.338.0 and the admission state. `pilot_task` gives the run story of GH-6998. `pilot_autopilot` gives the state of autopilot.
- `pilot_daemon_log` with a time range and the component self-upgrade gives the upgrade lines of 12-10 15:07Z; with a text filter it gives the gate line with `size_floor_threshold=1000` of PR 6999.
- A bad id gives the tool error "invalid id" with no call; a bad level gives "daemon answered 400: malformed level".
- Not proved on the box: the secret canary (the session makes no write on the box; the unit test of PR 7001 covers it) and the refusal inside an agent run (the unit test of PR 6999 covers it).
- **Gap found:** `pilot_queue` gives 50 rows, all of the project of the dashboard; a ticket that ran in a different project at the same time is not in the list. `pilot_history` has the same scope. `pilot_task` for a ticket of a different project answers 404 without the argument project.

---

## Legs

Two tickets. M2 adds a tool to the tool table of M1, so M2 runs after M1.

### LEG M1 — repo: qf-studio/pilot — title: feat(cli): the command pilot mcp gives an MCP client read tools for the state of a running daemon — a stdio server that calls the daemon API and opens no store

probe: present qf-studio/pilot func[[:space:]]gatewayBaseURL\(cfg
probe: present qf-studio/pilot func[[:space:]]fetchStatusBody\(baseURL
probe: present qf-studio/pilot apiMux\.HandleFunc\("GET[[:space:]]/api/v1/executions/\{id\}"
probe: absent  qf-studio/pilot func[[:space:]]newMcpCm[d]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-680. An operator or an agent session reads the state of a running daemon with shell scripts today. This issue adds a Model Context Protocol (MCP) server as a CLI command. An MCP client (a coding agent on the operator's machine) starts the command and gets a fixed set of read tools.

The command is a CLIENT of the daemon API. It does not open the SQLite store, a log file or a project directory. The daemon API is registered in `internal/gateway/server.go` on the API mux, behind the bearer middleware of `internal/gateway/auth.go`. The CLI already calls one route this way: the function fetchStatusBody in `cmd/pilot/commands.go` sends the token of cfg.GatewayAuthConfig() to the address of gatewayBaseURL (`cmd/pilot/billing_mode.go`).

For a daemon on a remote host, the operator forwards the gateway port to the local machine and gives the command the local address. For this reason the address and the token can come from a flag and from the environment, not only from the config.

The MCP library is the module github.com/modelcontextprotocol/go-sdk, version v1.9.1 (it needs Go 1.25.0, as this repository does). Read the documentation of its package mcp before you write code: it has a server type, a stdio transport, in-memory transports for tests and a read-only mark in the tool annotations. Do not write a protocol implementation by hand and do not use a different MCP library.

## Scope

1. `go.mod` and `go.sum`: add the module github.com/modelcontextprotocol/go-sdk at v1.9.1.
2. A new package internal/mcpserver. It holds the tool table, the HTTP caller and the function that builds the MCP server. It imports no package of this repository except the version value that it gets as an argument. It must not import internal/memory.
3. The tool table is one list of entries; each entry has a tool name, a description for the agent, the route, and its arguments. One generic function calls the route for each entry. The first version has exactly these tools (each one is a GET call):

   | Tool name | Route | Arguments |
   |---|---|---|
   | pilot_status | /api/v1/status | none |
   | pilot_queue | /api/v1/queue | none |
   | pilot_history | /api/v1/history | limit (optional number) |
   | pilot_run_logs | /api/v1/logs | limit (optional number) |
   | pilot_metrics | /api/v1/metrics | none |
   | pilot_autopilot | /api/v1/autopilot | none |
   | pilot_execution | /api/v1/executions/{id} | id (needed) |
   | pilot_execution_events | /api/v1/executions/{id}/events | id (needed) |
   | pilot_task | /api/v1/tasks/{taskId} | task_id (needed), project (optional) |
   | pilot_task_events | /api/v1/tasks/{taskId}/events | task_id (needed), project (optional) |
   | pilot_usage | /api/v1/executions/usage | since (optional text) |
   | pilot_daily_cap | /api/v1/executions/daily-cap | none |
   | pilot_approvals | /api/v1/approvals | none |
   | pilot_briefs | /api/v1/briefs | kind (optional), limit (optional number) |
   | pilot_docs_search | /api/v1/docs/search | q (needed), project (optional), limit (optional number) |

   Read each handler in the package internal/gateway and write the description of the tool from what the route returns. Pass an optional argument as a query value only when the caller gave it.
4. Each tool carries the read-only mark of the library. No tool in this issue changes state. No tool has an argument that is a file path or a URL.
5. An argument that goes into the path of a route (id, task_id) is escaped with url.PathEscape. A value that is empty or holds a slash gives a tool error with the text "invalid id", and no HTTP call.
6. The HTTP caller: a timeout of 15 seconds; the header Authorization with the bearer token when a token is set; no token in the URL. The answer of the tool is the body of the route as text. A body larger than 256 KB (a constant with a comment) is cut at 256 KB, and the tool adds a last line "[answer cut at 256 KB]".
7. Errors come back as a tool error (the error mark of the library), not as a crash of the server:
   - The daemon does not answer: "daemon not reachable at ADDRESS" with the address.
   - Status 401 or 403: "the daemon refused the token".
   - Each other status that is not 200: "daemon answered STATUS" with the number and the first 500 characters of the body.
   The token is in no error text and in no log line.
8. A new file in cmd/pilot with the command `pilot mcp` (the constructor newMcpCmd, added to the command list of the root command in `cmd/pilot/main.go`):
   - The flag --url gives the address of the daemon. Without it, the environment value PILOT_MCP_URL applies. Without both, the address is gatewayBaseURL of the loaded config.
   - The token is the environment value PILOT_MCP_TOKEN when it is set; else the token of cfg.GatewayAuthConfig() when that is not nil; else no token. The command has no flag for the token (a flag value shows in the process list).
   - With --url or PILOT_MCP_URL, a config file that is absent is not an error.
   - The command serves the MCP server on stdin and stdout until the client closes the stream.
   - Only protocol messages go to stdout. Each log line and each message of the command goes to stderr. Check that the persistent pre-run of the root command prints nothing to stdout for this command.
   - When the environment holds PILOT_EXECUTOR (the mark of an agent run of Pilot), the command ends with exit code 1 and the text "pilot mcp does not run inside a Pilot agent run" on stderr.
9. The server name is "pilot" and its version is the version of the binary.
10. `.agent/system/FEATURE-MATRIX.md`: a new row "MCP server (read tools)" with the command, the tool names and the rule that the command calls the daemon API only.
11. Tests, table-driven:
    - Package internal/mcpserver, with a fake daemon from httptest and the in-memory transports of the library (a real client session against the server). Test names begin with TestMCPServer. Cases: the tool list has exactly the 15 names of the table and each one has the read-only mark; pilot_status returns the body of the fake route; pilot_history with limit 3 sends the query value limit=3 and without limit sends no query value; pilot_execution with the id "abc" calls the right path; an id with a slash and an empty id give the tool error "invalid id" and the fake daemon gets no call; a set token arrives in the header Authorization and no token gives no such header; status 401 gives the text "the daemon refused the token"; status 500 gives the status number and the start of the body; a closed fake daemon gives the text "daemon not reachable at"; a body of 300 KB comes back cut with the last line; the token is in no error text.
    - Package cmd/pilot: the order of the address sources (flag, environment, config); the order of the token sources; the refusal with PILOT_EXECUTOR set. Test names begin with TestMcpCmd.
    - One test reads the import list of the package internal/mcpserver (go/parser or `go list`) and fails when it holds internal/memory or database/sql.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/mcpserver/ ./cmd/pilot/ -run 'MCPServer|McpCmd'` passes; paste the output into the PR body.
- [ ] Put the token into the URL as a query value in place of the header -> the header case fails
- [ ] Remove the check of the id -> the case of the id with a slash fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A tool that changes state (pause, upgrade, retry, approve, cancel). A tool that reads the daemon log file (a second issue adds a route and a tool). The docs routes tree, file and summary. An HTTP transport for the MCP server and a route on the gateway. A command that writes a client entry. A change of a gateway handler or of the auth middleware. A tunnel or an SSH call from the command. Prompts and resources of MCP.

## Refs

- Navigator TASK-680 in this repo

---

### LEG M2 — repo: qf-studio/pilot — title: feat(gateway): a read-only route gives lines of the daemon log by time, level, component and ticket — each line is redacted again on read, and pilot mcp gets a tool for it

probe: present qf-studio/pilot func[[:space:]]DefaultDaemonLogPath\(
probe: present qf-studio/pilot func[[:space:]]RedactBytes\(
probe: present qf-studio/pilot apiMux\.HandleFunc\("/api/v1/logs"
probe: absent  qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]handleDaemonLo[g]\(

Depends on: #{{M1}}

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It needs #{{M1}} merged first (the package internal/mcpserver and its tool table).

Navigator TASK-680. The daemon writes its log to a file (the default path comes from DefaultDaemonLogPath in `internal/logging/logging.go`; the config value logging.dashboard_log can name a different file or the word off; the function setupDashboardLogging in `cmd/pilot/main.go` applies it). Lines of the self-upgrade, of the poller, of the merge gates and of the dispatcher exist only in this file. The route /api/v1/logs serves a database table, a different set of data. An operator reads the file with a shell script today.

Each line is one record of the text handler of log/slog: it starts with time=, then level=, then msg=, then more pairs of key and value (component=, task_id=, pr= and others). The time is in the RFC 3339 form with a fraction and the letter Z.

The log writer masks secrets when it writes a line (the redacting writer in `internal/logging/logging.go`, with the functions of `internal/executor/secretpatterns/patterns.go`). Lines from before a secret value was registered can hold that value. For this reason the new route masks each line again when it reads.

The route is on the API mux, behind the bearer middleware, as the other read routes. The caller gives no file path: the daemon reads only its own log file.

## Scope

1. The gateway server gets the path of the daemon log file from the start code, with a setter in the style of the other setters of the server. The start code in `cmd/pilot/main.go` passes the path that setupDashboardLogging uses. With the value off, or with no path, the route answers status 503 with the text "daemon log file not configured".
2. `internal/gateway/server.go`: register GET /api/v1/daemon-log beside the route /api/v1/logs, with the handler handleDaemonLog. Put the handler in a new file of the package internal/gateway.
3. Query values, all optional:
   - since and until: a time in the RFC 3339 form. A value that does not parse gives status 400 with the text "malformed time". Without since, the start is 15 minutes before now.
   - level: one of debug, info, warn, error (no difference between capital and small letters). The answer holds lines of this level and of each higher level. Another value gives 400 with the text "malformed level".
   - component: an exact match with the value of the pair component=.
   - task: an exact match with the value of the pair task_id=.
   - contains: a plain text of at most 200 characters, not a pattern, with no difference between capital and small letters. A longer value gives 400.
   - limit: a number from 1 to 500; without it, 100. Not a number or below 1 gives 400 with the text "malformed limit". A value above 500 means 500.
4. The read: the handler opens the file for read only and reads at most the last 32 MB (a constant with a comment). It starts at the first full line inside that range. It does not follow a rotated file. It keeps the LAST limit lines that match, in the order of the file.
5. The parse of a line reads the pairs time=, level=, msg=, component= and task_id=. A value in double quotes can hold spaces and escaped quotes. A line that has no pair time= at its start (a part of a panic text, for example) matches only a request with no filter of level, component or task, and it takes the time of the line before it.
6. Each line of the answer goes through RedactBytes before it is written, and it is cut to 2000 characters (runes).
7. The answer, written as JSON: lines (a list of texts, an empty list and not null when nothing matches), truncated (true when more lines matched than the limit, or when the range of 32 MB cut the search before the time since), from and to (the time of the first and of the last line of the answer, empty texts when the list is empty).
8. Only GET; another method gives 405.
9. The package internal/mcpserver: one new entry of the tool table with the name pilot_daemon_log, the route /api/v1/daemon-log and the arguments since, until, level, component, task, contains and limit, all optional. The description tells the agent that the default range is the last 15 minutes and that the answer holds the last lines that match.
10. `.agent/system/FEATURE-MATRIX.md`: a new row "Daemon log read" with the route, the query values, the limits and the rule of the redaction on read; the row of the MCP server names the new tool.
11. Tests, table-driven, with a log file that the test writes into a temporary directory:
    - Test names begin with TestHandleDaemonLog. Cases: no filter gives the lines of the last 15 minutes; since and until cut the range; level warn gives lines of warn and error and no line of info; component and task match exactly (the component "auto" does not match "autopilot"); contains finds text in a different letter case; limit 2 with five matches gives the last two and truncated true; limit 0, limit "x", a bad time and a bad level give 400; a value in quotes with a space parses; a line with no time at its start is in the answer of a request with no filter and not in the answer of a request with level error; a line of 5000 characters is cut to 2000; a secret value that the test registers with RegisterSecretValues AFTER the line is in the file comes back masked; no log path gives 503; the method POST gives 405; a file that does not exist gives 200 with an empty list; a file larger than the read range starts at a full line (use a small range through a variable of the package that the test sets).
    - The test of the tool list in the package internal/mcpserver expects 16 names. A new case proves that pilot_daemon_log sends each given argument as a query value.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/gateway/ ./internal/mcpserver/ -run 'DaemonLog|MCPServer'` passes; paste the output into the PR body.
- [ ] Remove the call of RedactBytes on the read path -> the case of the secret that was registered late fails
- [ ] Read from the start of the file in place of the last range -> the case of the large file fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A query value that names a file. A read of rotated files. A stream of new lines (follow mode). A pattern search. A change of the route /api/v1/logs or of the log writer. A change of the auth middleware. A tool that changes state.

## Refs

- Navigator TASK-680 in this repo

---

### LEG M3 — repo: qf-studio/pilot — title: fix(cli): pilot mcp sends the token of the config only to the gateway of the config — with an address from the flag or the environment only PILOT_MCP_TOKEN applies

probe: present qf-studio/pilot func[[:space:]]resolveMcpTarget\(flagURL
probe: present qf-studio/pilot func[[:space:]]TestMcpCmdTokenOrder\(
probe: absent  qf-studio/pilot func[[:space:]]TestMcpCmdConfigTokenStaysWithConfigAddres[s]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-680. The command `pilot mcp` (the file `cmd/pilot/mcp.go`, GH-6997) is an MCP server that calls the API of a running daemon. The function resolveMcpTarget picks the address (the flag --url, then the environment value PILOT_MCP_URL, then the gateway of the config) and the token (the environment value PILOT_MCP_TOKEN, then the token of cfg.GatewayAuthConfig()).

The defect: when the address comes from the flag or from the environment and PILOT_MCP_TOKEN is not set, the function loads the local config and sends its token to the given address. The token of the local daemon then goes to a different daemon (for example to a remote daemon behind a port forward, or to an address that a person typed wrong). A token belongs to one daemon.

## Scope

1. `cmd/pilot/mcp.go`, the function resolveMcpTarget: the token of the config applies only when the address also comes from the config. When the address comes from the flag or from PILOT_MCP_URL, the token is PILOT_MCP_TOKEN or no token, and the config file is not loaded at all.
2. The long help text of the command says this rule in one sentence.
3. The comment of resolveMcpTarget says the rule and the reason (a token belongs to one daemon).
4. Tests in `cmd/pilot/mcp_test.go`, table-driven. Change the cases of TestMcpCmdTokenOrder that expect the old rule. A new test with the name TestMcpCmdConfigTokenStaysWithConfigAddress, with a config file that holds an api-token: the address from the flag and no PILOT_MCP_TOKEN gives an empty token; the address from PILOT_MCP_URL and no PILOT_MCP_TOKEN gives an empty token; the address from the flag with PILOT_MCP_TOKEN gives the environment token; no flag and no PILOT_MCP_URL gives the address of the config and the token of the config; no flag, no PILOT_MCP_URL and PILOT_MCP_TOKEN set gives the address of the config and the environment token; the address from the flag with a config file that does not parse gives no error (the file is not read).
5. `.agent/system/FEATURE-MATRIX.md`: the row of the MCP server says the token rule in one sentence.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./cmd/pilot/ -run 'McpCmd'` passes; paste the output into the PR body.
- [ ] Load the config token for an address from the flag again -> the first case of the new test fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A flag for the token. A change of the address order. A change of the package internal/mcpserver or of a gateway handler. A token file.

## Refs

- Navigator TASK-680 in this repo

---

### LEG M4 — repo: qf-studio/pilot — title: fix(start): the flag --dashboard-scope works in polling mode — with the value all the queue, history and ticket routes of the gateway serve every project of the daemon

probe: present qf-studio/pilot func[[:space:]]scopedProjectPath\(scope,
probe: present qf-studio/pilot gwServer\.SetDashboardProjectPath\(projectPath\)
probe: present qf-studio/pilot func[[:space:]]runPollingMode\(cmd
probe: absent  qf-studio/pilot gwServer\.SetDashboardProjectPath\(scopedProjectPat[h]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-680. The gateway routes for the queue, the history, the metrics and one ticket (`internal/gateway/dashboard.go`, `internal/gateway/run_story.go`, `internal/gateway/events.go`) serve one project when the server has a project path (SetDashboardProjectPath), and every project when that path is empty. The start flag --dashboard-scope chooses this: the value project (the default) gives the project path, the value all gives the empty path. The function scopedProjectPath in `cmd/pilot/commands.go` maps the flag (GH-3534).

The defect: only the gateway mode of the start command uses the flag. The function runPollingMode in `cmd/pilot/main.go` does not get the flag value and always calls SetDashboardProjectPath with the project path. A daemon that runs several projects in polling mode thus shows only one project in the queue and history routes, with each value of the flag. Found on 2026-12-11: an MCP client that read such a daemon got 50 queue rows of one project, and a ticket of a different project answered 404.

The rule that stays: a server with a project path never serves a different project, whatever the caller asks. This issue changes no handler; it only brings the flag to the second start site.

## Scope

1. `cmd/pilot/main.go`: runPollingMode gets the value of the flag --dashboard-scope (a new argument, or the scoped path that the caller computes with scopedProjectPath). The gateway server of polling mode gets SetDashboardProjectPath with the result of scopedProjectPath, as the gateway mode does.
2. Read each other use of the project path inside runPollingMode that feeds a dashboard view (the model of the terminal dashboard, the metrics of the dashboard). Give them the scoped path when the gateway mode gives its dashboard the scoped path, so the two modes behave the same. Do NOT change a use of the project path that is not a dashboard view (the executor, the poller, the docs routes, the git graph, the chat).
3. With the default value project, the behaviour of polling mode does not change.
4. The help text of the flag says: "Scope the dashboard and the gateway routes for queue, history, metrics and tickets: project (current project only) or all (all projects)". The docs file `docs/content/cli/commands.mdx` gets the same text in its row.
5. Tests: the wiring is hard to reach in a unit test of the full start. Put the choice into a small function that both start sites call, and test it table-driven in `cmd/pilot/scope_test.go` (test name TestDashboardScopeBothModes or a case table in the existing test): the value all gives the empty path for both sites; the value project and the empty value give the project path. A test in the package internal/gateway with the name TestHandleDashboardQueue_AllProjects: a store with rows of two projects and a server with an empty project path gives the rows of both projects in the queue and in the history, and the ticket route finds a ticket of the second project with the query value project; the same server with the path of the first project gives only its rows and answers 404 for the ticket of the second project, also with the query value project.
6. `.agent/system/FEATURE-MATRIX.md`: the row that names the flag --dashboard-scope, or the row of the dashboard routes when no row names the flag, says that the flag works in both start modes.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./cmd/pilot/ ./internal/gateway/ -run 'Scope|DashboardQueue'` passes; paste the output into the PR body.
- [ ] Give the gateway server of polling mode the project path with no call of the scope function -> the test of the two sites fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A query value that opens every project on a server with a project path. A change of a gateway handler or of a store query. A change of the default value of the flag. A config key for the scope. The start script of a host.

## Refs

- Navigator TASK-680 in this repo

---

### LEG M7 — repo: qf-studio/pilot — title: docs(mcp): a page for the MCP server on the docs site — what it is, each tool, the set-up for a local and a remote daemon, the token rule; a test keeps the tool list of the page complete

probe: present qf-studio/pilot func[[:space:]]newMcpCmd\(\)
probe: present qf-studio/pilot name:[[:space:]]+"pilot_daemon_log"
probe: absent  qf-studio/pilot func[[:space:]]TestMCPServerDocsListEachToo[l]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-680. The daemon has an MCP server since v2.338.0: the command `pilot mcp` (`cmd/pilot/mcp.go`) serves read tools on stdin and stdout and calls the API of a running daemon; the tool table is in `internal/mcpserver/tools.go`. The public docs site (the directory docs/content, Nextra pages in MDX) does not name the feature: no page, no section in `docs/content/cli/commands.mdx`, no entry in `docs/content/features/_meta.js`. The only description is one row of `.agent/system/FEATURE-MATRIX.md`, which is not public docs.

Read the code before you write. Each statement of the page must be true for the code of this checkout: `cmd/pilot/mcp.go` (the flags, the environment values, the order of the address sources, the token rule, the refusal inside an agent run), `internal/mcpserver/tools.go` (each tool, its route and its arguments), `internal/mcpserver/caller.go` (the timeout, the size limit of an answer, the error texts) and `internal/gateway/auth.go` (the auth types of the gateway). Do not describe a flag or a subcommand that the code does not have.

## Scope

1. A new page in the directory docs/content/features with the file name mcp-server.mdx, and an entry in `docs/content/features/_meta.js` with the key mcp-server and the title "MCP Server", after the entry of the hooks page. Follow the front matter and the heading style of `docs/content/features/hot-upgrade.mdx`.
2. The sections of the page, in this order:
   - What it is: an MCP server that gives an agent (Claude Code, Claude desktop with a local server entry, Cursor and each other MCP client that starts a local command) read tools for the state of a running daemon. It is a client of the daemon API; it opens no database and no log file; no tool changes state.
   - Requirements: the version of Pilot that has the command (v2.338.0), and a daemon that runs.
   - Quick start for a daemon on the same machine: the command to add the server to Claude Code (claude mcp add with the name pilot, two hyphens, then pilot mcp), and the JSON entry for a client that reads an mcpServers block.
   - A daemon on a remote host: the daemon listens on loopback; forward its gateway port to the local machine and give the local address with the flag --url. Two examples with placeholder words (HOST, INSTANCE_ID, REGION, the gateway port of the config): an SSH local forward and an AWS SSM port forward session. State that the tunnel must be open before the client starts the server.
   - Address and token: a table of the sources in their order (the flag, PILOT_MCP_URL, the gateway of the config; PILOT_MCP_TOKEN, the token of the config). State the rule that the token of the config goes only to the gateway of the config, and that no flag takes a token. Show how a client entry sets PILOT_MCP_TOKEN in its env block, with a placeholder value.
   - Tools: a table with one row for each tool of the tool table: the name, what it returns in one sentence, its arguments. Then a short note for the daemon log tool: the default range, the filters, the limit, and that each line is masked for secrets again on read.
   - Limits and errors: the timeout of one call, the size limit of an answer and its last line, and the tool error texts with their meaning (the daemon is not reachable; the daemon refused the token; the daemon answered a status).
   - Several projects: the queue, history and ticket tools serve one project or all, as the start flag --dashboard-scope of the daemon says; link the flag in `docs/content/cli/commands.mdx`.
   - Security: read only; the token is never in a URL or an argument; ticket text and run output come back through the tools, so treat the answers as untrusted text; the command refuses to start inside an agent run of Pilot; the server is not for the MCP config of the agent runs.
3. `docs/content/cli/commands.mdx`: a new section for the command pilot mcp, in the shape of the other command sections (synopsis, a flag table, the environment values, one example), with a link to the new page. Place it in the alphabetical position that the file uses, or after the section of the command pilot logs when the file is not alphabetical.
4. `README.md`: when the file has a feature list, one line for the MCP server with a link to the page. When it has none, do not change the file.
5. A new test in the package internal/mcpserver with the name TestMCPServerDocsListEachTool: it reads the new page (a path relative to the package directory) and fails with the list of missing names when a tool name of the tool table is not in the page. The test also fails when the page holds a text of the shape pilot_ followed by a word that is not a tool of the table (a tool that the page names and the code does not have). It skips with a clear message only when the directory docs does not exist beside the module root.
6. `.agent/system/FEATURE-MATRIX.md`: the row of the MCP server gets the path of the docs page.
7. Use plain text for a placeholder; no real host name, account, instance id or token. A token example is the text your-token.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/mcpserver/ -run 'MCPServer'` passes; paste the output into the PR body.
- [ ] Remove one tool row from the page -> the test TestMCPServerDocsListEachTool fails and names the tool
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A change of the code of the command or of the tool table. A flag or a subcommand that does not exist yet (a tunnel command, an install subcommand); later issues add them and update the page. A page for an HTTP transport. Screenshots. A blog text.

## Refs

- Navigator TASK-680 in this repo

---

### LEG M5 — repo: qf-studio/pilot — title: feat(cli): pilot mcp opens its own tunnel to a remote daemon — the flag --tunnel-command starts a port forward on a free local port and stops it at the end

probe: present qf-studio/pilot func[[:space:]]resolveMcpTarget\(flagURL
probe: present qf-studio/pilot func[[:space:]]serveMcp\(ctx
probe: present qf-studio/pilot func[[:space:]]checkMcpURL\(raw
probe: absent  qf-studio/pilot func[[:space:]]startMcpTunne[l]\(

Depends on: #{{M7}}

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It needs #{{M7}} merged first (the docs page of the MCP server and the section of the command in the CLI docs).

Navigator TASK-680. The command `pilot mcp` (`cmd/pilot/mcp.go`) is an MCP server on stdin and stdout that calls the API of a running daemon. For a daemon on a remote host the person opens a port forward by hand today (for example an AWS SSM session, an SSH local forward or a kubectl port-forward) and gives the command the local address with the flag --url. An MCP client starts the command by itself, so the manual step fails each time the person forgets the tunnel.

This issue lets the command own the tunnel. The person gives the tunnel command one time, as a text with the placeholder {port}. The command picks a free local port, starts the tunnel, waits until the daemon answers, serves, and stops the tunnel when it ends. Each MCP client thus has its own tunnel on its own port; two clients do not share or break a tunnel.

Only protocol messages go to stdout of `pilot mcp`. The tunnel process must never write to that stdout.

The package internal/executor has a pattern for a child process in its own process group (`internal/executor/process_group.go`). The release builds a Windows binary; the code of this issue must compile there.

## Scope

1. `cmd/pilot/mcp.go`: a new flag --tunnel-command (a text) and the environment value PILOT_MCP_TUNNEL_COMMAND as its fallback. Rules:
   - The flag --tunnel-command and an address (the flag --url or PILOT_MCP_URL) together are an error with the text "use --url or --tunnel-command, not both".
   - The text must hold the placeholder {port} at least one time, else the error is "the tunnel command needs the placeholder {port}".
   - With a tunnel command the daemon address is http://127.0.0.1:PORT with the chosen port, the config file is not read, and the token is PILOT_MCP_TOKEN or none (the rule of an address from the flag).
   - Two more flags: --tunnel-timeout (a duration, default 30s, the wait for the daemon) and --tunnel-remote-check (a route path, default /api/v1/status, the route that the wait calls).
2. A new function with the name startMcpTunnel (in a new file of cmd/pilot, with the helpers that it needs):
   - It picks a free local port: listen on 127.0.0.1:0, read the port, close the listener.
   - It replaces each {port} in the text and starts the result with the shell of the system (sh -c on unix). The process gets its own process group where the system has that concept. Its stdin is empty. Its stdout and stderr go to the stderr of `pilot mcp`, each line with the prefix "tunnel: ".
   - It calls the check route on the local address each 500 ms until an HTTP answer of ANY status arrives (the token is not sent in this check), the timeout ends, or the tunnel process ends. A timeout gives the error "no answer from the daemon through the tunnel after DURATION". An early end of the process gives the error "the tunnel command ended with STATUS before the daemon answered".
   - It returns the address and a stop function. The stop function ends the process group (a terminate signal, then a kill after 3 seconds) and is safe to call two times.
   - On a system with no process groups the stop function kills the process only. Put the system-specific part into files with build tags, as the package internal/executor does.
3. The run of the command: with a tunnel command, start the tunnel before serveMcp and call the stop function when serveMcp returns, also on a signal and on an error. When the tunnel process ends while the server runs, one line "tunnel: the tunnel command ended" goes to stderr; the server keeps its stream open, and a later tool call gives the existing tool error "daemon not reachable at ADDRESS".
4. The refusal inside an agent run (PILOT_EXECUTOR) comes before each tunnel step.
5. The long help text of the command gets one example with an SSH local forward and one with an AWS SSM port forward, both with {port}. Use the placeholder words HOST and INSTANCE_ID; no real name.
6. Docs: `.agent/system/FEATURE-MATRIX.md`, the row of the MCP server, names the flag and the rule "one tunnel for each client, stopped at the end". The section of the command pilot mcp in `docs/content/cli/commands.mdx` gets the new flags and the environment value. The page of the MCP server in the features directory of the docs site (the file with the name mcp-server.mdx) gets the tunnel command as the first way to reach a remote daemon, with the two examples; the manual port forward with --url stays as the second way.
7. Tests (unix only where they start a shell; a build tag or a skip on other systems):
   - Test names begin with TestMcpTunnel. The tunnel command of the tests is a small shell text or a helper process of the test binary that listens on the given port and answers HTTP.
   - Cases: the placeholder is replaced and the daemon address has the chosen port; a tunnel that answers after one second works; a command that never listens gives the timeout error within the given short timeout; a command that exits at once gives the early-end error with its status; the stop function ends a tunnel that started a child of its own (the port is free again after the stop); the stop function called two times does not fail; a line that the tunnel writes to its stdout arrives on the stderr of the command with the prefix and NOT on its stdout.
   - Cases of the flags: a tunnel command with --url is the error; a tunnel command with PILOT_MCP_URL is the error; a text with no placeholder is the error; with a tunnel command the token of a config file is not used and PILOT_MCP_TOKEN is used; PILOT_EXECUTOR set refuses before a process starts (the test command writes a marker file; the file must not exist).
   - One end-to-end case in the style of TestMcpCmdServesToolsOnStdio: a fake daemon from httptest, a tunnel command that forwards the chosen port to it (a helper process of the test binary that copies TCP), the tool pilot_status returns the body of the fake daemon, and after the client closes the stream the helper process is gone.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `GOOS=windows go build ./cmd/pilot/` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./cmd/pilot/ -run 'McpTunnel|McpCmd'` passes; paste the output into the PR body.
- [ ] Give the tunnel process the stdout of the command -> the case of the tunnel line fails
- [ ] Remove the stop of the process group -> the case of the tunnel with a child fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

Code that knows AWS, SSH or a cloud provider. A tunnel that several clients share. A restart of a tunnel that ended. A store of the tunnel command in the Pilot config. A subcommand that writes a client entry (a second issue adds it). A change of the package internal/mcpserver or of a gateway handler.

## Refs

- Navigator TASK-680 in this repo

---

### LEG M6 — repo: qf-studio/pilot — title: feat(cli): pilot mcp install adds the Pilot server to an MCP client — it prints the entry or runs claude mcp add, for a local daemon, an address or a tunnel command

probe: present qf-studio/pilot func[[:space:]]newMcpCmd\(\)
probe: present qf-studio/pilot func[[:space:]]newTaskCancelCmd\(\)
probe: absent  qf-studio/pilot func[[:space:]]newMcpInstallCm[d]\(

Depends on: #{{M5}}

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It needs #{{M5}} merged first (the flag --tunnel-command of `pilot mcp`).

Navigator TASK-680. The command `pilot mcp` (`cmd/pilot/mcp.go`) is an MCP server on stdin and stdout. A person adds it to an MCP client by hand today: an entry with the command, its arguments and its environment. This issue adds the subcommand `pilot mcp install`, which builds that entry and either prints it or gives it to Claude Code with its own command `claude mcp add`.

Facts for the design:
- `claude mcp add` has this form: `claude mcp add [options] NAME COMMAND [ARGS...]`, with the option --scope (local, user or project), the option -e KEY=value for an environment value, and two hyphens before a command that has flags of its own.
- A token must not go into an argument: an argument shows in the process list and in the shell history. The entry never holds a token value. When the daemon needs a token, the entry names PILOT_MCP_TOKEN and the person sets its value.
- The command of the entry is the absolute path of the running binary (os.Executable with symbolic links resolved), because the client can have a different PATH.
- No code in this repository writes a config file of an MCP client, and this issue adds none. The only write goes through `claude mcp add`.
- The command `pilot task` in `cmd/pilot/commands.go` is the precedent for a command that runs by itself and also has a subcommand (newTaskCancelCmd).
- The parent `pilot mcp` has its own persistent pre-run that sends the logs to stderr. Cobra runs only the nearest persistent pre-run, so the subcommand gets the pre-run of the parent; this is acceptable.

## Scope

1. A new file of cmd/pilot with the constructor newMcpInstallCmd; newMcpCmd adds it as a subcommand. `pilot mcp` with no subcommand serves as before. `pilot mcp` with an unknown word gives the cobra error for an unknown command and does not start the server; pin this with a test.
2. Flags of `pilot mcp install`:
   - --url ADDRESS: the entry gets the arguments mcp --url ADDRESS. The address goes through checkMcpURL.
   - --tunnel-command TEXT: the entry gets the arguments mcp --tunnel-command TEXT. The text must hold {port}. Not together with --url.
   - With neither, the entry gets the argument mcp only (a daemon on this machine, the address and the token come from the config when the server starts). When the global flag --config was given, the entry also gets --config with the absolute path.
   - --name NAME: the name of the server in the client, default pilot. Only letters, digits, hyphen and underscore, 1 to 40 characters.
   - --scope SCOPE: local, user or project, default user. Another value is an error.
   - --token-env: the entry names the environment value PILOT_MCP_TOKEN with the placeholder value SET_ME (for --dry-run output) and the run mode refuses with the text "set the token in the client entry by hand: PILOT_MCP_TOKEN"; see point 4.
   - --dry-run: print only, run nothing.
   - --yes: run with no question.
3. The print (always shown, also before a run), on stdout:
   - one line with the command for Claude Code, with each argument quoted for a POSIX shell (a function with tests; an argument with a space, a single quote, a double quote or a brace must come back as the same argument from a shell);
   - a JSON object for other clients, with the keys command, args and, only with --token-env, env; printed with indentation, and valid JSON.
   No token value is in the output in any mode.
4. The run mode (no --dry-run):
   - It looks up the binary claude with exec.LookPath. When it is absent, the command prints the two forms of point 3 and ends with exit code 0 and one line on stderr: "claude is not on the PATH; add the entry by hand".
   - Without --yes it asks one question on stderr ("Add the server NAME to Claude Code (scope SCOPE)? [y/N]") and reads one line from stdin; only y or yes (no difference between capital and small letters) goes on. When stdin is not a terminal and --yes is absent, it does not ask: it prints the two forms and ends with exit code 0.
   - It runs: claude mcp add --scope SCOPE NAME -- BINARY ARGS. The output of that command goes to the stdout and stderr of the person. An exit status that is not 0 becomes the error of the command, with the status.
   - With --token-env the run mode does not call claude (point 2); the person adds the entry by hand, so no token placeholder goes into a real client config.
   - The runner of the external command is a function value of the package that a test can replace; the test double records the full argument list.
5. The refusal inside an agent run (PILOT_EXECUTOR) applies to install too.
6. Docs: `.agent/system/FEATURE-MATRIX.md` (a new row "MCP client set-up" below the row of the MCP server) and `docs/content/cli/commands.mdx` (a section for `pilot mcp install` below the section of `pilot mcp`, with the three cases: a local daemon, an address, a tunnel command). The quick start of the page of the MCP server in the features directory of the docs site (the file with the name mcp-server.mdx) uses `pilot mcp install` first and keeps the manual entry as the second way.
7. Tests, table-driven, test names that begin with TestMcpInstall:
   - The argument list of the entry for the three cases, with and without --config; the binary path is absolute.
   - --url with --tunnel-command is an error; a tunnel text with no placeholder is an error; a bad name and a bad scope are errors; a bad address is the error of checkMcpURL.
   - The shell quote function: a table of arguments (a plain word, a space, a single quote, a double quote, braces, a dollar sign, an empty text); each quoted form, given to sh -c with printf, returns the first argument (unix only).
   - The JSON output parses and holds the same command and args as the entry; with --token-env it holds env with PILOT_MCP_TOKEN and the value SET_ME; without it there is no key env.
   - --dry-run calls the runner zero times.
   - --yes with a claude binary on the PATH (a shim directory in PATH, as the tests of the gh guard do) calls the runner one time with exactly: mcp, add, --scope, user, pilot, the two hyphens, the binary path and the arguments.
   - No claude on the PATH: exit code 0, the two forms on stdout, the stderr line, the runner not called.
   - The answer n, and an empty answer, to the question: the runner is not called. The answer y: called one time.
   - A runner that fails with status 3: the command returns an error that names the status.
   - --token-env without --dry-run: the runner is not called and the text of point 2 is on stderr.
   - PILOT_EXECUTOR set: the command refuses, the runner is not called.
   - `pilot mcp nonsense` returns an error and does not start the server (no protocol line on stdout).
   - No output of any case holds the text of a token that the test puts into the config file and into PILOT_MCP_TOKEN.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./cmd/pilot/ -run 'McpInstall|McpCmd|McpTunnel'` passes; paste the output into the PR body.
- [ ] Print the arguments with no shell quote -> the case of the argument with a space fails
- [ ] Call claude also with --dry-run -> the dry-run case fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A write of a client config file by Pilot. A client other than Claude Code in the run mode (the JSON form serves them). A removal or an update of an entry. A token value in an entry. Code that knows AWS or SSH. A change of the server, of the tunnel code or of the package internal/mcpserver.

## Refs

- Navigator TASK-680 in this repo

---

### LEG M8 — repo: qf-studio/pilot — title: fix(cli): three review points of the MCP set-up — the env option of the printed claude command comes after the server name, the tunnel stop signals no ended process group, and the docs warn about a token in the shell history

probe: present qf-studio/pilot func[[:space:]]mcpInstallClaudeArgs\(opts
probe: present qf-studio/pilot func[[:space:]]\(t[[:space:]]\*mcpTunnel\)[[:space:]]stop\(\)
probe: absent  qf-studio/pilot func[[:space:]]TestMcpInstallEnvOptionAfterTheNam[e]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-680. The reviews of the pull requests of GH-7015, GH-7016 and GH-7017 left three small points.

Point 1, a defect. The function mcpInstallClaudeArgs in `cmd/pilot/mcp_install.go` builds the argument list of the command claude mcp add. With the flag --token-env it puts the option -e with PILOT_MCP_TOKEN before the server name. The option -e of claude takes a list of values, so it takes the server name as a second value, and the command fails with "Invalid environment variable format". A run with the real command on 2026-12-12 proved it: the order "claude mcp add --scope SCOPE NAME -e KEY=value -- COMMAND ARGS" works (it is the order of the help text of claude), the order with -e before the name fails. Only the printed line is wrong: the run mode does not call claude with --token-env.

Point 2, a guard. The method stop of the tunnel in `cmd/pilot/mcp_tunnel.go` sends a signal to the process group of the tunnel also when the tunnel process ended before the stop. When the shell and each child of it are gone, the system can give the same group id to a different process group, and the signal then reaches a process that is not the tunnel.

Point 3, docs. The page of the MCP server (`docs/content/features/mcp-server.mdx`) shows the command claude mcp add with a token value in the option --env. That value goes into the shell history of the person. The page says in a different place that no flag of pilot mcp takes a token for that reason.

## Scope

1. `cmd/pilot/mcp_install.go`, mcpInstallClaudeArgs: the list is mcp, add, --scope, SCOPE, NAME, then for the token the option -e with its value, then the two hyphens, the binary and its arguments. The JSON entry does not change.
2. `cmd/pilot/mcp_tunnel.go`, the method stop: when the channel exited AND the channel outputDone are both closed at the start of the stop, send no signal. In each other case the stop works as today (a member of the group can still run while the output pipe is open).
3. `docs/content/features/mcp-server.mdx` and the section of pilot mcp in `docs/content/cli/commands.mdx`: at each example that gives a token value on a command line, one sentence: the value goes into the shell history; to avoid this, add the entry with the placeholder and set the value in the config of the client. Each example of claude mcp add in the two files has the server name before the option --env or -e.
4. Tests:
   - `cmd/pilot/mcp_install_test.go`: a new test with the name TestMcpInstallEnvOptionAfterTheName: with --token-env and --dry-run the printed line for Claude Code has the server name before -e, and the two hyphens after the value of -e; the same assert on the list of mcpInstallClaudeArgs. Change each existing case that expects the old order.
   - The test file of the tunnel for unix: a new case with a name that begins with TestMcpTunnelStop: a tunnel command that ends by itself after it answered one time; after its end and the close of its output, the stop sends no signal (replace the signal function with a variable of the package that the test can watch, or count the calls in a test hook; do not start a real second process group to prove it).
   - A test that reads the two docs files and fails when a line holds the text "claude mcp add" with an option -e or --env before the server name pilot.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `GOOS=windows go build ./cmd/pilot/` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./cmd/pilot/ ./internal/mcpserver/ -run 'McpInstall|McpTunnel|MCPServer'` passes; paste the output into the PR body.
- [ ] Put the option -e before the name again -> the test TestMcpInstallEnvOptionAfterTheName fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A change of the run mode of the install command. A change of the tunnel start or of the wait. A new flag. A token store. The package internal/mcpserver, except a docs test when it fits there better.

## Refs

- Navigator TASK-680 in this repo

---

### LEG M9 — repo: qf-studio/pilot — title: feat(gateway): the state answer of the daemon shows the upgrade state — the version that waits, the start of the drain, the limit of the wait and the runs that it waits for

probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]handleStatus\(
probe: present qf-studio/pilot func[[:space:]]\(h[[:space:]]\*HotUpgrader\)[[:space:]]drainRunningTasks\(
probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]SetAdmissionStatusSource\(
probe: absent  qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]SetUpgradeStatusSourc[e]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-680. The route GET /api/v1/status (handleStatus in `internal/gateway/server.go`) is the state answer of the daemon; the MCP tool pilot_status returns its body. The answer has the version that runs, but nothing about the self-upgrade. An operator who sees an old version cannot tell from the answer if a new version waits, if the daemon drains, or which run blocks the upgrade. Today only the daemon log says it.

The self-upgrade runs in a goroutine of runPollingMode in `cmd/pilot/main.go` (the block that builds upgrade.HotUpgradeConfig with TaskTimeout 30 minutes). The version check is upgrade.VersionChecker; its method GetLatestInfo returns upgrade.VersionInfo (Current, Latest, UpdateAvail, ReleasesBehind). The drain is the method drainRunningTasks in `internal/upgrade/hot.go`: it pauses admission for the first window (TaskTimeout); after a timeout it opens admission again and waits with no pause until the running set is empty; after MaxWait (DefaultMaxWait, 6 hours) it calls OnMaxWait one time and waits on. The ids of the runs that block are a local variable of that loop (blockedBy). No value in memory holds the start of the drain or the blocking ids.

The handler handleStatus reads its data through small interfaces that the start code sets (AdapterHealthSource, AdmissionStatusSource, BillingOverrideSource, each with a Set...Source method; the calls are in `cmd/pilot/main.go` for the gateway mode and for the polling mode). A source that is nil gives a neutral value. Use the same style. The gateway mode has no self-upgrade goroutine, so its source stays nil.

The upgrade replaces the process image with exec and keeps the process id. A state in memory is gone after that, which is correct: the new binary starts with no upgrade in progress.

## Scope

1. Package internal/upgrade: a new type that holds the upgrade state in memory behind a mutex, with a method that returns a copy (a snapshot). The snapshot has: the phase (one of the words idle, draining, waiting, installing, awaiting_restart), the time of the drain start, the time when MaxWait ends, and the list of the task ids that block (a copy, never nil).
2. `internal/upgrade/hot.go`: HotUpgradeConfig gets one new optional callback in the style of OnMaxWait. The upgrader calls it at each change: the drain starts (phase draining, with the ids of the running set), the blocking set changes, the drain window times out and the passive wait starts (phase waiting), the running set is empty and the install starts (phase installing), the install or the drain fails or is cancelled (phase idle), and on a platform with no exec after a good install (phase awaiting_restart). A nil callback changes nothing. Do not change the timing, the pause calls or the log lines of the drain.
3. `cmd/pilot/main.go`, the self-upgrade goroutine of runPollingMode: create the state holder, set the new callback so that it writes into the holder, and give the gateway server a source that joins the snapshot with GetLatestInfo of the version checker.
4. `internal/gateway/server.go`: a new interface UpgradeStatusSource with one method, a field of the server and the setter SetUpgradeStatusSource, in the style of SetAdmissionStatusSource.
5. handleStatus: the answer ALWAYS has the key upgrade, an object:
   - With no source (gateway mode, or self-upgrade off): {"state":"off"} and no other key.
   - With a source: state (idle, available, draining, waiting, installing, awaiting_restart), current_version, latest_version (an empty text when the check has no answer yet), releases_behind, drain_started_at and max_wait_until (RFC 3339 texts, empty when no drain runs), blocked_by (a list of task ids, an empty list and not null).
   - The state is available when the phase is idle and UpdateAvail is true; else it is the phase.
   No existing key of the answer changes.
6. `internal/mcpserver/tools.go`: the description of the tool pilot_status names the upgrade state (the version that waits, the drain, the runs that block).
7. `docs/content/features/mcp-server.mdx`: the row of pilot_status names the upgrade state. `.agent/system/FEATURE-MATRIX.md`: the row of the state route or of the self-upgrade names the new key.
8. Tests, table-driven:
   - Package internal/gateway, test names begin with TestStatusUpgrade: no source gives exactly {"state":"off"}; a source with phase idle and no update gives state idle and blocked_by as an empty list (the JSON text holds `[]`, not null); idle with UpdateAvail gives available with the latest version; draining and waiting give the two times and the ids; the existing keys of the answer are the same with and without a source.
   - Package internal/upgrade, test names begin with TestHotUpgradeState: with a fake task checker that reports two runs, then one, then none, the callback gets draining with two ids, then one id, then installing; with a drain window that times out the callback gets waiting and admission is open again; a cancelled context ends in idle; a nil callback does not panic.
   - The existing tests of the status endpoint and of the drain pass with no change of their asserts, except an added key where a test compares the whole answer.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `GOOS=windows go build ./cmd/pilot/` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/gateway/ ./internal/upgrade/ ./internal/mcpserver/ -run 'Status|HotUpgrade|MCPServer'` passes; paste the output into the PR body.
- [ ] Return nil in place of the empty list for blocked_by -> the case of the empty list fails
- [ ] Remove the callback call at the drain timeout -> the case of the phase waiting fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A read of the file upgrade-state.json or drain-status.json by the gateway. A route or a tool that starts an upgrade. A change of the drain timing, of MaxWait or of the pause of admission. A self-upgrade in the gateway mode. A new MCP tool (the tool count stays the same).

## Refs

- Navigator TASK-680 in this repo

---

### LEG M10 — repo: qf-studio/pilot — title: feat(gateway): a read-only route gives the active alerts and the last fired alerts of the daemon — each text is redacted on read, and pilot mcp gets the tool pilot_alerts

probe: present qf-studio/pilot func[[:space:]]\(e[[:space:]]\*Engine\)[[:space:]]GetAlertHistory\(
probe: present qf-studio/pilot func[[:space:]]RedactBytes\(
probe: present qf-studio/pilot func[[:space:]]TestMCPServerDocsListEachTool\(
probe: absent  qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]handleAlert[s]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-680. The alert engine (alerts.Engine in `internal/alerts/engine.go`) holds the alerts that are active now (the private map activeAlerts, each entry with its rule and its Alert) and a history of the last fired alerts in memory (GetAlertHistory, at most 1000 entries of the type AlertHistory in `internal/alerts/types.go`). The daemon API has no route for them: only the Prometheus exporter reads counters. An operator cannot ask the daemon which alert is active.

The history is in memory only. A restart or an upgrade of the daemon empties it; the active alerts come back from the table active_alerts. The route and the tool must say this.

The title, the message and the metadata of an alert can hold a secret value (an error text of an adapter, for example). The route of the daemon log masks each line on read with RedactBytes of `internal/executor/secretpatterns`; see `internal/gateway/daemon_log.go`. This route does the same.

The gateway reads state through small interfaces with a setter (see SetAdmissionStatusSource in `internal/gateway/server.go`). The engine is created in `cmd/pilot/main.go` at two places: for the polling mode (alertsEngine) and for the gateway mode (gwAlertsEngine). It can be nil when alerts are off.

The tool table of the MCP server is the list tools in `internal/mcpserver/tools.go`. A test keeps the docs page complete (TestMCPServerDocsListEachTool in `internal/mcpserver/docs_test.go`): each tool needs a table row in `docs/content/features/mcp-server.mdx`.

## Scope

1. `internal/alerts/engine.go`: a new public method that returns a copy of the active alerts under the lock of the engine: for each one the rule name, the alert (the type Alert) and the channel names. Do not return a pointer into the map.
2. `internal/gateway`: a new interface for the alert read with two methods (the active alerts, the history with a limit), a field of the server and a setter in the style of the other setters. The start code in `cmd/pilot/main.go` sets it at both places when the engine is not nil.
3. A new file of the package internal/gateway with the handler handleAlerts, registered as GET /api/v1/alerts on the API mux beside the other read routes (behind the bearer middleware as they are).
4. Query value limit, optional: the number of history entries, from 1 to 200, without it 50. Not a number or below 1 gives status 400 with the text "malformed limit". A value above 200 means 200.
5. The answer, as JSON:
   - enabled: false when the source is nil; then active and history are empty lists.
   - active: a list; each entry has id, rule, type, severity, title, message, source, project_path, metadata, created_at, channels.
   - history: the newest entries first; each entry has alert_id, rule, source, fired_at, delivered_to.
   - history_scope: the fixed text "in memory since the last start of the daemon".
   An empty list is `[]`, not null.
6. Each text value of the answer (title, message, source, each metadata value) goes through RedactBytes before it is written. A message longer than 2000 characters (runes) is cut to 2000.
7. Only GET; another method gives 405.
8. `internal/mcpserver/tools.go`: one new entry with the name pilot_alerts, the route /api/v1/alerts and the optional number argument limit. The description says: the alerts that are active now and the last fired alerts; the history starts empty after a restart or an upgrade of the daemon.
9. `docs/content/features/mcp-server.mdx`: a table row for pilot_alerts. `.agent/system/FEATURE-MATRIX.md`: a row for the route and the tool name in the row of the MCP server.
10. Tests, table-driven:
    - Package internal/gateway, test names begin with TestHandleAlerts: a nil source gives enabled false and two empty lists; two active alerts and three history entries come back with each field; the history is newest first; limit 1 gives one history entry; limit 0 and limit "x" give 400; limit 999 gives at most 200; a secret value that the test registers with RegisterSecretValues is masked in a message and in a metadata value; a message of 5000 characters is cut to 2000; the method POST gives 405.
    - Package internal/alerts: a test of the new method proves that a change of the returned value does not change the state of the engine, and that it runs with no data race beside a fire of an alert (run with -race).
    - Package internal/mcpserver: the test of the tool list (TestMCPServerListsReadOnlyTools) expects 17 names; a case proves that pilot_alerts sends limit as a query value only when it is given.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/gateway/ ./internal/alerts/ ./internal/mcpserver/ -run 'HandleAlerts|ActiveAlerts|MCPServer'` passes; paste the output into the PR body.
- [ ] Remove the call of RedactBytes -> the case of the masked secret fails
- [ ] Remove the table row of pilot_alerts from the docs page -> TestMCPServerDocsListEachTool fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A store of the alert history in SQLite. A route that acknowledges, resolves or fires an alert. The rules and the channel config of the alerts in the answer (a channel config can hold a webhook address). A change of the alert engine except the one read method. Budget data (a second issue).

## Refs

- Navigator TASK-680 in this repo

---

### LEG M11 — repo: qf-studio/pilot — title: feat(gateway): a read-only route gives the budget state of the daemon — the day and month spend with their limits, the budget pause and the GitHub rate-limit window — and pilot mcp gets the tool pilot_budget

probe: present qf-studio/pilot func[[:space:]]\(e[[:space:]]\*Enforcer\)[[:space:]]GetStatus\(
probe: present qf-studio/pilot func[[:space:]]\(t[[:space:]]\*Tracker\)[[:space:]]Snapshot\(
probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]handleDailyCap\(
probe: absent  qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]handleBudge[t]\(

Depends on: #{{M10}}

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It needs #{{M10}} merged first: both issues add one entry to the tool table and change the same count in the test of the tool list.

Navigator TASK-680. The daemon has two budget windows that no route of the API shows.

The first is the cost budget: budget.Enforcer in `internal/budget/enforcer.go`. Its method GetStatus returns the type Status (the spend of the day and of the month, the two limits, the percent values, the pause flag with its reason, the count of blocked tasks). The command `pilot budget` (`cmd/pilot/budget.go`) builds its own enforcer on the SQLite file and calls GetStatus with an empty team id. The daemon builds its enforcer in `cmd/pilot/main.go` (the variable enforcer in the polling mode, gwEnforcer in the gateway mode); it is nil when the budget is off.

The second is the GitHub rate-limit window: ghbudget.Tracker in `internal/ghbudget/ghbudget.go`. Its method Snapshot returns the type State (HaveData, Remaining, Limit, ResetAt, FloorEngaged). The tracker is created in `cmd/pilot/main.go` (rateBudgetTracker).

The routes /api/v1/executions/usage and /api/v1/executions/daily-cap (`internal/gateway/dashboard.go`) show token usage and the daily ticket cap. They stay as they are.

The gateway reads state through small interfaces with a setter (see SetAdmissionStatusSource in `internal/gateway/server.go`).

## Scope

1. `internal/gateway`: two new interfaces, each with one method and a setter on the server: one returns the cost budget status (it takes a context and can return an error), one returns the rate-limit state. Check that the import of the packages internal/budget and internal/ghbudget by the gateway makes no import cycle; if it does, declare the answer types in the gateway and convert in the start code.
2. `cmd/pilot/main.go`: set the two sources at each place where the gateway server gets its other sources, when the enforcer and the tracker exist. The cost source calls GetStatus with empty team and user ids (the global scope).
3. A new file of the package internal/gateway with the handler handleBudget, registered as GET /api/v1/budget on the API mux beside the route of the daily cap.
4. The answer, as JSON:
   - cost: an object. With no source: {"enabled":false}. With a source: enabled true and the fields of the type Status with their JSON names.
   - github_rate: an object. With no source or with HaveData false: {"have_data":false}. Else have_data true, remaining, limit, reset_at (RFC 3339) and floor_engaged.
   An error of GetStatus gives status 500 with the text "budget status not available"; the error text goes to the log, not into the answer.
5. Only GET; another method gives 405. The route takes no query value.
6. `internal/mcpserver/tools.go`: one new entry with the name pilot_budget, the route /api/v1/budget and no argument. The description says: the cost budget of the day and the month with the pause state, and the GitHub rate-limit window; the token usage is in pilot_usage and the daily ticket cap in pilot_daily_cap.
7. `docs/content/features/mcp-server.mdx`: a table row for pilot_budget. `.agent/system/FEATURE-MATRIX.md`: a row for the route and the tool name in the row of the MCP server.
8. Tests, table-driven:
   - Package internal/gateway, test names begin with TestHandleBudget: no source gives cost enabled false and github_rate have_data false; a cost source gives each field; a paused budget gives is_paused true and the reason; an error of the source gives 500 and the answer does not hold the error text; a rate source with HaveData false gives only have_data false; a rate source with data gives the four values; the method POST gives 405.
   - Package internal/mcpserver: the test of the tool list expects 18 names; a case proves that pilot_budget calls the path /api/v1/budget with no query value.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/gateway/ ./internal/mcpserver/ -run 'HandleBudget|MCPServer'` passes; paste the output into the PR body.
- [ ] Write the error text of GetStatus into the answer -> the case of the source error fails
- [ ] Remove the table row of pilot_budget from the docs page -> TestMCPServerDocsListEachTool fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A route that changes a limit, pauses or resumes the budget. Budget values for one team or one user. The usage-limit fallback config. A change of the routes of usage and of the daily cap, or of the command `pilot budget`. A change of the enforcer or of the tracker.

## Refs

- Navigator TASK-680 in this repo

---

### LEG M12 — repo: qf-studio/pilot — title: feat(gateway): the gateway serves the MCP read tools over HTTP at /mcp for a client that cannot start a command — only with a gateway token, with the same tool table and no network call to itself

probe: present qf-studio/pilot func[[:space:]]\(c[[:space:]]\*Config\)[[:space:]]GatewayAuthConfig\(
probe: present qf-studio/pilot func[[:space:]]\(a[[:space:]]\*Authenticator\)[[:space:]]Middleware\(
probe: present qf-studio/pilot func[[:space:]]newCaller\(baseURL
probe: absent  qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]mcpHTTPHandle[r]\(

Depends on: #7045

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It needs #7045 merged first: that issue adds the optional HTTP round tripper field to the type Options of the package internal/mcpserver, and this issue uses it.

Navigator TASK-680. The MCP server of Pilot is the package internal/mcpserver: the function New builds a server of the module github.com/modelcontextprotocol/go-sdk (v1.9.1) from the tool table (`internal/mcpserver/tools.go`); each tool calls one GET route of the daemon API through the caller (`internal/mcpserver/caller.go`: a timeout of 15 seconds, no redirect, an answer limit of 256 KB). Today only the command `pilot mcp` serves it, over stdin and stdout. A client that cannot start a local command (a hosted agent, a tool with only an address field) cannot use it.

This issue adds the HTTP transport of MCP on the gateway. The module has the handler for it: mcp.NewStreamableHTTPHandler in the file streamable.go of its package mcp, with StreamableHTTPOptions. Read that file and its example test before you write code. The handler has a protection against DNS rebinding for a loopback listener (the option DisableLocalhostProtection turns it off; leave it on) and an option CrossOriginProtection.

The gateway router is in `internal/gateway/server.go`: the API mux (apiMux) is behind s.auth.Middleware only when the server has an authenticator. `internal/gateway/auth.go` has two auth types: claude-code accepts each caller from a loopback address with no token; api-token compares a bearer token in constant time. The method GatewayAuthConfig of the config (`internal/config/config.go`) returns nil unless the type is api-token and the token is not empty.

The rule of the route: the path /mcp exists ONLY when the gateway has the auth type api-token with a token that is not empty. With the type claude-code or with no auth, the path is not registered and answers as each unknown path. Reason: a browser page can reach a loopback port, and the loopback rule of claude-code would let it in.

The tool layer must not make a network call to the gateway itself. The caller of the package internal/mcpserver gets a seam for its HTTP client, and the gateway gives it a transport that serves the request in the process, through the SAME chain as a caller from the network: the auth middleware, then the API mux. So each access rule and each redaction of a route applies with no second code path.

A test guards the imports of the package internal/mcpserver (TestMCPServerImportsNoStore): it imports no package of this repository. The gateway imports internal/mcpserver, not the other way.

## Scope

1. `internal/mcpserver`: use the optional HTTP round tripper field of the type Options that #7045 added. Do not add a second field. When the field is not on main (the issue #7045 is not merged), stop and say so in the pull request; do not write the field again.
2. A new file of the package internal/gateway with the HTTP handler of MCP (the method mcpHTTPHandler of the server builds it) and a round tripper that serves a request in the process: it runs the request through the auth middleware and the API mux with a response recorder and returns the recorded answer. The request that it builds has a RemoteAddr that is NOT a loopback address (a fixed text with a comment), so the loopback rule can never accept it; it carries the bearer token of the gateway.
3. The MCP server for the route is built one time, with mcpserver.New: the version of the daemon, the gateway token and the round tripper of point 2. The handler is mcp.NewStreamableHTTPHandler with the stateless mode of the library when v1.9.1 has one (read StreamableHTTPOptions); the daemon keeps no MCP session data that a restart would lose. The protection against DNS rebinding stays on, and CrossOriginProtection is set to a new protection of net/http with no trusted origin.
4. `internal/gateway/server.go`: register the path /mcp on the main mux ONLY when the authenticator exists and its type is api-token with a token that is not empty. The handler of the path checks the bearer token itself, in constant time, BEFORE the request reaches the handler of the library: no header or a wrong token gives status 401 and the header WWW-Authenticate with the value Bearer. Do not use the loopback rule on this path.
5. The request body of the path has a limit of 1 MB (http.MaxBytesReader, a constant with a comment).
6. One Info line at the start of the daemon when the path is registered ("MCP over HTTP is on at /mcp"), and one Debug line with the reason when it is not. The token is in no log line and in no error text.
7. `docs/content/features/mcp-server.mdx`: a new section "MCP over HTTP": when the path exists, the address form, the header, an example entry for a client that takes an address, and the sentence that the stdio command stays the first choice for a local client. `docs/content/cli/commands.mdx` does not change unless a command text changes. `.agent/system/FEATURE-MATRIX.md`: the row of the MCP server names the HTTP path and its token rule.
8. Tests, table-driven. Test names begin with TestMCPHTTP:
   - With the type api-token and a token: a real client session of the library over the HTTP client transport, against a test server of the gateway (httptest), lists the same tool names as the function New gives over the in-memory transport; a call of pilot_status returns the body of the route /api/v1/status.
   - No header gives 401; a wrong token gives 401; neither case reaches the handler of the library (prove it with a counter or with a fake handler).
   - With the type claude-code, and with no auth, a request to /mcp from a loopback address gets status 404 (or the answer of an unknown path of this mux; assert the same status that the path /no-such-path gives).
   - A request with a Host header that is not a loopback name, sent to a loopback listener, is refused by the protection of the library.
   - A request with an Origin header of a different site is refused.
   - A body larger than 1 MB is refused.
   - The round tripper: the inner request has the fixed RemoteAddr and the bearer header; with a WRONG token given to the round tripper the tool answers "the daemon refused the token" (this proves that the inner call passes the auth middleware).
   - A body of 300 KB of an API route comes back cut with the last line of the caller.
   - The test of the import guard of internal/mcpserver passes with no change.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/gateway/ ./internal/mcpserver/ ./cmd/pilot/ -run 'MCPHTTP|MCPServer|McpCmd'` passes; paste the output into the PR body.
- [ ] Register the path also for the type claude-code -> the case of the loopback caller fails
- [ ] Call the API mux directly, with no auth middleware, in the round tripper -> the case of the wrong inner token fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A tool that changes state. OAuth, a login, a user or a second token for this path. A public listener, TLS or a change of the gateway address. A config key that turns the path on with no token. Prompts and resources of MCP. A change of the tool table or of the command `pilot mcp`, except the one optional field. A connector for a cloud client.

## Refs

- Navigator TASK-680 in this repo

---

### LEG M13 — repo: qf-studio/pilot — title: fix(cli): pilot mcp starts its tunnel again when the tunnel ended — the next tool call opens it on the same local port, so an idle time-out of the port forward does not end the tools of a client session

probe: present qf-studio/pilot func[[:space:]]startMcpTunnel\(ctx
probe: present qf-studio/pilot func[[:space:]]\(t[[:space:]]\*mcpTunnel\)[[:space:]]watch\(
probe: present qf-studio/pilot func[[:space:]]newCaller\(baseURL
probe: absent  qf-studio/pilot func[[:space:]]TestMcpTunnelStartsAgai[n]

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-680. The command `pilot mcp` can open its own tunnel to a remote daemon (the flag --tunnel-command, `cmd/pilot/mcp_tunnel.go`): it starts the tunnel command on a free local port, waits until the daemon answers, and serves the MCP tools against that local address. When the tunnel process ends by itself while the server runs, the method watch writes one line to stderr and does nothing more; its comment says "There is no restart". Each later tool call gives the tool error "daemon not reachable at ADDRESS" until the person starts the MCP client again.

This happened on 2026-12-13 with an AWS SSM port forward: the forward ended (such a session ends after a time with no traffic), and each tool of a long client session failed for the rest of the session. A port forward that ends when it is idle is normal, so the command must open the tunnel again when a tool needs it.

The tool calls go through the caller of the package internal/mcpserver (`internal/mcpserver/caller.go`, the function newCaller builds its HTTP client). That package imports no package of this repository (the test TestMCPServerImportsNoStore guards it), so the restart logic lives in cmd/pilot and reaches the caller through a seam.

The restart is LAZY: the command opens the tunnel again only when a tool call arrives and the tunnel is down. It does not keep a tunnel open while the client is idle.

## Scope

1. `internal/mcpserver`: the type Options gets one optional field for the HTTP round tripper of the caller. When it is set, the caller uses it as the transport of its client; the timeout, the rule of no redirect and the answer limit stay. When it is nil, nothing changes.
2. `cmd/pilot/mcp_tunnel.go`: the tunnel keeps what it needs for a second start (the command text, the local port, the check address). A new function starts the tunnel process again on the SAME local port and waits until the daemon answers, with the same wait rule and the same output copy as the first start. The address that the MCP server uses does not change.
3. A round tripper in cmd/pilot, used only when a tunnel command is set. Before it sends a request it checks if the tunnel process ended. If it ended, it starts the tunnel again (point 2) and then sends the request. One lock makes sure that tool calls at the same time cause ONE start, and the other calls wait for it.
4. Limits of the restart: the wait for the new tunnel is at most 20 seconds (a constant with a comment); when it fails, the tool call gives the tool error "daemon not reachable at ADDRESS" as today, and the NEXT tool call tries again. After a failed start the command waits at least 5 seconds before the next start try (calls inside that time fail at once with the same tool error), so a broken tunnel command cannot start a process for each call.
5. The request timeout of the caller (15 seconds) must not cut a call that waits for a restart: the wait for the tunnel happens before the request of the caller starts its own timer, or the round tripper gives the call a fresh deadline. Write a comment that says which one applies.
6. stderr lines, with the prefix that the tunnel lines have today: "the tunnel command ended" (as today), then at the next tool call "starting the tunnel again", then "the tunnel is ready again" or "the tunnel did not start again" with the last lines of its output. No token is in a line.
7. The stop at the end of the command stops the tunnel process that runs at that time, as today. A restart never starts after the stop began.
8. The comment of the method watch and the docs say the new behaviour. `docs/content/features/mcp-server.mdx`, in the section of the tunnel command: two sentences: when the tunnel ends (an idle time-out of a port forward, for example), the next tool call opens it again on the same port; the first call after that takes some seconds longer. Do not change the tool table of the page and do not change `.agent/system/FEATURE-MATRIX.md`.
9. Tests, table-driven, in the test file of the tunnel for unix, with a tunnel command that is a small script of the test (it serves the check route on the given port and can be told to end):
   - TestMcpTunnelStartsAgain: the tunnel ends after it was ready; the next tool call (through a real MCP client session over the in-memory transport, or through the round tripper directly) gets the body of the fake route; the tunnel process ran two times; the local port is the same.
   - Two tool calls at the same time after the end of the tunnel cause one second start, not two.
   - A tunnel command that fails at its second start: the tool call gives the tool error with "daemon not reachable at"; a call inside 5 seconds starts no process; after the wait time (set it small through a variable of the package) a call starts one more try.
   - With no tunnel command the caller has no round tripper of this kind and no process is ever started.
   - After the stop of the command a late call starts no tunnel.
   - The test of the import guard of internal/mcpserver passes with no change.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `GOOS=windows go build ./cmd/pilot/` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./cmd/pilot/ ./internal/mcpserver/ -run 'McpTunnel|McpCmd|MCPServer'` passes; paste the output into the PR body.
- [ ] Remove the lock of the restart -> the case of the two calls at the same time fails
- [ ] Remove the wait time after a failed start -> the case of the failed second start fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A tunnel that stays open while the client is idle (a keep-alive). A restart for an address from --url or from the config (no tunnel command, no restart). A change of the first start or of the stop signals. A new flag. The gateway. A change of a tool or of the tool table.

## Refs

- Navigator TASK-680 in this repo

---

## Out of Scope

- An auth system in the daemon: users, logins, OAuth, organisations. The founder decided against it on 2026-12-10.
- A public endpoint, and a connector for a cloud client. This is a later decision with the console.
- Control tools in this task. They are phase 4, a second task.
- A stop of a run in progress. The daemon has no handle of a run.
- A tool that reads a file by a path, a tool that returns config values, a tool that reads recordings.
- The server as an MCP server of the agent runs of Pilot.
- A change of the CLI read commands that open the SQLite file. They stay as they are.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| Where the MCP server lives first | A route on the gateway; a CLI command over stdio | The CLI command | A stdio command works with each local client, needs no new port and no new auth; the HTTP route comes in phase 3 |
| What the command reads | The SQLite file and the log file; the daemon API | The daemon API only | One source of truth; no "empty ledger" error; the access rules of the API apply |
| Remote daemon | A public endpoint; SSH to the host and the command there; a port forward and the command on the operator's machine | The port forward | The founder box has SSM and no public port; AWS IAM is the identity; the host needs no SSH server |
| Auth | A new auth system; the layers that exist | The layers that exist | The OS user, the tunnel and the bearer token cover each first-version case; OAuth belongs to the console |
| MCP library | A hand-written protocol; the official Go module; a community module | The official Go module at v1.9.1 | It has the stdio transport, test transports and the HTTP handler for phase 3; its Go version is the version of this repository |
| Token source of the command | A flag; the environment and the config | The environment and the config | A flag value shows in the process list |
| Tool shape | One tool with a route argument; one tool for each route | One for each route | The agent sees what exists; no caller-given path reaches the API |
| Daemon log access | A tool that greps the file on the client side; a route on the daemon with redaction on read | The route | The command opens no file; old lines can hold a secret from before its value was registered |
| Read and control | One token; two scopes from the start | One token now, a control token in phase 4 | Phase 1 has only read tools; the scope check has no caller today and gets one with the first control route |

---

## Verify

```bash
go build ./...
go test -race -count=1 ./internal/mcpserver/ ./internal/gateway/ ./cmd/pilot/ -run 'MCPServer|McpCmd|DaemonLog'
```

---

## Done

- [x] The legs M1 and M2 are merged and reviewed
- [ ] A release holds them and the box runs it
- [x] The founder box proof of route step 2 is recorded here, with the two ports and the token state of the gateway
- [ ] The acceptance criteria are checked on the box

---

## Refs

- Research of 2026-12-10 (session report): MCP in the repository, the routes of the gateway and their auth, the CLI read commands, the control actions, the redaction of TASK-650
- TASK-650 (secret exposure hardening): the redaction functions and the isolation of the agent user
- The module github.com/modelcontextprotocol/go-sdk, v1.9.1

---

**Last Updated**: 2026-12-13

## Refs

- M1 → https://github.com/qf-studio/pilot/issues/6997
- M2 → https://github.com/qf-studio/pilot/issues/6998
- M3 → https://github.com/qf-studio/pilot/issues/7003
- M4 → https://github.com/qf-studio/pilot/issues/7004
- M7 → https://github.com/qf-studio/pilot/issues/7015
- M5 → https://github.com/qf-studio/pilot/issues/7016
- M6 → https://github.com/qf-studio/pilot/issues/7017
- M8 → https://github.com/qf-studio/pilot/issues/7028
- M9 → https://github.com/qf-studio/pilot/issues/7035
- M10 → https://github.com/qf-studio/pilot/issues/7036
- M11 → https://github.com/qf-studio/pilot/issues/7037
- M13 → https://github.com/qf-studio/pilot/issues/7045
- M12 → https://github.com/qf-studio/pilot/issues/7049
