# TASK-694: Claude 5.6 in the price table and as the default — a run on Sonnet 5.6 or Opus 5.6 has the right cost estimate, and the code default is Sonnet 5.6

**Status**: ✅ **COMPLETE 12-22 19:12Z, archived: #7179 is released in v2.346.0 and the cost read is done (the box, through MCP). Sonnet 5.6: the estimate equals the reported cost in two bootstrap runs. Opus 5.6: the estimate follows the list price; the reported cost is exactly half of it in 8 of 9 rows after 16:00Z (the ninth, GH-7189: 3.50 estimated, 1.98 reported), because the CLI on the box prices the model wrongly. Read the estimate for Opus 5.6. The earlier note in this doc that the cache write tokens explain the gap is wrong.** Before: ✅ **12-22 11:41Z: #7179 merged by PR 7181 and released in v2.346.0; the founder box runs it. Notes of the review of Pilot (minor, no ticket): the config reference `docs/content/getting-started/configuration.mdx` still shows the old default ids, and the dashboard example sets a key that no code reads. Open: the read of one Opus 5.6 run and one Sonnet 5.6 run after the release (estimated against reported cost).** Before: 🚀 **M1 DISPATCHED 12-22 10:09Z → [pilot#7179](https://github.com/qf-studio/pilot/issues/7179) (`pilot` + `no-decompose`): the price rows for Sonnet 5.6 and Opus 5.6, and the default model Sonnet 5.6. Nothing is held; no draft hold.** Before: 🚧 **12-22 10:08Z: planned with the founder's word of 12-22 ("let's do a small ticket"). One ticket is ready for dispatch.**
**Created**: 2026-12-22
**Assignee**: Pilot

---

## Context

**Problem**:
The founder box runs on `claude-sonnet-5-6` and `claude-opus-5-6` since 12-22 09:18Z (a config change of the box, with the founder's word). The code does not know these ids.

1. The price table (`internal/pricing/pricing.go`) has no row for them. An Opus 5.6 id matches the row of Opus 5 (5 and 25 USD for 1M tokens, cache read 10% of input). The list price of Opus 5.6 is 4 and 20 USD, cache read 0.20 USD. A Sonnet 5.6 id matches the row of Sonnet 5, whose cache read rate is 0.20 USD; the list price of Sonnet 5.6 is 0.10 USD.
2. The first run on Opus 5.6 shows the gap (the box, through MCP, `pilot_usage`): execution `265e4188-53ba-4cfc-9ce4-6a68d6f07580` (GH-7176), 14 input tokens, 5,184 output tokens, 323,598 cache read tokens, 49,182 cache write tokens: the estimated cost is 0.783 USD, the reported cost is 0.281 USD.
3. The code defaults name Sonnet 5.5: `DefaultSonnetModel` in `internal/executor/backend.go` and `DefaultModel` in `internal/memory/metrics.go`. The example config and the docs name it too.

**Goal**:
A run on Sonnet 5.6 or Opus 5.6 gets its cost estimate from the list prices of that model. A new install of Pilot uses Sonnet 5.6 where it used Sonnet 5.5.

---

## Known Pitfalls & Patterns

- **Pattern** (`internal/pricing/pricing.go`): the table is matched from top to bottom and by substring. A row of a more specific id stands before the row of a more general one.
- **PITFALL** (`issue-body-backticked-paths-not-on-main-trip-base-presence-hold`): each backticked path in an issue body must exist on main.
- **Fact** (Anthropic model list, read 12-22): Claude Opus 5.6 = `claude-opus-5-6`, 4 and 20 USD for 1M tokens, cache read 0.20 USD. Claude Sonnet 5.6 = `claude-sonnet-5-6`, 2 and 10 USD, cache read 0.10 USD. The 5.6 models use the effort `medium` when a call sets none (Sonnet 5.5 used `high`), and they refuse a call that turns thinking off.

---

## Acceptance Criteria

- [ ] The price functions give 4, 20 and 0.20 USD for an Opus 5.6 id and 2, 10 and 0.10 USD for a Sonnet 5.6 id, also with a provider prefix or a date suffix.
- [ ] The ids of Opus 5.5, Opus 5, Sonnet 5.5 and Sonnet 5 keep their present rates.
- [ ] `DefaultSonnetModel` and `DefaultModel` are `claude-sonnet-5-6`, and a test fails when the two differ.
- [ ] The example config and the docs name the 5.6 ids where they named the 5.5 ids as a recommendation.

---

## Route

### Phase 1: The repair
- [x] 1. The price table has rows for Sonnet 5.6 and Opus 5.6, and the code default is Sonnet 5.6. (#7179)

### Phase 2: The proof
- [ ] 2. After a release: read `pilot_usage` for one Opus 5.6 run and one Sonnet 5.6 run on the box, and compare the estimated cost with the reported cost. (operator, needs 1)

### Side tracks
- [ ] Find out whether the pre-PR review, the post-merge review and the chat answer pass an effort to the model. The 5.6 models use `medium` when a call sets none.
- [ ] The estimate of the GH-7176 run stays about two times the reported cost with the new row too (about 0.56 USD against 0.281 USD). The rest of the gap is in the cache write tokens (the estimate prices them at 1.25 or 2 times the input rate). Not explained.

---

## Implementation

### Phase 1: LEG M1
**Files**:
- `internal/pricing/pricing.go`, `internal/pricing/pricing_test.go` - the two rows and their test cases
- `internal/executor/backend.go`, `internal/memory/metrics.go` - the default ids
- `configs/pilot.example.yaml`, `docs/content/features/effort-routing.mdx`, `docs/content/features/conversational-bot.mdx`, `docs/content/features/evaluation-system.mdx`, `docs/content/features/dashboard.mdx` - the texts

---

## Out of Scope

- The Haiku ids of the classifiers and of the chat.
- The price rule for cache write tokens.
- The effort that a review or a chat answer passes to the model.
- The config of a running box.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| New rows or wider rows | Change the 5.5 rows to match both 5.5 and 5.6; add one row for each 5.6 id | One row for each id | The cache read rates of a next model can differ again. One row for each id keeps each rate visible. |
| The code default | Keep Sonnet 5.5; move to Sonnet 5.6 | Sonnet 5.6 | Same price, the founder box already runs it, and Claude Code 2.1.299 accepts the id (tested on the box, 12-22). |

---

## Verify

```bash
go build ./...
go test -race -count=1 ./internal/pricing/ ./internal/memory/ -run 'ModelRates|Cost|DefaultModel'
go test -race -count=1 ./internal/executor/ ./internal/config/ -run 'DefaultSonnetModel|ModelRouting|Default'
```

---

## Done

- [ ] The ticket is merged and released.
- [ ] One Opus 5.6 run and one Sonnet 5.6 run on the box are read after the release; the estimated cost and the reported cost are recorded here.

---

## Legs

### LEG M1 — repo: qf-studio/pilot — title: feat(pricing): Claude Sonnet 5.6 and Opus 5.6 have their own price rows, and the default model is Sonnet 5.6

probe: present qf-studio/pilot func[[:space:]]TestModelRatesAndCacheReadRate\(
probe: present qf-studio/pilot func[[:space:]]CacheReadRate\(
probe: present qf-studio/pilot func[[:space:]]TestDefaultSonnetModel_Value\(
probe: present qf-studio/pilot const[[:space:]]DefaultSonnetModel[[:space:]]=
probe: absent  qf-studio/pilot contains:[[:space:]]\[\]string\{"opus-5-[6]"\}

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-694. The price table `table` in `internal/pricing/pricing.go` is matched from top to bottom by substring; the first row that matches wins. It has rows for the ids with "opus-5-5", "opus-5", "sonnet-5-5" and "sonnet-5". It has no row for Claude Opus 5.6 (the id claude-opus-5-6) and Claude Sonnet 5.6 (the id claude-sonnet-5-6). An Opus 5.6 id falls to the row of Opus 5: 5 and 25 USD for 1M tokens, and a cache read rate of 10% of input. A Sonnet 5.6 id falls to the row of Sonnet 5, with a cache read rate of 0.20 USD.

The list prices (USD for 1M tokens): Claude Opus 5.6: input 4.00, output 20.00, cache read 0.20. Claude Sonnet 5.6: input 2.00, output 10.00, cache read 0.10.

The code defaults name the model before: the constant `DefaultSonnetModel` in `internal/executor/backend.go` is "claude-sonnet-5-5", and the constant `DefaultModel` in `internal/memory/metrics.go` mirrors it (the `memory` package cannot import the `executor` package).

## Scope

1. In `internal/pricing/pricing.go`, add one row for the ids that contain "opus-5-6" (4.00, 20.00, cache read 0.20) and one row for the ids that contain "sonnet-5-6" (2.00, 10.00, cache read 0.10). Put each row before the more general row that matches the id today. Update the comment of `CacheReadRate` so that it names the two new rates.
2. Do not change the rates of a present row, the default rates, or the factors of the cache write tokens.
3. Set `DefaultSonnetModel` to "claude-sonnet-5-6" and `DefaultModel` in `internal/memory/metrics.go` to the same value. Update the comments beside them.
4. Add a test in the `executor` package that fails when `DefaultSonnetModel` and the `DefaultModel` of the `memory` package differ, when no such test exists.
5. Update each test that states the old default id as a literal on purpose (for example `TestDefaultSonnetModel_Value` in `internal/executor/backend_test.go` and the default check in `internal/config/config_test.go`). Do not change a test that uses the id "claude-sonnet-5-5" only as sample data of a run.
6. Update the texts that recommend the old ids: the model routing example in `configs/pilot.example.yaml`, and the examples in `docs/content/features/effort-routing.mdx`, `docs/content/features/conversational-bot.mdx`, `docs/content/features/evaluation-system.mdx` and `docs/content/features/dashboard.mdx`. A Sonnet 5.5 id becomes the Sonnet 5.6 id, and an Opus 5.5 id becomes the Opus 5.6 id. Leave the sample output in `docs/content/features/replay.mdx` as it is.
7. Do not change a Haiku id, the effort values, or a model id of a different provider.

## Tests

- In `internal/pricing/pricing_test.go`, extend `TestModelRatesAndCacheReadRate`: the ids claude-opus-5-6 and claude-sonnet-5-6, each also with a provider prefix (us.anthropic.) and with a date suffix, give the rates of the Scope. The ids of Opus 5.5, Opus 5, Sonnet 5.5 and Sonnet 5 give their present rates.
- In `TestCost`, add one case with the tokens of a real run on Opus 5.6: 14 input, 5,184 output, 323,598 cache read, no cache write. The cost is (14 x 4.00 + 5,184 x 20.00 + 323,598 x 0.20) / 1,000,000 USD.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/pricing/ ./internal/memory/` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ ./internal/config/ -run 'DefaultSonnetModel|Default'` passes; paste the output into the PR body.
- [ ] Remove the row of the Opus 5.6 id from the table -> the rate test of that id fails
- [ ] Move the row of the Sonnet 5.6 id behind the row of Sonnet 5 -> the cache read test of that id fails
- [ ] Set DefaultModel of the memory package back to the old id -> the test that compares the two constants fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The price rule for cache write tokens. The Haiku ids. The effort of a review or of a chat answer. The config of a running daemon.

---

## Refs

- The model list of Anthropic (ids and list prices), read on 12-22.
- The box, through MCP (`pilot_usage`): the run of GH-7176 on Opus 5.6.

---

**Last Updated**: 2026-12-22

## Refs

- M1 → https://github.com/qf-studio/pilot/issues/7179
