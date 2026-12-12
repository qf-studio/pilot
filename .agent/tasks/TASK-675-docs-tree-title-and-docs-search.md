# TASK-675: Docs read API for the console Docs page — a title on each entry of the docs tree, and a text search over the documents

**Status**: ✅ **12-12 19:23Z: released in v2.337.0 (12-09 15:03Z). The box runs v2.339.0 since 12-12 15:21Z. The MCP tool `pilot_docs_search` calls the search route since v2.338.0. Open: a read of `title` and of a search answer on the box, and the console side.** Before: ✅ **12-09 00:00Z: both tickets are merged and reviewed, no defect (PR 6976 for the title, PR 6977 for the search). Open: the release of 12-09 and the console side (the proxy allow-list entry `docs/search`).** Before: 🚀 **12-08 23:04Z: two tickets dispatched with the founder's go (`pilot` + `no-decompose`): the title on each entry of the docs tree ([#6972](https://github.com/qf-studio/pilot/issues/6972)), the docs search route ([#6973](https://github.com/qf-studio/pilot/issues/6973), after the first).** The console session has the numbers and the names.
**Created**: 2026-12-08
**Assignee**: Navigator session (research), then Pilot

---

## Context

**Problem**: the console builds a new Docs page: a text list of the documents and a document page. The console reads the daemon through its proxy (the three routes `GET /api/v1/docs/tree`, `GET /api/v1/docs/file`, `GET /api/v1/docs/summary`, all in `internal/gateway/docs.go`). Two parts of the new page have no data:

1. **The list shows a title on each row, and the tree answer has none.** An entry of the tree holds `path`, `type`, `kind`, `sizeBytes` and `modifiedAt`. The tree walk reads no file content. The console can get a title only with one `docs/file` call for each document (about 1,270 documents in this repository).
2. **The page has a search field, and the daemon has no search over the text of the documents.** The function Search of the knowledge graph in the package internal/memory reads graph nodes, not the Markdown files, and no route calls it.

The console session asked for both on 2026-12-08. Its UI tickets ship without the two parts; nothing waits on this task.

**Goal**: each entry of the docs tree answer carries a `title`. A new read-only route `GET /api/v1/docs/search` finds documents by a text and returns the path, the title and one matched line. Both follow the access rules of the docs tree: the bearer check, the project check, the path guard, the 512 KB limit, and no read of graph.json.

**Facts from the research (2026-12-08, origin/main)**:

- The routes are registered in `internal/gateway/server.go` on the API mux, behind the bearer middleware. The handlers also refuse each method that is not GET.
- `walkDocsTree` walks four directories below `.agent` (system, sops, tasks, knowledge/memories), lists only files that end in `.md`, and adds the top-level README. It uses `d.Info()` (no follow of a symbolic link), has no cache and no limit. `handleDocsTree` cuts the list by `?limit=` after the walk. `buildDocsSummary` calls the same walk.
- `resolveDocsFilePath` is the path guard: no absolute path, no `..`, both sides through EvalSymlinks, the result inside the root and inside one of the four directories or exactly the README.
- `handleDocsFile` refuses a file over `docsMaxFileBytes` (512 KB). One document of this repository is larger.
- The package has no function that reads a first heading or a front matter block.
- The docs handlers have no redaction step. A title and a matched line show text that `docs/file` already serves in full.
- The allow-list of the console proxy is in the console repository. The new route needs an entry there.

---

## Known Pitfalls & Patterns

- **PITFALL** (95%, base-presence-gate-false-positives-hold-then-silent-needs-human): the daemon reads each backticked token of the shape `x/y.ext` in a ticket text as a file that must exist on main. The two ticket texts below put only existing files in backticks; a route with a query and the name graph.json stay plain text.
- **PITFALL** (research of 12-08): the tree walk lists a symbolic link under its own path and does not follow it. A new content read that opens the listed path directly leaves the allowed directories. Each content read of both tickets goes through `resolveDocsFilePath`.
- **PATTERN** (research of 12-08): each docs route uses `resolveDocsAgentRoot` for the project check and gives the same 404 text for an unknown project, a missing file and a path outside the allowed directories. The search route keeps this.

---

## Acceptance Criteria

- [ ] Each entry of the answer of `GET /api/v1/docs/tree` has a field `title` that is a text and never null or absent.
- [ ] The title is the first level-1 heading of the document; a document with no such heading has its file name without the ending `.md`.
- [ ] `GET /api/v1/docs/search?q=<text>` returns the documents whose text holds the query, each with `path`, `type`, `kind`, `title` and `snippet`.
- [ ] The search refuses an unknown project with the same 404 text as the tree, and reads no file outside the four directories and the README.
- [ ] The answer of `GET /api/v1/docs/summary` and its cost do not change.

---

## Route

### Phase 1: The title
- [x] 1. Each entry of the docs tree answer carries the title of its document (the first heading, else the file name) (#6972)

### Phase 2: The search
- [x] 2. A new read-only route finds documents by a text and returns the path, the title and one matched line (#6973, needs 1)

### Side tracks
- [ ] The console adds the route `docs/search` to the allow-list of its proxy and binds the two names (the console session; its repository)

### Waits for you
- (nothing)

---

## Legs

Two tickets. Both change `internal/gateway/docs.go`, and the search uses the title function of the first ticket, so they run one after the other.

### LEG D1 — repo: qf-studio/pilot — title: feat(gateway): each entry of the docs tree answer carries the title of its document — the first heading of the file, else the file name

probe: present qf-studio/pilot type[[:space:]]docsTreeEntry[[:space:]]struct
probe: present qf-studio/pilot func[[:space:]]walkDocsTree\(agentRoot
probe: present qf-studio/pilot func[[:space:]]resolveDocsFilePath\(agentRoot
probe: absent  qf-studio/pilot func[[:space:]]docsFirstH[1]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-675. The console shows the documents of a project in a list and needs a title for each row. The answer of GET /api/v1/docs/tree (the type docsTreeEntry in `internal/gateway/docs.go`) holds path, type, kind, sizeBytes and modifiedAt, and no title. The function walkDocsTree builds the list from directory entries and reads no file content. The handler handleDocsTree cuts the list by the query value limit after the walk. The function buildDocsSummary calls the same walk for the route docs/summary.

The walk lists a symbolic link under its own path and does not follow it. The function resolveDocsFilePath is the guard that the route docs/file uses before it reads a file: it resolves symbolic links and accepts only a result inside the allowed directories.

The JSON names of this answer are a contract with the console. The new name is exactly `title`.

## Scope

1. `internal/gateway/docs.go`: a new field Title (string) on docsTreeEntry with the JSON name title, with no omitempty. The value is never empty.
2. A new function with the name docsFirstH1 that gets the root of the .agent directory and the relative path of an entry and returns the title:
   - It resolves the path with resolveDocsFilePath. When the guard refuses the path, or the file cannot be opened, it returns the fallback.
   - It reads at most the first 4096 bytes of the file (a constant with a comment), not the full file.
   - When the first line is exactly three hyphens, it skips the lines up to and including the next line of exactly three hyphens (a front matter block). When the block does not end inside the bytes that were read, it returns the fallback.
   - It skips each line inside a fenced code block (a line that starts with three backticks or three tildes opens and closes a block).
   - The title is the text of the first line that starts with one hash character and one space, with the mark, the space around it and closing hash characters removed. A line that starts with two or more hash characters is not a title.
   - A title longer than 200 characters (runes, not bytes) is cut to 200. A last character that the byte limit cut in the middle is dropped, so the result is always valid UTF-8.
   - The fallback is the base name of the path without the ending .md.
3. handleDocsTree fills Title for each entry AFTER the cut by limit, so a call with a small limit reads few files. The README entry gets its title the same way.
4. walkDocsTree and buildDocsSummary read no file content after this change. Do not put the title read inside walkDocsTree.
5. `.agent/system/FEATURE-MATRIX.md`: the row "Docs read API" names the new field and its rule in one sentence.
6. Tests in `internal/gateway/docs_test.go`, table-driven, with the helpers that exist there (docsWriteFile, buildDocsFixture, newTestServerWithDocsProject). Test names begin with TestHandleDocsTree_Title or TestDocsFirstH1. Cases of the function: a heading on the first line; a heading after a front matter block; a file with no heading (file name); only a level-2 heading (file name); a heading inside a fenced code block before a real heading (the real heading); an empty file (file name); a front matter block with no end (file name); a heading of 300 characters (cut to 200, valid UTF-8); a heading after byte 4096 (file name). Cases of the handler: each entry of the answer has a title that is not empty; the README entry has its heading; with limit 1 exactly one entry comes back and it has a title; a symbolic link inside the system directory that points to a Markdown file outside the .agent directory is listed with its file name as the title and the text of the outside file is in no part of the answer (skip this case when the operating system refuses the link).

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/gateway/ -run Docs` passes; paste the output into the PR body.
- [ ] Open the listed path directly in docsFirstH1 with no call of resolveDocsFilePath -> the symbolic link case fails
- [ ] Remove the skip of fenced code blocks -> the code block case fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A cache of titles. A title from a front matter key. A change of walkDocsTree, of the routes docs/file and docs/summary, or of the order of the entries. A search route (a second issue adds it). The console repository.

## Refs

- Navigator TASK-675 in this repo

---

### LEG D2 — repo: qf-studio/pilot — title: feat(gateway): a read-only search over the text of the project documents — GET /api/v1/docs/search returns the path, the title and one matched line

probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]resolveDocsAgentRoot\(
probe: present qf-studio/pilot func[[:space:]]walkDocsTree\(agentRoot
probe: present qf-studio/pilot apiMux\.HandleFunc\("GET[[:space:]]/api/v1/docs/summary"
probe: absent  qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]handleDocsSearc[h]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It needs #{{D1}} merged first (the function docsFirstH1 and the field title).

Navigator TASK-675. The console gets a search field on its Docs page. The daemon serves the documents of a project with three read-only routes in `internal/gateway/docs.go`, registered in `internal/gateway/server.go` on the API mux behind the bearer middleware: docs/tree, docs/file and docs/summary. No route searches the text of the documents. The function Search of the knowledge graph in the package internal/memory reads graph nodes, a different set of data; do not use it.

The rules of the docs routes that the new route keeps: only GET; the project check of resolveDocsAgentRoot with its two 404 texts; a file is read only after resolveDocsFilePath accepts its path; a file over docsMaxFileBytes is not served; the file graph.json is never read; errors go out through docsError.

The route name and the JSON names are a contract with the console. Use them exactly as written here.

## Scope

1. `internal/gateway/server.go`: register GET /api/v1/docs/search beside the three docs routes, with the handler handleDocsSearch.
2. `internal/gateway/docs.go`: the handler handleDocsSearch.
   - Query values: project (optional, the same rule as the tree), q (needed), limit (optional).
   - q is trimmed. Fewer than 2 characters or more than 200 characters (runes) gives status 400 with the text "query must have 2 to 200 characters".
   - limit: not a number or below 1 gives status 400 with the text "malformed limit" (the text that the tree uses). No value means 20. A value above 50 means 50.
   - The file list comes from walkDocsTree (the same documents and the same order by path as the tree).
   - For each entry: stop when the context of the request is done; resolve the path with resolveDocsFilePath and skip the entry when the guard refuses it; skip a file larger than docsMaxFileBytes; read the file; find the first line that holds q, with no difference between capital and small letters, as a plain text and not as a pattern.
   - One result for each document that has a match. The answer never holds two entries of one path.
   - The snippet is the first matched line with the space at both ends removed, cut to 200 characters (runes), plain text with no added marks.
   - The title comes from docsFirstH1.
   - The search stops when it has limit results. The field truncated is true when one more document with a match exists after the last result (read on until the next match or the end to know this).
3. The answer, written with writeJSON, has exactly these names: query (the trimmed q), entries (a list, an empty list and not null when nothing matches), truncated (true or false). Each entry: path, type, kind (the same values as in the tree, null when the tree gives null), title, snippet.
4. `.agent/system/FEATURE-MATRIX.md`: a new row "Docs search" below the row "Docs summary read", with the route, the query values, the limits and the answer names.
5. Tests in `internal/gateway/docs_test.go`, table-driven, test names that begin with TestHandleDocsSearch: a match in one document (path, type, kind, title and snippet are right); a query in capital letters finds text in small letters; no match gives status 200 with an empty list and truncated false; a query of one character, a query of 201 characters and a missing q give 400; limit 0 and limit "x" give 400; three documents with a match and limit 2 give two entries and truncated true; limit 500 works as 50; a document with the text on three lines gives one entry with the first line; a line of 500 characters gives a snippet of 200; a file over 512 KB with the text is not in the answer; the text only in the file graph.json gives no entry; an unknown project gives 404 with the same text as the tree; a project with no .agent directory gives the same 404 text as the tree for that case; the method POST gives 405; a symbolic link inside the system directory that points to a file outside the .agent directory with the text gives no entry (skip this case when the operating system refuses the link); a request whose context is cancelled before the call returns with no panic.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/gateway/ -run Docs` passes; paste the output into the PR body.
- [ ] Read each listed path directly with no call of resolveDocsFilePath -> the symbolic link case fails
- [ ] Remove the size check -> the case of the file over 512 KB fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

An index or a cache. A pattern search, a search of several words, a score or an order by relevance. Marks around the match in the snippet. A search in file names only. The routes docs/tree, docs/file and docs/summary. The knowledge graph. The console repository and the allow-list of its proxy.

## Refs

- Navigator TASK-675 in this repo

---

## Out of Scope

- A cache of titles or a search index. The tree call reads at most 4 KB of each listed document (about 1,270 small reads in this repository); a search reads each document once (about 9.5 MB). Measure on the box before a cache is planned.
- Redaction of titles and matched lines. `docs/file` serves the same text in full today.
- A search over graph.json, over code, or over more than one project.
- The console side: the proxy allow-list entry for `docs/search`, a delay between key presses and requests, the output encoding of the snippet.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| Where the title is read | Inside the tree walk; in the tree handler after the cut by limit | In the handler | The summary route calls the same walk and must not pay for titles; a small limit reads few files |
| Source of the title | The first level-1 heading; a front matter key; both | The heading only | One rule that a person can predict; old memory files with front matter get their file name |
| How much of a file the title read takes | The full file; the first 4096 bytes | 4096 bytes | A heading is at the top; the tree is called often and has no cache |
| Shape of `title` | A text that can be null; a text that is never empty | Never empty | The console needs no fallback rule of its own |
| Search method | A scan of the files for each request; an index | A scan | About 9.5 MB for each request is acceptable for an action of a person; no state to keep correct |
| Result unit of the search | Each matched line; one entry for each document | One for each document | The page lists documents; the answer stays small |
| One ticket or two | One; two | Two | The title is useful alone and is the smaller change; the search needs the title function |

---

## Verify

```bash
go build ./...
go test -race -count=1 ./internal/gateway/ -run Docs
```

---

## Done

- [x] The two tickets are merged and reviewed
- [ ] A release holds them and the box runs it
- [ ] The console session has the ticket numbers and the exact names (`title`; `GET /api/v1/docs/search` with `q`, `limit`, `project`; `query`, `entries`, `truncated`, `path`, `type`, `kind`, `title`, `snippet`)

---

## Refs

- Research of 2026-12-08 (session report): the docs handlers, their access rules, the size of the document set, the tests
- Request of the console session of 2026-12-08 (console redesign, the new Docs page)

---

**Last Updated**: 2026-12-08

## Refs

- D1 → https://github.com/qf-studio/pilot/issues/6972
- D2 → https://github.com/qf-studio/pilot/issues/6973
