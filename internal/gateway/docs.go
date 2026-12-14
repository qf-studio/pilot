package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/qf-studio/pilot/internal/comms"
	"github.com/qf-studio/pilot/internal/memory"
)

// docsMaxFileBytes is the hard size cap for GET /api/v1/docs/file (founder
// decision 2026-08-19: hard-reject with 413, no partial-content semantics).
const docsMaxFileBytes = 512 * 1024

// docsReadmeName is the one top-level file served alongside the four walked
// subtrees (GH-5003 contract).
const docsReadmeName = "DEVELOPMENT-README.md"

// docsNotFoundMsg is the single body shared by "unknown project", "file not
// found", and "path outside allowlist" (GH-5003 error ladder: same body —
// no existence leak, the orgOwnershipCheck philosophy).
const docsNotFoundMsg = "not found"

// docsSubtree describes one of the .agent subdirectories handleDocsTree
// walks, mapping its directory name (relative to .agent/) to the "type"
// value in the tree response.
type docsSubtree struct {
	dir      string
	docsType string
}

// docsSubtrees are the four subtrees the GH-5003 contract walks recursively.
// knowledge/memories (not all of knowledge/) is deliberate: it naturally
// excludes .agent/knowledge/graph.json, which the contract says must never
// be listed or served in v1 (it's an index, not a doc — founder call).
var docsSubtrees = []docsSubtree{
	{"system", "system"},
	{"sops", "sop"},
	{"tasks", "task"},
	{filepath.Join("knowledge", "memories"), "knowledge"},
}

// docsMemoryKinds maps the immediate child directory under
// knowledge/memories to the "kind" value on knowledge entries, mirroring
// memory_writer.py's {type}s/{slug}.md convention (nav-graph skill).
var docsMemoryKinds = map[string]string{
	"patterns":  "pattern",
	"pitfalls":  "pitfall",
	"learnings": "learning",
	"decisions": "decision",
}

// docsErrorBody is the JSON shape for every docs-route error response,
// including the distinguishable "no .agent directory" body the contract
// requires so the console can render "not a Navigator-managed repo".
type docsErrorBody struct {
	Error string `json:"error"`
}

func docsError(w http.ResponseWriter, status int, msg string) {
	writeJSONStatus(w, status, docsErrorBody{Error: msg})
}

// docsTreeEntry is one file in the GET /api/v1/docs/tree response. Title is
// filled by handleDocsTree after the limit cut (docsFirstH1), never by
// walkDocsTree, and is never empty.
type docsTreeEntry struct {
	Path       string    `json:"path"`
	Title      string    `json:"title"`
	Type       string    `json:"type"`
	Kind       *string   `json:"kind"`
	SizeBytes  int64     `json:"sizeBytes"`
	ModifiedAt time.Time `json:"modifiedAt"`
}

// docsCounts is the knowledge/memories/{patterns,pitfalls,learnings,decisions}
// .md file counts — computed by counting files, never by parsing graph.json
// (founder call, same as the listing rule above).
type docsCounts struct {
	Patterns  int `json:"patterns"`
	Pitfalls  int `json:"pitfalls"`
	Learnings int `json:"learnings"`
	Decisions int `json:"decisions"`
}

type docsTreeResponse struct {
	Root    string          `json:"root"`
	Entries []docsTreeEntry `json:"entries"`
	Counts  docsCounts      `json:"counts"`
}

type docsFileResponse struct {
	Path       string    `json:"path"`
	Content    string    `json:"content"`
	SizeBytes  int64     `json:"sizeBytes"`
	ModifiedAt time.Time `json:"modifiedAt"`
}

// resolveDocsAgentRoot resolves the request's ?project= and returns the
// .agent/ directory to serve from. The value is matched, in this order,
// against: nothing (no value: the daemon's docsProjectPath), the
// docsProjectPath itself, the name of a configured project
// (gitGraphProjects.GetProjectByName, case-insensitive), and the path of a
// configured project (ListProjects). Paths are compared in canonical form
// (the #4297 lesson: compare canonicalized forms, not raw strings). Anything
// else is an unknown project. With no registry set, only the first two
// matches exist (the GH-5003 behavior).
//
// Decision: ?project= is only ever a lookup key (the handleGitGraph rule).
// The path served comes from SetDocsProjectPath or from the config, never
// from the request, so no request value is joined into a filesystem path.
//
// Decision (TASK-549, founder 2026-12-14): a configured project other than
// the docs project is served only when the dashboard scope is all
// (dashboardProjectPath == ""). In a scope of one project it answers the
// unknown-project body, so the answer does not tell that the project exists.
//
// Returns ok=false with the status/body already decided by the caller's
// contract: unknown project and "no .agent directory" are distinguished
// (the former shares docsNotFoundMsg with file-not-found; the latter has
// its own body because the console reads the difference to render "not a
// Navigator-managed repo").
func (s *Server) resolveDocsAgentRoot(r *http.Request) (agentRoot string, status int, msg string, ok bool) {
	s.mu.RLock()
	configured := s.docsProjectPath
	projects := s.gitGraphProjects
	scopeAll := s.dashboardProjectPath == ""
	s.mu.RUnlock()

	projectPath := configured
	if reqProject := r.URL.Query().Get("project"); reqProject != "" {
		projectPath = ""
		canonConfigured := ""
		if configured != "" {
			canonConfigured = memory.CanonicalizeProjectPath(configured)
		}
		if canonConfigured != "" && memory.CanonicalizeProjectPath(reqProject) == canonConfigured {
			projectPath = configured
		} else if registered := docsRegistryProjectPath(projects, reqProject); registered != "" {
			own := canonConfigured != "" && memory.CanonicalizeProjectPath(registered) == canonConfigured
			if !own && !scopeAll {
				return "", http.StatusNotFound, docsNotFoundMsg, false
			}
			projectPath = registered
		}
	}
	if projectPath == "" {
		return "", http.StatusNotFound, docsNotFoundMsg, false
	}

	agentRoot = filepath.Join(projectPath, ".agent")
	info, err := os.Stat(agentRoot)
	if err != nil || !info.IsDir() {
		return "", http.StatusNotFound, "no .agent directory", false
	}

	return agentRoot, 0, "", true
}

// docsRegistryProjectPath returns the configured path of the project that
// reqProject names, by name first and then by canonical path, or "" when
// projects is nil or no configured project matches. The returned path is
// always the config's, never reqProject.
func docsRegistryProjectPath(projects comms.ProjectSource, reqProject string) string {
	if projects == nil {
		return ""
	}
	if p := projects.GetProjectByName(reqProject); p != nil && p.Path != "" {
		return p.Path
	}
	canonReq := memory.CanonicalizeProjectPath(reqProject)
	for _, p := range projects.ListProjects() {
		if p != nil && p.Path != "" && memory.CanonicalizeProjectPath(p.Path) == canonReq {
			return p.Path
		}
	}
	return ""
}

// handleDocsTree serves GET /api/v1/docs/tree?project=<name|path>&limit=<n>
// (GH-5003 / TASK-466 read leg). Walks the four Navigator subtrees plus the
// top-level README and returns a flat, sorted entry list with per-kind
// knowledge counts.
func (s *Server) handleDocsTree(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		docsError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	agentRoot, status, msg, ok := s.resolveDocsAgentRoot(r)
	if !ok {
		docsError(w, status, msg)
		return
	}

	limit := -1
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			docsError(w, http.StatusBadRequest, "malformed limit")
			return
		}
		limit = n
	}

	entries, counts, err := walkDocsTree(agentRoot)
	if err != nil {
		docsError(w, http.StatusInternalServerError, "failed to walk docs tree")
		return
	}

	if limit >= 0 && limit < len(entries) {
		entries = entries[:limit]
	}

	// Decision: titles are read after the limit cut so a small ?limit= reads
	// few files; walkDocsTree (shared with docs/summary) stays content-free.
	for i := range entries {
		entries[i].Title = docsFirstH1(agentRoot, entries[i].Path)
	}

	writeJSON(w, docsTreeResponse{
		Root:    ".agent",
		Entries: entries,
		Counts:  counts,
	})
}

// handleDocsFile serves GET /api/v1/docs/file?project=<name|path>&path=<relative>
// (GH-5003 / TASK-466 read leg). path is relative to .agent/ and must
// resolve inside one of docsSubtrees or be the top-level README; validation
// is allowlist-shaped, never an arbitrary filesystem read.
func (s *Server) handleDocsFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		docsError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	agentRoot, status, msg, ok := s.resolveDocsAgentRoot(r)
	if !ok {
		docsError(w, status, msg)
		return
	}

	relPath := r.URL.Query().Get("path")
	if relPath == "" {
		docsError(w, http.StatusBadRequest, "missing path")
		return
	}
	if !strings.HasSuffix(relPath, ".md") {
		docsError(w, http.StatusBadRequest, "path must reference a .md file")
		return
	}

	resolved, ok := resolveDocsFilePath(agentRoot, relPath)
	if !ok {
		docsError(w, http.StatusNotFound, docsNotFoundMsg)
		return
	}

	info, err := os.Stat(resolved)
	if err != nil || info.IsDir() {
		docsError(w, http.StatusNotFound, docsNotFoundMsg)
		return
	}

	if info.Size() > docsMaxFileBytes {
		docsError(w, http.StatusRequestEntityTooLarge, "file exceeds 512KB limit")
		return
	}

	content, err := os.ReadFile(resolved)
	if err != nil {
		docsError(w, http.StatusNotFound, docsNotFoundMsg)
		return
	}

	writeJSON(w, docsFileResponse{
		Path:       filepath.ToSlash(filepath.Clean(relPath)),
		Content:    string(content),
		SizeBytes:  info.Size(),
		ModifiedAt: info.ModTime().UTC(),
	})
}

// resolveDocsFilePath validates relPath (already known to end in ".md")
// against the allowlist and returns the real, symlink-resolved absolute
// path to read. Rejects "..", absolute paths, and symlink escapes by
// resolving both agentRoot and the candidate through EvalSymlinks and
// checking the result is still inside agentRoot and inside one of
// docsSubtrees (or is exactly the top-level README) — never an arbitrary
// filesystem read. A candidate that doesn't exist also fails here
// (EvalSymlinks errors on a missing path), which is intentional: "file not
// found" and "path outside allowlist" share the same 404 body upstream.
func resolveDocsFilePath(agentRoot, relPath string) (string, bool) {
	if filepath.IsAbs(relPath) {
		return "", false
	}
	cleaned := filepath.Clean(relPath)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", false
	}

	resolvedRoot, err := filepath.EvalSymlinks(agentRoot)
	if err != nil {
		return "", false
	}

	candidate := filepath.Join(agentRoot, cleaned)
	resolvedCandidate, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", false
	}

	rel, err := filepath.Rel(resolvedRoot, resolvedCandidate)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	rel = filepath.ToSlash(rel)

	if rel == docsReadmeName {
		return resolvedCandidate, true
	}
	for _, sub := range docsSubtrees {
		subSlash := filepath.ToSlash(sub.dir)
		if rel == subSlash || strings.HasPrefix(rel, subSlash+"/") {
			return resolvedCandidate, true
		}
	}
	return "", false
}

// docsTitleReadBytes bounds how much of a file docsFirstH1 reads: a title
// lives near the top of a doc, and the tree route must not read whole files
// (GH-6972: at most the first 4096 bytes).
const docsTitleReadBytes = 4096

// docsTitleMaxRunes caps a title's length in runes (GH-6972).
const docsTitleMaxRunes = 200

// docsFirstH1 returns the title of the doc at relPath (relative to
// agentRoot): the text of its first level-1 ATX heading ("# Title") within
// the first docsTitleReadBytes, skipping a leading "---" front matter block
// and fenced code blocks. Falls back to the base name without ".md" when the
// path fails resolveDocsFilePath (e.g. a symlink escaping .agent/), the file
// cannot be read, the front matter does not end inside the read bytes, or no
// heading is found.
func docsFirstH1(agentRoot, relPath string) string {
	base := filepath.Base(filepath.FromSlash(relPath))
	fallback := strings.TrimSuffix(base, ".md")
	if fallback == "" {
		fallback = base // a file named exactly ".md": the title is never empty
	}

	resolved, ok := resolveDocsFilePath(agentRoot, filepath.FromSlash(relPath))
	if !ok {
		return fallback
	}
	f, err := os.Open(resolved)
	if err != nil {
		return fallback
	}
	defer func() { _ = f.Close() }()

	buf := make([]byte, docsTitleReadBytes)
	n, err := io.ReadFull(f, buf)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return fallback
	}
	buf = buf[:n]
	if n == docsTitleReadBytes {
		// The byte limit may have cut the last rune in the middle: drop it.
		for i := 0; i < utf8.UTFMax-1 && len(buf) > 0; i++ {
			r, size := utf8.DecodeLastRune(buf)
			if r != utf8.RuneError || size != 1 {
				break
			}
			buf = buf[:len(buf)-1]
		}
	}

	lines := strings.Split(string(buf), "\n")
	start := 0
	if len(lines) > 0 && strings.TrimSuffix(lines[0], "\r") == "---" {
		end := -1
		for i := 1; i < len(lines); i++ {
			if strings.TrimSuffix(lines[i], "\r") == "---" {
				end = i
				break
			}
		}
		if end < 0 {
			return fallback
		}
		start = end + 1
	}

	inFence := false
	for _, line := range lines[start:] {
		line = strings.TrimSuffix(line, "\r")
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence || !strings.HasPrefix(line, "# ") {
			continue
		}
		title := strings.TrimSpace(line[2:])
		// A closing hash sequence counts only when it is the whole text or
		// follows a space ("# C#" keeps its hash, "# Title ##" loses them).
		if trimmed := strings.TrimRight(title, "#"); trimmed != title &&
			(trimmed == "" || strings.HasSuffix(trimmed, " ") || strings.HasSuffix(trimmed, "\t")) {
			title = strings.TrimSpace(trimmed)
		}
		title = strings.ToValidUTF8(title, "")
		if title == "" {
			continue
		}
		if utf8.RuneCountInString(title) > docsTitleMaxRunes {
			title = string([]rune(title)[:docsTitleMaxRunes])
		}
		return title
	}
	return fallback
}

// docsSearch* bound GET /api/v1/docs/search (GH-6973): the query length in
// runes, the default and maximum result count, and the snippet length.
const (
	docsSearchMinQueryRunes = 2
	docsSearchMaxQueryRunes = 200
	docsSearchDefaultLimit  = 20
	docsSearchMaxLimit      = 50
	docsSearchSnippetRunes  = 200
)

// docsSearchEntry is one matched document in the search answer. Type and
// Kind carry the same values as the tree entry of the same path.
type docsSearchEntry struct {
	Path    string  `json:"path"`
	Type    string  `json:"type"`
	Kind    *string `json:"kind"`
	Title   string  `json:"title"`
	Snippet string  `json:"snippet"`
}

type docsSearchResponse struct {
	Query     string            `json:"query"`
	Entries   []docsSearchEntry `json:"entries"`
	Truncated bool              `json:"truncated"`
}

// handleDocsSearch serves GET /api/v1/docs/search?project=<name|path>&q=<text>&limit=<n>
// (GH-6973). A plain, case-insensitive text search over the documents the
// tree lists, in the tree's path order: one entry per document with a match,
// carrying its first matched line. No index and no cache — each request
// reads the files through the same guard and size cap as docs/file.
func (s *Server) handleDocsSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		docsError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	agentRoot, status, msg, ok := s.resolveDocsAgentRoot(r)
	if !ok {
		docsError(w, status, msg)
		return
	}

	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if n := utf8.RuneCountInString(query); n < docsSearchMinQueryRunes || n > docsSearchMaxQueryRunes {
		docsError(w, http.StatusBadRequest, "query must have 2 to 200 characters")
		return
	}

	limit := docsSearchDefaultLimit
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			docsError(w, http.StatusBadRequest, "malformed limit")
			return
		}
		limit = min(n, docsSearchMaxLimit)
	}

	entries, _, err := walkDocsTree(agentRoot)
	if err != nil {
		docsError(w, http.StatusInternalServerError, "failed to walk docs tree")
		return
	}

	ctx := r.Context()
	needle := strings.ToLower(query)
	resp := docsSearchResponse{Query: query, Entries: make([]docsSearchEntry, 0)}
	for _, e := range entries {
		if ctx.Err() != nil {
			return // the caller is gone: nobody reads an answer
		}
		line, found := docsSearchFile(agentRoot, e.Path, needle)
		if !found {
			continue
		}
		if len(resp.Entries) == limit {
			// Decision: read on to the next match so truncated means "one more
			// document matches", not merely "the limit was reached".
			resp.Truncated = true
			break
		}
		resp.Entries = append(resp.Entries, docsSearchEntry{
			Path:    e.Path,
			Type:    e.Type,
			Kind:    e.Kind,
			Title:   docsFirstH1(agentRoot, e.Path),
			Snippet: docsSearchSnippet(line),
		})
	}

	writeJSON(w, resp)
}

// docsSearchFile returns the first line of the doc at relPath that holds
// needle (already lower-cased) as plain text, ignoring case. A path the
// guard refuses, a file over docsMaxFileBytes and an unreadable file report
// no match.
func docsSearchFile(agentRoot, relPath, needle string) (string, bool) {
	resolved, ok := resolveDocsFilePath(agentRoot, filepath.FromSlash(relPath))
	if !ok {
		return "", false
	}
	info, err := os.Stat(resolved)
	if err != nil || info.IsDir() || info.Size() > docsMaxFileBytes {
		return "", false
	}
	content, err := os.ReadFile(resolved)
	if err != nil {
		return "", false
	}
	for _, line := range strings.Split(string(content), "\n") {
		if strings.Contains(strings.ToLower(line), needle) {
			return line, true
		}
	}
	return "", false
}

// docsSearchSnippet trims the space at both ends of a matched line and cuts
// it to docsSearchSnippetRunes runes.
func docsSearchSnippet(line string) string {
	snippet := strings.ToValidUTF8(strings.TrimSpace(line), "")
	if utf8.RuneCountInString(snippet) > docsSearchSnippetRunes {
		snippet = string([]rune(snippet)[:docsSearchSnippetRunes])
	}
	return snippet
}

// walkDocsTree walks the four Navigator subtrees plus the top-level README
// under agentRoot, returning a path-sorted entry list and the
// knowledge/memories per-kind counts. A missing subtree (e.g. a project
// with no .agent/sops yet) is skipped, not an error.
func walkDocsTree(agentRoot string) ([]docsTreeEntry, docsCounts, error) {
	entries := make([]docsTreeEntry, 0, 64)
	var counts docsCounts

	for _, sub := range docsSubtrees {
		subRoot := filepath.Join(agentRoot, sub.dir)
		walkErr := filepath.WalkDir(subRoot, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if os.IsNotExist(err) {
					return nil
				}
				return err
			}
			if d.IsDir() {
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".md") {
				return nil
			}

			relPath, relErr := filepath.Rel(agentRoot, path)
			if relErr != nil {
				return relErr
			}
			info, infoErr := d.Info()
			if infoErr != nil {
				return infoErr
			}

			var kind *string
			if sub.docsType == "knowledge" {
				relToMemories, memErr := filepath.Rel(subRoot, path)
				if memErr == nil {
					parts := strings.Split(filepath.ToSlash(relToMemories), "/")
					if len(parts) > 0 {
						if k, known := docsMemoryKinds[parts[0]]; known {
							kv := k
							kind = &kv
							switch parts[0] {
							case "patterns":
								counts.Patterns++
							case "pitfalls":
								counts.Pitfalls++
							case "learnings":
								counts.Learnings++
							case "decisions":
								counts.Decisions++
							}
						}
					}
				}
			}

			entries = append(entries, docsTreeEntry{
				Path:       filepath.ToSlash(relPath),
				Type:       sub.docsType,
				Kind:       kind,
				SizeBytes:  info.Size(),
				ModifiedAt: info.ModTime().UTC(),
			})
			return nil
		})
		if walkErr != nil {
			return nil, docsCounts{}, walkErr
		}
	}

	readmePath := filepath.Join(agentRoot, docsReadmeName)
	if info, err := os.Stat(readmePath); err == nil && !info.IsDir() {
		entries = append(entries, docsTreeEntry{
			Path:       docsReadmeName,
			Type:       "readme",
			Kind:       nil,
			SizeBytes:  info.Size(),
			ModifiedAt: info.ModTime().UTC(),
		})
	}

	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })

	return entries, counts, nil
}

// docsSummaryWindow is the "this week" window for GET /api/v1/docs/summary.
const docsSummaryWindow = 7 * 24 * time.Hour

// docsSummaryGitTimeout bounds the single `git log` the summary shells out to.
const docsSummaryGitTimeout = 10 * time.Second

// docsSummaryDocs is the docs{} object of the summary response. Created and
// updated are nil (JSON null) when git history is unavailable for the
// project; ReadByPilotThisWeek is always nil until a read-counter source
// exists (GH-5857).
type docsSummaryDocs struct {
	CreatedThisWeek     *int `json:"createdThisWeek"`
	UpdatedThisWeek     *int `json:"updatedThisWeek"`
	ReadByPilotThisWeek *int `json:"readByPilotThisWeek"`
}

type docsSummaryMemory struct {
	Total               int  `json:"total"`
	CreatedThisWeek     *int `json:"createdThisWeek"`
	UpdatedThisWeek     *int `json:"updatedThisWeek"`
	ReadByPilotThisWeek *int `json:"readByPilotThisWeek"`
}

// docsSummaryGraph is the graph{} object. UpdatedAt is nil when graph.json
// carries no timestamp. Health is deliberately absent: it is a UI word.
type docsSummaryGraph struct {
	Nodes     int        `json:"nodes"`
	Edges     int        `json:"edges"`
	UpdatedAt *time.Time `json:"updatedAt"`
}

// docsSummaryResponse is the GET /api/v1/docs/summary body. Graph is nil
// (JSON null) when the project has no readable graph.json.
type docsSummaryResponse struct {
	Docs   docsSummaryDocs   `json:"docs"`
	Memory docsSummaryMemory `json:"memory"`
	Graph  *docsSummaryGraph `json:"graph"`
}

// handleDocsSummary serves GET /api/v1/docs/summary?project=<name|path>
// (GH-5857): created/updated-this-week counts for docs and memories, memory
// total, and graph.json node/edge counts plus its updatedAt. Same auth and
// project scoping as the tree route.
func (s *Server) handleDocsSummary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		docsError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	agentRoot, status, msg, ok := s.resolveDocsAgentRoot(r)
	if !ok {
		docsError(w, status, msg)
		return
	}

	resp, err := buildDocsSummary(r.Context(), agentRoot, time.Now())
	if err != nil {
		docsError(w, http.StatusInternalServerError, "failed to build docs summary")
		return
	}
	writeJSON(w, resp)
}

// buildDocsSummary assembles the summary for agentRoot as of now.
func buildDocsSummary(ctx context.Context, agentRoot string, now time.Time) (docsSummaryResponse, error) {
	entries, _, err := walkDocsTree(agentRoot)
	if err != nil {
		return docsSummaryResponse{}, err
	}

	var resp docsSummaryResponse
	for _, e := range entries {
		if e.Type == "knowledge" {
			resp.Memory.Total++
		}
	}

	// Decision: dates come from git history, never file mtime — a fresh clone
	// stamps every file with the checkout time and would report the whole
	// tree as updated this week. Files git does not know (untracked, or the
	// project is not a git repo) are simply not counted.
	history, gitErr := docsGitHistory(ctx, agentRoot)
	if gitErr != nil {
		slog.Warn("docs summary: git history unavailable", "agentRoot", agentRoot, "error", gitErr)
	} else {
		cutoff := now.Add(-docsSummaryWindow)
		var docsCreated, docsUpdated, memCreated, memUpdated int
		for _, e := range entries {
			h, tracked := history[e.Path]
			if !tracked {
				continue
			}
			created := h.created.After(cutoff) && !h.created.IsZero()
			updated := h.updated.After(cutoff)
			if e.Type == "knowledge" {
				if created {
					memCreated++
				}
				if updated {
					memUpdated++
				}
				continue
			}
			if created {
				docsCreated++
			}
			if updated {
				docsUpdated++
			}
		}
		resp.Docs.CreatedThisWeek, resp.Docs.UpdatedThisWeek = &docsCreated, &docsUpdated
		resp.Memory.CreatedThisWeek, resp.Memory.UpdatedThisWeek = &memCreated, &memUpdated
	}

	resp.Graph = readDocsGraphSummary(agentRoot)
	return resp, nil
}

// docsFileHistory is the git-derived timeline of one file: the latest commit
// touching it (updated) and the earliest commit that added it (created, zero
// if the add is not in history, e.g. a shallow clone).
type docsFileHistory struct {
	created time.Time
	updated time.Time
}

// docsGitHistory runs one `git log` over the doc subtrees and returns, per
// path relative to agentRoot (slash-separated), the created/updated times.
func docsGitHistory(ctx context.Context, agentRoot string) (map[string]docsFileHistory, error) {
	ctx, cancel := context.WithTimeout(ctx, docsSummaryGitTimeout)
	defer cancel()

	args := []string{"-C", agentRoot, "-c", "core.quotepath=off", "log",
		"--relative", "--no-renames", "--name-status", "--format=%x01%ct", "--"}
	for _, sub := range docsSubtrees {
		args = append(args, filepath.ToSlash(sub.dir))
	}
	args = append(args, docsReadmeName)

	cmd := exec.CommandContext(ctx, "git", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, &docsGitError{err: err, stderr: strings.TrimSpace(stderr.String())}
	}
	return parseDocsGitLog(string(out)), nil
}

type docsGitError struct {
	err    error
	stderr string
}

func (e *docsGitError) Error() string { return e.err.Error() + ": " + e.stderr }

// parseDocsGitLog parses `git log --name-status --format=%x01%ct` output.
// Order-independent: updated is the max commit time, created the min time of
// an "A" status line (the --diff-filter=A semantics).
func parseDocsGitLog(out string) map[string]docsFileHistory {
	history := make(map[string]docsFileHistory)
	var commitTime time.Time
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "\x01") {
			sec, err := strconv.ParseInt(strings.TrimPrefix(line, "\x01"), 10, 64)
			if err != nil {
				commitTime = time.Time{}
				continue
			}
			commitTime = time.Unix(sec, 0).UTC()
			continue
		}
		if commitTime.IsZero() {
			continue
		}
		status, path, found := strings.Cut(line, "\t")
		if !found {
			continue
		}
		h := history[path]
		if commitTime.After(h.updated) {
			h.updated = commitTime
		}
		if status == "A" && (h.created.IsZero() || commitTime.Before(h.created)) {
			h.created = commitTime
		}
		history[path] = h
	}
	return history
}

// readDocsGraphSummary reads .agent/knowledge/graph.json and returns node and
// edge counts plus its timestamp, or nil when the file is absent or
// unparseable. Nodes are counted across the category maps in "nodes"
// (concepts/tasks/memories); updatedAt prefers "last_updated" over "updated".
// Counts are computed, not read from the "stats" block, which can go stale.
func readDocsGraphSummary(agentRoot string) *docsSummaryGraph {
	data, err := os.ReadFile(filepath.Join(agentRoot, "knowledge", "graph.json"))
	if err != nil {
		return nil
	}
	var g struct {
		Nodes       map[string]json.RawMessage `json:"nodes"`
		Edges       []json.RawMessage          `json:"edges"`
		LastUpdated string                     `json:"last_updated"`
		Updated     string                     `json:"updated"`
	}
	if err := json.Unmarshal(data, &g); err != nil {
		slog.Warn("docs summary: unparseable graph.json", "error", err)
		return nil
	}

	nodes := 0
	for _, raw := range g.Nodes {
		var category map[string]json.RawMessage
		if err := json.Unmarshal(raw, &category); err == nil {
			nodes += len(category)
		}
	}

	out := &docsSummaryGraph{Nodes: nodes, Edges: len(g.Edges)}
	for _, ts := range []string{g.LastUpdated, g.Updated} {
		if ts == "" {
			continue
		}
		if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
			t = t.UTC()
			out.UpdatedAt = &t
			break
		}
	}
	return out
}
