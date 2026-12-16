# Learning: Read the state of the founder box through the Pilot MCP tools first

## Summary
Founder request 12-16: 'let's start using MCP'. For the state of the hosted daemon use the MCP read tools of the entry pilot first (pilot_status, pilot_task, pilot_queue, pilot_autopilot, pilot_alerts, pilot_daemon_log); use the board script and SSM only for what MCP does not give (a shell on the box, files, a restart).

## Context
Session of 12-16, after the API tokens of the founder box were turned on (12-15) and the laptop got the MCP entries pilot (read token) and pilot-control (read and control token).

## Details
The read tools cost no GitHub quota and need no SSM command. A session that started before the token change holds an MCP process with no token: its tools answer 'the daemon refused the token' until a reconnect with /mcp or a new session. The control tools are only in the entry pilot-control; enable it only in a session that must change state.

## Recommended Approach
Session start and each state check: pilot_status, then pilot_task for a ticket or pilot_queue for the list. Name the source in a report ('source: the box, through MCP'). Fall back to ~/bin/pilot-board when the MCP entry is not connected, and say so.

## Related
- TASK-680
- TASK-683

---
**Captured**: 2026-12-16
**Confidence**: 95%
**Concepts**: workflow, deployment, context
