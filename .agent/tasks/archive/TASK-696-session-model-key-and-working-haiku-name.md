# TASK-696: The model of chat and bootstrap is a config key, and the default model of trivial tickets works

**Status**: ✅ **COMPLETE 12-23 15:40Z, archived: released in v2.347.0, and the proof on the canary passes (report of the console session, not checked here): `executor.session_model: claude-opus-5-6` is applied since 12-23 10:46Z, and the usage row of one real chat turn (completed 14:13:23Z) names `claude-opus-5-6`; before the key the chat rows named `claude-opus-5`. Not proved on a hosted box: the bootstrap with the key (no new project there; the engine test on the founder box used the environment variable, not the key). KNOWN LIMIT (no ticket): the backend `opencode` ignores the key, and the docs say "each backend".** Before: ✅ **12-23 07:18Z: both tickets are merged (#7196 by PR 7202, #7197 by [PR 7203](https://github.com/qf-studio/pilot/pull/7203)) and released in v2.347.0; the founder box runs it. Open: the console session sets `executor.session_model` on the canary and reads the model of a chat turn. KNOWN LIMIT (no ticket): the backend `opencode` ignores the key, and the docs say "each backend".** Before: 🚧 **12-22 19:48Z: #7196 is merged ([PR 7202](https://github.com/qf-studio/pilot/pull/7202), 19:29Z). #7197 has [PR 7203](https://github.com/qf-studio/pilot/pull/7203): session review with no fault for the backend `claude-code`, set to merge on green checks. KNOWN LIMIT (no ticket): the backend `opencode` ignores `executor.session_model` (it reads only `executor.opencode.model`), and with the key set there a bootstrap or a chat turn whose answer names no model is recorded and priced under the wrong name; the docs say "each backend". The release is `v2.347.0`, after #7200 of TASK-695.** Before: 🚀 **TWO TICKETS DISPATCHED 12-22 18:23Z (each `pilot` + `no-decompose`): [pilot#7196](https://github.com/qf-studio/pilot/issues/7196) the default model of trivial tickets is a full id; [pilot#7197](https://github.com/qf-studio/pilot/issues/7197) the key `executor.session_model` for the chat and the bootstrap (blocked by #7196). The pull request of #7197 is held as a draft for a session review.** Before: 🚧 **12-22 18:23Z: planned with the founder's word of 12-22 ("ok" to both recommendations). Two tickets are ready for dispatch.**
**Created**: 2026-12-22
**Assignee**: Pilot

---

## Context

**Problem**:
Tests of 12-22 on the founder box (v2.346.0, Claude Code 2.1.299, `run_as_user`, test directories):

1. `claude -p --model claude-haiku` fails: "There's an issue with the selected model (claude-haiku). It may not exist or you may not have access to it." The full ids `claude-haiku-4-5-20251001` and `claude-haiku-5-5` work. The short name is the engine default for trivial tickets (`DefaultModelRoutingConfig` in `internal/executor/backend.go`), and the docs and the example config show it. A trivial ticket is rare, because the effort classifier raises it when it answers; no trivial ticket was run.
2. A chat turn and the Navigator bootstrap get no model from the engine on the backend `claude-code` (`chatTurnModel` returns an empty string). The CLI then picks its own default: Fable 5.1 on the founder box with no variable, Opus 5 on the hosted canary (0.34 USD for each chat turn, 1.12 USD for one bootstrap; the console session's numbers). The only pin is `executor.default_model`, which also replaces the model of each helper and changes the ticket routing (memory mem-368).

**Goal**:
A trivial ticket runs with the engine default. An operator or the hosted console sets the model of the chat and of the bootstrap with one config key, and no helper and no ticket changes its model.

---

## Known Pitfalls & Patterns

- **PITFALL** (mem-368): `executor.default_model` replaces each helper model. The new key must have no reader besides the chat and the bootstrap.
- **PITFALL** (`issue-body-backticked-paths-not-on-main-trip-base-presence-hold`): each backticked path in an issue body must exist on main.
- **Fact** (tested 12-22): `--model` wins over the variable `ANTHROPIC_MODEL`, so an explicit model for these sessions also wins over `default_model`.

---

## Acceptance Criteria

- [ ] The engine default for trivial tickets is a full model id, and no doc or example shows the short name.
- [ ] With `executor.session_model` set, a chat turn and the bootstrap pass it with `--model`; with no value they behave as today.
- [ ] No ticket run, helper or review reads the new key.

---

## Route

### Phase 1: The repair
- [x] 1. The default model of trivial tickets is a full id that the CLI accepts, in the code and in the docs. (#7196)
- [x] 2. A config key sets the model of the chat and of the bootstrap. (#7197, needs 1)

### Phase 2: The proof
- [x] 3. After a release: send the release number and the key name to the console session; it sets the key on the canary and reads the model of a chat turn. (operator, needs 2)

---

## Out of Scope

- A mapping of the short name in an existing config to a full id. The console changes its own value.
- A change of `executor.default_model` and of its effect on the helpers.
- The config of the founder box.
- A minimum version rule for the Claude Code CLI.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| The contract for the session model | The variable `ANTHROPIC_MODEL` in the daemon environment; `executor.default_model`; a new key | A new key (founder, 12-22) | The variable needs a change of the box set-up for each customer. `default_model` moves the helpers and the routing. |
| The default for trivial tickets | Haiku 4.5; Haiku 5.5 | `claude-haiku-4-5-20251001` (founder, 12-22) | Each helper of the engine already uses this id. A move to Haiku 5.5 is a separate decision. |

---

## Verify

```bash
go build ./...
go test -race -count=1 ./internal/executor/ -run 'ModelRouting|ChatTurn|NavigatorBootstrap|SessionModel'
```

---

## Done

- [x] Both tickets are merged and released.
- [x] The console session read the set model in a usage row of a chat turn on the canary.

---

## Legs

### LEG H1 — repo: qf-studio/pilot — title: fix(executor): the default model of trivial tickets is a full model id — Claude Code refuses the short name claude-haiku

probe: present qf-studio/pilot func[[:space:]]DefaultModelRoutingConfig\(
probe: present qf-studio/pilot func[[:space:]]TestDefaultModelRoutingConfig_TierValues\(
probe: absent  qf-studio/pilot const[[:space:]]DefaultHaikuMode[l][[:space:]]=

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-696. `DefaultModelRoutingConfig` in `internal/executor/backend.go` sets the model of trivial tickets to the short name claude-haiku. The engine passes the value to Claude Code with --model and does not change it. Claude Code 2.1.299 refuses that name (tested on 2026-12-22):

```
There's an issue with the selected model (claude-haiku). It may not exist or you may not have access to it.
```

The full id claude-haiku-4-5-20251001 works. The helpers of the engine already use that id.

## Scope

1. In `internal/executor/backend.go`, add an exported constant DefaultHaikuModel with the value "claude-haiku-4-5-20251001" beside `DefaultSonnetModel`, and use it for the field Trivial in `DefaultModelRoutingConfig`. Do not replace the literals in the helpers.
2. In the comments of `internal/executor/backend.go` that show the short names claude-haiku, claude-sonnet and claude-opus as config values or as defaults (the doc of the routing config and of its fields, the comment of the field Model of the execute options), write the real default ids. The default of the complex level is the Sonnet constant, not an Opus id.
3. Replace the short name claude-haiku with the full id in `configs/pilot.example.yaml`, `docs/content/concepts/execution-backends.mdx`, `docs/content/features/effort-routing.mdx`, `docs/content/getting-started/configuration.mdx` and `docs/content/guides/troubleshooting.mdx`.
4. In `docs/content/getting-started/configuration.mdx`, next to the key model_routing.trivial, add one sentence: the value goes to the agent program unchanged, so use a full model id.
5. No change of the routing logic, and no mapping of an old config value.

## Tests

- `TestDefaultModelRoutingConfig_TierValues` in `internal/executor/backend_test.go` expects the full id for the trivial level, as a literal.
- The tests in `internal/executor/model_routing_test.go` and `internal/executor/runner_test.go` that use the short name only as sample data stay as they are.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'ModelRouting'` passes; paste the output into the PR body.
- [ ] Set the field Trivial back to the short name -> TestDefaultModelRoutingConfig_TierValues fails
- [ ] The PR body has the output of a search for the short name in the folders configs and docs, with no hit.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The model of the helpers. The model of the chat and of the bootstrap. A move to a newer Haiku.

### LEG H2 — repo: qf-studio/pilot — title: feat(executor): the config key executor.session_model sets the model of chat turns and of the Navigator bootstrap — no helper and no ticket changes its model

probe: present qf-studio/pilot \)[[:space:]]chatTurnModel\(
probe: present qf-studio/pilot \)[[:space:]]executeNavigatorBootstrap\(
probe: absent  qf-studio/pilot yaml:"session_mode[l],omitempty"

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Blocked by: #7196

Navigator TASK-696. A chat turn (`internal/executor/chat_turn.go`) and the Navigator bootstrap (`executeNavigatorBootstrap` in `internal/executor/navigator_bootstrap.go`) take their model from `chatTurnModel`. For the backend claude-code it returns an empty string, so the engine passes no --model and logs "Omitting --model flag; worker will use its own default". The agent program then uses the variable ANTHROPIC_MODEL, which the engine sets only from the key executor.default_model, or its own default, which differs by host and account.

The key executor.default_model is no good pin for these sessions: it also replaces the model of the effort classifier, the complexity classifier, the subtask parser and two small helper calls, and the answer of the effort classifier changes the level of a ticket. Tested on 2026-12-22: --model wins over ANTHROPIC_MODEL.

## Scope

1. In `internal/executor/backend.go`, add the field SessionModel to `BackendConfig` with the yaml key session_model (omitempty), beside `DefaultModel`. Its comment says: the model of chat turns and of the Navigator bootstrap; it wins over default_model for these sessions; no ticket run, helper or review reads it; empty means the behaviour of today.
2. `chatTurnModel` returns the session model when it has a value (spaces trimmed), for each backend. With no value it returns what it returns today. Update its comment.
3. When the stream of a bootstrap gives no model name, the recorded model name is the session model when it has a value, and else the name that is recorded today.
4. No other code reads the key. `ResolveModel`, `fallbackModelName`, the model router, the reviews and the helpers do not change.
5. Docs: one row for executor.session_model in the executor table of `docs/content/getting-started/configuration.mdx`, a commented line in `configs/pilot.example.yaml` beside default_model, and one paragraph in `docs/content/features/effort-routing.mdx`: which sessions the key covers, and that default_model also replaces the model of the helpers.

## Tests

- A table test of `chatTurnModel`: claude-code with no key gives an empty string; claude-code with the key gives the key; claude-code with the key and default_model gives the key; a different backend with only default_model gives default_model; a value of only spaces counts as empty.
- `internal/executor/chat_turn_test.go`: with the key set, the execute options that the backend gets have that model.
- `internal/executor/navigator_bootstrap_test.go`: the same for the bootstrap.
- A test that with the key set and no default_model the effort classifier keeps its own configured model, and that a routed ticket gets the model of its level.
- A config load test: the yaml key fills the field.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'ChatTurn|NavigatorBootstrap|SessionModel|ModelRouting'` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/config/` passes; paste the output into the PR body.
- [ ] Make chatTurnModel ignore the new key -> the table test, the chat test and the bootstrap test fail
- [ ] Give the effort classifier the session model in the runner setup -> the test of the effort classifier fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The effect of default_model on the helpers. The model of the bot answers in the chat adapters (the keys bot.model and bot.answer_model). An effort setting for these sessions.

---

## Refs

- The questions of the console session of 12-22 and the tests on the founder box (18:04Z).
- Memory mem-368 (`executor.default_model`), TASK-581 (bootstrap cost).

---

**Last Updated**: 2026-12-22

## Refs

- H1 → https://github.com/qf-studio/pilot/issues/7196
- H2 → https://github.com/qf-studio/pilot/issues/7197
