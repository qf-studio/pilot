package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/qf-studio/pilot/internal/comms"
)

// --- fixture helpers ---------------------------------------------------

func docsWriteFile(t *testing.T, path string, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// buildDocsFixture lays out a representative .agent/ tree under a fresh
// t.TempDir(): one file per subtree, a non-.md file (must be excluded), a
// graph.json (must never be listed/served — it's an index, not a doc), one
// file per knowledge/memories kind, and one file directly under .agent/
// that is outside every allowlisted subtree (used by the outside-subtree
// traversal case). Returns the project root (the directory containing
// .agent/, not .agent/ itself).
func buildDocsFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	agent := filepath.Join(root, ".agent")

	docsWriteFile(t, filepath.Join(agent, "DEVELOPMENT-README.md"), "# readme")
	docsWriteFile(t, filepath.Join(agent, "system", "saas-roadmap.md"), "# roadmap")
	docsWriteFile(t, filepath.Join(agent, "system", "notes.txt"), "not markdown")
	docsWriteFile(t, filepath.Join(agent, "sops", "onboarding", "new-project.md"), "# sop")
	docsWriteFile(t, filepath.Join(agent, "tasks", "TASK-1-foo.md"), "# task")
	docsWriteFile(t, filepath.Join(agent, "knowledge", "graph.json"), `{"nodes":{}}`)
	docsWriteFile(t, filepath.Join(agent, "knowledge", "memories", "patterns", "p1.md"), "# pattern 1")
	docsWriteFile(t, filepath.Join(agent, "knowledge", "memories", "patterns", "p2.md"), "# pattern 2")
	docsWriteFile(t, filepath.Join(agent, "knowledge", "memories", "pitfalls", "bug1.md"), "# pitfall")
	docsWriteFile(t, filepath.Join(agent, "knowledge", "memories", "learnings", "l1.md"), "# learning")
	docsWriteFile(t, filepath.Join(agent, "knowledge", "memories", "decisions", "d1.md"), "# decision")
	docsWriteFile(t, filepath.Join(agent, "random.md"), "# outside every subtree")

	return root
}

func newTestServerWithDocsProject(projectPath string) *Server {
	s := NewServer(&Config{Host: "127.0.0.1", Port: 9090})
	s.docsProjectPath = projectPath
	return s
}

// --- handleDocsTree ------------------------------------------------------

func TestHandleDocsTree_Success_ClassificationAndCounts(t *testing.T) {
	root := buildDocsFixture(t)
	s := newTestServerWithDocsProject(root)

	req := httpTestRequest(t, http.MethodGet, "/api/v1/docs/tree", nil)
	w := newTestResponseRecorder()
	s.handleDocsTree(w, req)

	if w.status != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", w.status, w.body.String())
	}

	var got docsTreeResponse
	if err := json.Unmarshal(w.body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v (body=%s)", err, w.body.String())
	}

	if got.Root != ".agent" {
		t.Errorf("Root = %q, want .agent", got.Root)
	}

	// 9 .md files total: README, system/1, sops/1, tasks/1, patterns/2,
	// pitfalls/1, learnings/1, decisions/1. notes.txt, graph.json, and
	// random.md (outside every subtree) must all be absent.
	if len(got.Entries) != 9 {
		t.Fatalf("len(Entries) = %d, want 9: %+v", len(got.Entries), got.Entries)
	}

	byPath := make(map[string]docsTreeEntry, len(got.Entries))
	for _, e := range got.Entries {
		byPath[e.Path] = e
	}

	for _, unwanted := range []string{"system/notes.txt", "knowledge/graph.json", "random.md"} {
		if _, ok := byPath[unwanted]; ok {
			t.Errorf("entry %q must not be listed", unwanted)
		}
	}

	cases := []struct {
		path     string
		wantType string
		wantKind string // "" means nil
	}{
		{"DEVELOPMENT-README.md", "readme", ""},
		{"system/saas-roadmap.md", "system", ""},
		{"sops/onboarding/new-project.md", "sop", ""},
		{"tasks/TASK-1-foo.md", "task", ""},
		{"knowledge/memories/patterns/p1.md", "knowledge", "pattern"},
		{"knowledge/memories/pitfalls/bug1.md", "knowledge", "pitfall"},
		{"knowledge/memories/learnings/l1.md", "knowledge", "learning"},
		{"knowledge/memories/decisions/d1.md", "knowledge", "decision"},
	}
	for _, c := range cases {
		entry, ok := byPath[c.path]
		if !ok {
			t.Errorf("missing entry %q", c.path)
			continue
		}
		if entry.Type != c.wantType {
			t.Errorf("entry %q Type = %q, want %q", c.path, entry.Type, c.wantType)
		}
		gotKind := ""
		if entry.Kind != nil {
			gotKind = *entry.Kind
		}
		if gotKind != c.wantKind {
			t.Errorf("entry %q Kind = %q, want %q", c.path, gotKind, c.wantKind)
		}
		if entry.SizeBytes <= 0 {
			t.Errorf("entry %q SizeBytes = %d, want > 0", c.path, entry.SizeBytes)
		}
	}

	if got.Counts != (docsCounts{Patterns: 2, Pitfalls: 1, Learnings: 1, Decisions: 1}) {
		t.Errorf("Counts = %+v, want {2 1 1 1}", got.Counts)
	}
}

func TestHandleDocsTree_Limit_TruncatesEntriesNotCounts(t *testing.T) {
	root := buildDocsFixture(t)
	s := newTestServerWithDocsProject(root)

	req := httpTestRequest(t, http.MethodGet, "/api/v1/docs/tree?limit=2", nil)
	w := newTestResponseRecorder()
	s.handleDocsTree(w, req)

	if w.status != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", w.status, w.body.String())
	}
	var got docsTreeResponse
	if err := json.Unmarshal(w.body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got.Entries) != 2 {
		t.Errorf("len(Entries) = %d, want 2", len(got.Entries))
	}
	if got.Counts != (docsCounts{Patterns: 2, Pitfalls: 1, Learnings: 1, Decisions: 1}) {
		t.Errorf("Counts = %+v, want full corpus counts regardless of limit", got.Counts)
	}
}

func TestHandleDocsTree_MalformedLimit_400(t *testing.T) {
	root := buildDocsFixture(t)
	s := newTestServerWithDocsProject(root)

	for _, limit := range []string{"abc", "-1", "1.5"} {
		req := httpTestRequest(t, http.MethodGet, "/api/v1/docs/tree?limit="+limit, nil)
		w := newTestResponseRecorder()
		s.handleDocsTree(w, req)
		if w.status != http.StatusBadRequest {
			t.Errorf("limit=%q: status = %d, want 400", limit, w.status)
		}
	}
}

func TestHandleDocsTree_ProjectScoping(t *testing.T) {
	root := buildDocsFixture(t)
	s := newTestServerWithDocsProject(root)

	t.Run("matching project query", func(t *testing.T) {
		req := httpTestRequest(t, http.MethodGet, "/api/v1/docs/tree?project="+root, nil)
		w := newTestResponseRecorder()
		s.handleDocsTree(w, req)
		if w.status != http.StatusOK {
			t.Errorf("status = %d, want 200 (body=%s)", w.status, w.body.String())
		}
	})

	t.Run("mismatched project query is unknown", func(t *testing.T) {
		req := httpTestRequest(t, http.MethodGet, "/api/v1/docs/tree?project=/nonexistent/other-project", nil)
		w := newTestResponseRecorder()
		s.handleDocsTree(w, req)
		if w.status != http.StatusNotFound {
			t.Errorf("status = %d, want 404", w.status)
		}
		var body docsErrorBody
		if err := json.Unmarshal(w.body.Bytes(), &body); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if body.Error != docsNotFoundMsg {
			t.Errorf("Error = %q, want %q", body.Error, docsNotFoundMsg)
		}
	})

	t.Run("unconfigured server has no known project", func(t *testing.T) {
		unconfigured := NewServer(&Config{Host: "127.0.0.1", Port: 9091})
		req := httpTestRequest(t, http.MethodGet, "/api/v1/docs/tree", nil)
		w := newTestResponseRecorder()
		unconfigured.handleDocsTree(w, req)
		if w.status != http.StatusNotFound {
			t.Errorf("status = %d, want 404", w.status)
		}
	})
}

func TestHandleDocsTree_MissingAgentDir_404DistinguishableBody(t *testing.T) {
	root := t.TempDir() // no .agent/ under it
	s := newTestServerWithDocsProject(root)

	req := httpTestRequest(t, http.MethodGet, "/api/v1/docs/tree", nil)
	w := newTestResponseRecorder()
	s.handleDocsTree(w, req)

	if w.status != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (body=%s)", w.status, w.body.String())
	}
	var body docsErrorBody
	if err := json.Unmarshal(w.body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.Error != "no .agent directory" {
		t.Errorf("Error = %q, want %q", body.Error, "no .agent directory")
	}
}

func TestHandleDocsTree_MethodNotAllowed(t *testing.T) {
	root := buildDocsFixture(t)
	s := newTestServerWithDocsProject(root)

	req := httpTestRequest(t, http.MethodPost, "/api/v1/docs/tree", nil)
	w := newTestResponseRecorder()
	s.handleDocsTree(w, req)

	if w.status != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", w.status)
	}
}

func TestHandleDocsTree_Title(t *testing.T) {
	root := buildDocsFixture(t)
	agent := filepath.Join(root, ".agent")
	docsWriteFile(t, filepath.Join(agent, "system", "untitled.md"), "no heading here\n")

	// A symlink inside system/ to a Markdown file outside .agent/: listed by
	// the walk, but its title must never come from the outside file.
	const outsideHeading = "Outside Secret Heading"
	outsideFile := filepath.Join(t.TempDir(), "outside.md")
	docsWriteFile(t, outsideFile, "# "+outsideHeading+"\n")
	symlinkOK := os.Symlink(outsideFile, filepath.Join(agent, "system", "escape.md")) == nil

	s := newTestServerWithDocsProject(root)

	tests := []struct {
		name      string
		query     string
		wantLen   int // -1: no length check
		wantTitle map[string]string
		needLink  bool
	}{
		{
			name:    "every entry has a title",
			query:   "",
			wantLen: -1,
			wantTitle: map[string]string{
				"DEVELOPMENT-README.md":             "readme",
				"system/saas-roadmap.md":            "roadmap",
				"system/untitled.md":                "untitled",
				"knowledge/memories/patterns/p1.md": "pattern 1",
			},
		},
		{
			name:      "limit 1 returns one titled entry",
			query:     "?limit=1",
			wantLen:   1,
			wantTitle: map[string]string{"DEVELOPMENT-README.md": "readme"},
		},
		{
			name:      "symlink escape gets its file name",
			query:     "",
			wantLen:   -1,
			wantTitle: map[string]string{"system/escape.md": "escape"},
			needLink:  true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.needLink && !symlinkOK {
				t.Skip("symlinks not supported on this system")
			}
			req := httpTestRequest(t, http.MethodGet, "/api/v1/docs/tree"+tc.query, nil)
			w := newTestResponseRecorder()
			s.handleDocsTree(w, req)
			if w.status != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body=%s)", w.status, w.body.String())
			}
			if strings.Contains(w.body.String(), outsideHeading) {
				t.Errorf("answer leaks the outside file text: %s", w.body.String())
			}

			var raw struct {
				Entries []map[string]any `json:"entries"`
			}
			if err := json.Unmarshal(w.body.Bytes(), &raw); err != nil {
				t.Fatalf("unmarshal: %v (body=%s)", err, w.body.String())
			}
			if tc.wantLen >= 0 && len(raw.Entries) != tc.wantLen {
				t.Fatalf("len(Entries) = %d, want %d", len(raw.Entries), tc.wantLen)
			}
			byPath := make(map[string]string, len(raw.Entries))
			for _, e := range raw.Entries {
				title, ok := e["title"].(string)
				if !ok || title == "" {
					t.Errorf("entry %v: title missing or empty", e["path"])
				}
				path, _ := e["path"].(string)
				byPath[path] = title
			}
			for path, want := range tc.wantTitle {
				got, ok := byPath[path]
				if !ok {
					t.Errorf("missing entry %q", path)
					continue
				}
				if got != want {
					t.Errorf("entry %q title = %q, want %q", path, got, want)
				}
			}
		})
	}
}

func TestDocsFirstH1(t *testing.T) {
	longHeading := strings.Repeat("é", 300)
	// Filler that ends exactly at byte 4091: the heading mark takes bytes
	// 4091-4092, so the 4096-byte read keeps one "é" (2 bytes) and cuts the
	// second in the middle.
	cutFiller := strings.Repeat("x", 4090) + "\n"

	tests := []struct {
		name    string
		content string
		want    string
	}{
		{"heading on first line", "# Hello World\n\nbody\n", "Hello World"},
		{"heading after front matter", "---\ntitle: ignored\n---\n# After Front Matter\n", "After Front Matter"},
		{"no heading", "just text\nmore text\n", "doc"},
		{"only level-2 heading", "## Second Level\n", "doc"},
		{"heading in fenced code block", "```\n# not a title\n```\n~~~\n# nor this\n~~~\n# Real Title\n", "Real Title"},
		{"empty file", "", "doc"},
		{"front matter with no end", "---\ntitle: x\n# Heading\n", "doc"},
		{"closing hashes removed", "#   Spaced Title ##  \n", "Spaced Title"},
		{"inner hash kept", "# C#\n", "C#"},
		{"heading of 300 runes", "# " + longHeading + "\n", strings.Repeat("é", 200)},
		{"heading after byte 4096", strings.Repeat("filler line\n", 400) + "# Too Late\n", "doc"},
		{"rune cut by byte limit", cutFiller + "# " + strings.Repeat("é", 10) + "\n", "é"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			agent := filepath.Join(root, ".agent")
			docsWriteFile(t, filepath.Join(agent, "system", "doc.md"), tc.content)

			got := docsFirstH1(agent, "system/doc.md")
			if got != tc.want {
				t.Errorf("docsFirstH1 = %q, want %q", got, tc.want)
			}
			if !utf8.ValidString(got) {
				t.Errorf("docsFirstH1 = %q is not valid UTF-8", got)
			}
			if n := utf8.RuneCountInString(got); n > docsTitleMaxRunes {
				t.Errorf("title has %d runes, want <= %d", n, docsTitleMaxRunes)
			}
		})
	}
}

func TestDocsFirstH1_GuardRefusesPath(t *testing.T) {
	root := buildDocsFixture(t)
	agent := filepath.Join(root, ".agent")

	tests := []struct {
		name    string
		relPath string
		want    string
	}{
		{"outside every subtree", "random.md", "random"},
		{"missing file", "system/missing.md", "missing"},
		{"dotdot traversal", "../outside.md", "outside"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := docsFirstH1(agent, tc.relPath); got != tc.want {
				t.Errorf("docsFirstH1(%q) = %q, want %q", tc.relPath, got, tc.want)
			}
		})
	}
}

// --- handleDocsFile --------------------------------------------------------

func TestHandleDocsFile_ValidationLadder(t *testing.T) {
	root := buildDocsFixture(t)
	agent := filepath.Join(root, ".agent")

	// Symlink-escape fixture: a secret file outside .agent/, linked from
	// inside an allowlisted subtree.
	secretDir := t.TempDir()
	secretFile := filepath.Join(secretDir, "secret.md")
	docsWriteFile(t, secretFile, "# secret")
	escapeLink := filepath.Join(agent, "system", "escape.md")
	if err := os.Symlink(secretFile, escapeLink); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	// Oversized fixture: > 512KB under an allowlisted subtree.
	big := strings.Repeat("a", docsMaxFileBytes+1)
	docsWriteFile(t, filepath.Join(agent, "system", "big.md"), big)

	s := newTestServerWithDocsProject(root)

	tests := []struct {
		name       string
		method     string
		path       string
		wantStatus int
	}{
		{"missing path", http.MethodGet, "", http.StatusBadRequest},
		{"non-md extension", http.MethodGet, "system/notes.txt", http.StatusBadRequest},
		{"graph.json rejected by extension check", http.MethodGet, "knowledge/graph.json", http.StatusBadRequest},
		{"dotdot traversal", http.MethodGet, "../../../etc/passwd.md", http.StatusNotFound},
		{"absolute path", http.MethodGet, "/etc/passwd.md", http.StatusNotFound},
		{"symlink escape", http.MethodGet, "system/escape.md", http.StatusNotFound},
		{"outside every subtree", http.MethodGet, "random.md", http.StatusNotFound},
		{"nonexistent file inside allowlisted subtree", http.MethodGet, "system/does-not-exist.md", http.StatusNotFound},
		{"oversized file", http.MethodGet, "system/big.md", http.StatusRequestEntityTooLarge},
		{"happy path subtree file", http.MethodGet, "system/saas-roadmap.md", http.StatusOK},
		{"happy path readme", http.MethodGet, "DEVELOPMENT-README.md", http.StatusOK},
		{"method not allowed", http.MethodPost, "system/saas-roadmap.md", http.StatusMethodNotAllowed},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			target := "/api/v1/docs/file"
			if tc.path != "" {
				target += "?path=" + tc.path
			}
			req := httpTestRequest(t, tc.method, target, nil)
			w := newTestResponseRecorder()
			s.handleDocsFile(w, req)
			if w.status != tc.wantStatus {
				t.Errorf("status = %d, want %d (body=%s)", w.status, tc.wantStatus, w.body.String())
			}
		})
	}
}

func TestHandleDocsFile_HappyPath_ContentAndMetadata(t *testing.T) {
	root := buildDocsFixture(t)
	s := newTestServerWithDocsProject(root)

	req := httpTestRequest(t, http.MethodGet, "/api/v1/docs/file?path=system/saas-roadmap.md", nil)
	w := newTestResponseRecorder()
	s.handleDocsFile(w, req)

	if w.status != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", w.status, w.body.String())
	}
	var got docsFileResponse
	if err := json.Unmarshal(w.body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Path != "system/saas-roadmap.md" {
		t.Errorf("Path = %q, want system/saas-roadmap.md", got.Path)
	}
	if got.Content != "# roadmap" {
		t.Errorf("Content = %q, want %q", got.Content, "# roadmap")
	}
	if got.SizeBytes != int64(len("# roadmap")) {
		t.Errorf("SizeBytes = %d, want %d", got.SizeBytes, len("# roadmap"))
	}
	if got.ModifiedAt.IsZero() {
		t.Error("ModifiedAt is zero, want a real mtime")
	}
}

func TestHandleDocsFile_TraversalAndOutsideAllowlist_SameBodyAsNotFound(t *testing.T) {
	root := buildDocsFixture(t)
	s := newTestServerWithDocsProject(root)

	reqTraversal := httpTestRequest(t, http.MethodGet, "/api/v1/docs/file?path=../../../etc/passwd.md", nil)
	wTraversal := newTestResponseRecorder()
	s.handleDocsFile(wTraversal, reqTraversal)

	reqMissing := httpTestRequest(t, http.MethodGet, "/api/v1/docs/file?path=system/does-not-exist.md", nil)
	wMissing := newTestResponseRecorder()
	s.handleDocsFile(wMissing, reqMissing)

	var bodyTraversal, bodyMissing docsErrorBody
	if err := json.Unmarshal(wTraversal.body.Bytes(), &bodyTraversal); err != nil {
		t.Fatalf("unmarshal traversal body: %v", err)
	}
	if err := json.Unmarshal(wMissing.body.Bytes(), &bodyMissing); err != nil {
		t.Fatalf("unmarshal missing body: %v", err)
	}
	if bodyTraversal.Error != bodyMissing.Error {
		t.Errorf("traversal body %q != file-not-found body %q, want identical (no existence leak)", bodyTraversal.Error, bodyMissing.Error)
	}
}

func TestHandleDocsFile_MissingAgentDir_404DistinguishableBody(t *testing.T) {
	root := t.TempDir()
	s := newTestServerWithDocsProject(root)

	req := httpTestRequest(t, http.MethodGet, "/api/v1/docs/file?path=system/saas-roadmap.md", nil)
	w := newTestResponseRecorder()
	s.handleDocsFile(w, req)

	if w.status != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", w.status)
	}
	var body docsErrorBody
	if err := json.Unmarshal(w.body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.Error != "no .agent directory" {
		t.Errorf("Error = %q, want %q", body.Error, "no .agent directory")
	}
}

// --- handleDocsSearch ------------------------------------------------------

// docsSearchCase is one GET /api/v1/docs/search request against a fresh
// .agent/ tree built from files (paths relative to .agent/).
type docsSearchCase struct {
	name          string
	files         map[string]string
	noAgent       bool   // project root without .agent/
	outsideLink   string // when set, system/<outsideLink> links to a file outside .agent/
	method        string // "" means GET
	query         string
	wantStatus    int
	wantErr       string
	wantPaths     []string // checked when wantStatus is 200
	wantTruncated bool
	check         func(t *testing.T, got docsSearchResponse)
}

func runDocsSearchCases(t *testing.T, tests []docsSearchCase) {
	t.Helper()
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			agent := filepath.Join(root, ".agent")
			if !tc.noAgent {
				if err := os.MkdirAll(agent, 0o755); err != nil {
					t.Fatalf("mkdir: %v", err)
				}
			}
			for rel, content := range tc.files {
				docsWriteFile(t, filepath.Join(agent, filepath.FromSlash(rel)), content)
			}
			if tc.outsideLink != "" {
				outsideFile := filepath.Join(t.TempDir(), "outside.md")
				docsWriteFile(t, outsideFile, "# Outside\nthe zebra secret\n")
				link := filepath.Join(agent, "system", tc.outsideLink)
				if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
					t.Fatalf("mkdir: %v", err)
				}
				if err := os.Symlink(outsideFile, link); err != nil {
					t.Skipf("symlinks not supported on this system: %v", err)
				}
			}

			s := newTestServerWithDocsProject(root)
			method := tc.method
			if method == "" {
				method = http.MethodGet
			}
			req := httpTestRequest(t, method, "/api/v1/docs/search"+tc.query, nil)
			w := newTestResponseRecorder()
			s.handleDocsSearch(w, req)

			if w.status != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body=%s)", w.status, tc.wantStatus, w.body.String())
			}
			if tc.wantStatus != http.StatusOK {
				var body docsErrorBody
				if err := json.Unmarshal(w.body.Bytes(), &body); err != nil {
					t.Fatalf("unmarshal: %v (body=%s)", err, w.body.String())
				}
				if body.Error != tc.wantErr {
					t.Errorf("Error = %q, want %q", body.Error, tc.wantErr)
				}
				return
			}

			if strings.Contains(w.body.String(), `"entries":null`) {
				t.Errorf("entries is null, want a list: %s", w.body.String())
			}
			var got docsSearchResponse
			if err := json.Unmarshal(w.body.Bytes(), &got); err != nil {
				t.Fatalf("unmarshal: %v (body=%s)", err, w.body.String())
			}
			gotPaths := make([]string, 0, len(got.Entries))
			seen := make(map[string]bool, len(got.Entries))
			for _, e := range got.Entries {
				if seen[e.Path] {
					t.Errorf("path %q appears twice", e.Path)
				}
				seen[e.Path] = true
				gotPaths = append(gotPaths, e.Path)
			}
			if strings.Join(gotPaths, ",") != strings.Join(tc.wantPaths, ",") {
				t.Errorf("paths = %v, want %v", gotPaths, tc.wantPaths)
			}
			if got.Truncated != tc.wantTruncated {
				t.Errorf("Truncated = %v, want %v", got.Truncated, tc.wantTruncated)
			}
			if tc.check != nil {
				tc.check(t, got)
			}
		})
	}
}

func TestHandleDocsSearch_Matches(t *testing.T) {
	base := map[string]string{
		"DEVELOPMENT-README.md":                "# Readme\nnothing here\n",
		"system/arch.md":                       "# Architecture\nthe daemon\n",
		"knowledge/memories/pitfalls/zebra.md": "---\nkind: pitfall\n---\n# Zebra Pitfall\n\n   A zebra crossed the road.  \n",
		"knowledge/memories/patterns/plain.md": "# Plain\nno animals\n",
		"tasks/TASK-1-foo.md":                  "# Task one\n",
	}
	with := func(extra map[string]string) map[string]string {
		files := make(map[string]string, len(base)+len(extra))
		for k, v := range base {
			files[k] = v
		}
		for k, v := range extra {
			files[k] = v
		}
		return files
	}

	many := make(map[string]string, 55)
	for i := 0; i < 55; i++ {
		many[fmt.Sprintf("tasks/many-%02d.md", i)] = "# Many\nmarker text\n"
	}
	wantMany := make([]string, 0, 50)
	for i := 0; i < 50; i++ {
		wantMany = append(wantMany, fmt.Sprintf("tasks/many-%02d.md", i))
	}

	longLine := strings.Repeat("é", 250) + " needle " + strings.Repeat("x", 242)
	bigFile := "# Big\nhuge needle here\n" + strings.Repeat("x", docsMaxFileBytes)

	tests := []docsSearchCase{
		{
			name:       "match in one document",
			files:      base,
			query:      "?q=zebra",
			wantStatus: http.StatusOK,
			wantPaths:  []string{"knowledge/memories/pitfalls/zebra.md"},
			check: func(t *testing.T, got docsSearchResponse) {
				if got.Query != "zebra" {
					t.Errorf("Query = %q, want zebra", got.Query)
				}
				e := got.Entries[0]
				if e.Type != "knowledge" {
					t.Errorf("Type = %q, want knowledge", e.Type)
				}
				if e.Kind == nil || *e.Kind != "pitfall" {
					t.Errorf("Kind = %v, want pitfall", e.Kind)
				}
				if e.Title != "Zebra Pitfall" {
					t.Errorf("Title = %q, want %q", e.Title, "Zebra Pitfall")
				}
				// The heading also holds "Zebra": it is the first matched line.
				if e.Snippet != "# Zebra Pitfall" {
					t.Errorf("Snippet = %q, want %q", e.Snippet, "# Zebra Pitfall")
				}
			},
		},
		{
			name:       "match in a system doc has kind null",
			files:      base,
			query:      "?q=++the+daemon++",
			wantStatus: http.StatusOK,
			wantPaths:  []string{"system/arch.md"},
			check: func(t *testing.T, got docsSearchResponse) {
				if got.Query != "the daemon" {
					t.Errorf("Query = %q, want the trimmed q", got.Query)
				}
				e := got.Entries[0]
				if e.Type != "system" || e.Kind != nil || e.Title != "Architecture" || e.Snippet != "the daemon" {
					t.Errorf("entry = %+v, want system/nil/Architecture/the daemon", e)
				}
			},
		},
		{
			name:       "query in capital letters finds small letters",
			files:      base,
			query:      "?q=CROSSED+THE",
			wantStatus: http.StatusOK,
			wantPaths:  []string{"knowledge/memories/pitfalls/zebra.md"},
			check: func(t *testing.T, got docsSearchResponse) {
				if want := "A zebra crossed the road."; got.Entries[0].Snippet != want {
					t.Errorf("Snippet = %q, want %q", got.Entries[0].Snippet, want)
				}
			},
		},
		{
			name:       "query is plain text, not a pattern",
			files:      with(map[string]string{"system/re.md": "# Re\nprice is $5.00 (net)\n"}),
			query:      "?q=" + url.QueryEscape("$5.00 (net"),
			wantStatus: http.StatusOK,
			wantPaths:  []string{"system/re.md"},
		},
		{
			name:       "no match gives an empty list",
			files:      base,
			query:      "?q=giraffe",
			wantStatus: http.StatusOK,
			wantPaths:  []string{},
		},
		{
			name: "three matches with limit 2 are truncated",
			files: with(map[string]string{
				"system/a.md": "marker\n", "system/b.md": "marker\n", "system/c.md": "marker\n",
			}),
			query:         "?q=marker&limit=2",
			wantStatus:    http.StatusOK,
			wantPaths:     []string{"system/a.md", "system/b.md"},
			wantTruncated: true,
		},
		{
			name:       "two matches with limit 2 are not truncated",
			files:      with(map[string]string{"system/a.md": "marker\n", "system/b.md": "marker\n"}),
			query:      "?q=marker&limit=2",
			wantStatus: http.StatusOK,
			wantPaths:  []string{"system/a.md", "system/b.md"},
		},
		{
			name:          "limit 500 works as 50",
			files:         many,
			query:         "?q=marker&limit=500",
			wantStatus:    http.StatusOK,
			wantPaths:     wantMany,
			wantTruncated: true,
		},
		{
			name:          "no limit means 20",
			files:         many,
			query:         "?q=marker",
			wantStatus:    http.StatusOK,
			wantPaths:     wantMany[:20],
			wantTruncated: true,
		},
		{
			name:       "text on three lines gives one entry with the first line",
			files:      with(map[string]string{"system/three.md": "# Three\nfirst needle\nsecond needle\nthird needle\n"}),
			query:      "?q=needle",
			wantStatus: http.StatusOK,
			wantPaths:  []string{"system/three.md"},
			check: func(t *testing.T, got docsSearchResponse) {
				if got.Entries[0].Snippet != "first needle" {
					t.Errorf("Snippet = %q, want %q", got.Entries[0].Snippet, "first needle")
				}
			},
		},
		{
			name:       "line of 500 characters gives a snippet of 200",
			files:      with(map[string]string{"system/long.md": "# Long\n" + longLine + "\n"}),
			query:      "?q=needle",
			wantStatus: http.StatusOK,
			wantPaths:  []string{"system/long.md"},
			check: func(t *testing.T, got docsSearchResponse) {
				if want := strings.Repeat("é", 200); got.Entries[0].Snippet != want {
					t.Errorf("Snippet has %d runes, want the first 200 runes of the line", utf8.RuneCountInString(got.Entries[0].Snippet))
				}
			},
		},
		{
			name:       "file over 512 KB is not searched",
			files:      with(map[string]string{"system/big.md": bigFile, "system/small.md": "small needle\n"}),
			query:      "?q=needle",
			wantStatus: http.StatusOK,
			wantPaths:  []string{"system/small.md"},
		},
		{
			name:       "text only in graph.json gives no entry",
			files:      with(map[string]string{"knowledge/graph.json": `{"nodes":{"okapi":{}}}`}),
			query:      "?q=okapi",
			wantStatus: http.StatusOK,
			wantPaths:  []string{},
		},
		{
			name:        "symlink to a file outside .agent gives no entry",
			files:       base,
			outsideLink: "escape.md",
			query:       "?q=zebra+secret",
			wantStatus:  http.StatusOK,
			wantPaths:   []string{},
		},
	}
	runDocsSearchCases(t, tests)
}

func TestHandleDocsSearch_Errors(t *testing.T) {
	files := map[string]string{"system/a.md": "# A\nmarker\n"}
	tests := []docsSearchCase{
		{name: "query of one character", files: files, query: "?q=m", wantStatus: http.StatusBadRequest, wantErr: "query must have 2 to 200 characters"},
		{name: "query of one character after trim", files: files, query: "?q=++m++", wantStatus: http.StatusBadRequest, wantErr: "query must have 2 to 200 characters"},
		{name: "query of 201 characters", files: files, query: "?q=" + url.QueryEscape(strings.Repeat("é", 201)), wantStatus: http.StatusBadRequest, wantErr: "query must have 2 to 200 characters"},
		{name: "missing q", files: files, query: "", wantStatus: http.StatusBadRequest, wantErr: "query must have 2 to 200 characters"},
		{name: "limit 0", files: files, query: "?q=marker&limit=0", wantStatus: http.StatusBadRequest, wantErr: "malformed limit"},
		{name: "limit x", files: files, query: "?q=marker&limit=x", wantStatus: http.StatusBadRequest, wantErr: "malformed limit"},
		{name: "unknown project", files: files, query: "?q=marker&project=/nonexistent/other-project", wantStatus: http.StatusNotFound, wantErr: docsNotFoundMsg},
		{name: "no .agent directory", noAgent: true, query: "?q=marker", wantStatus: http.StatusNotFound, wantErr: "no .agent directory"},
		{name: "method POST", files: files, method: http.MethodPost, query: "?q=marker", wantStatus: http.StatusMethodNotAllowed, wantErr: "method not allowed"},
	}
	runDocsSearchCases(t, tests)
}

func TestHandleDocsSearch_QueryOf200CharactersIsAccepted(t *testing.T) {
	q := strings.Repeat("é", 200)
	runDocsSearchCases(t, []docsSearchCase{{
		name:       "200 runes",
		files:      map[string]string{"system/a.md": "# A\n" + q + "\n"},
		query:      "?q=" + url.QueryEscape(q),
		wantStatus: http.StatusOK,
		wantPaths:  []string{"system/a.md"},
	}})
}

func TestHandleDocsSearch_CancelledContext(t *testing.T) {
	root := buildDocsFixture(t)
	s := newTestServerWithDocsProject(root)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httpTestRequest(t, http.MethodGet, "/api/v1/docs/search?q=pattern", nil).WithContext(ctx)
	w := newTestResponseRecorder()
	s.handleDocsSearch(w, req) // must return, with no panic

	if strings.Contains(w.body.String(), "knowledge/memories") {
		t.Errorf("a cancelled request still searched the documents: %s", w.body.String())
	}
}

// --- handleDocsSummary ---------------------------------------------------

// docsGit runs git in dir with the given commit date for both author and
// committer, failing the test on error.
func docsGit(t *testing.T, dir string, when time.Time, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	stamp := when.UTC().Format(time.RFC3339)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_DATE="+stamp, "GIT_COMMITTER_DATE="+stamp,
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
}

func getDocsSummary(t *testing.T, s *Server) (docsSummaryResponse, string) {
	t.Helper()
	req := httpTestRequest(t, http.MethodGet, "/api/v1/docs/summary", nil)
	w := newTestResponseRecorder()
	s.handleDocsSummary(w, req)
	if w.status != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", w.status, w.body.String())
	}
	var got docsSummaryResponse
	if err := json.Unmarshal(w.body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v (body=%s)", err, w.body.String())
	}
	return got, w.body.String()
}

func TestHandleDocsSummary_GitDatesNotMtime(t *testing.T) {
	requireGit(t)
	root := t.TempDir()
	agent := filepath.Join(root, ".agent")
	now := time.Now()

	docsWriteFile(t, filepath.Join(agent, "system", "old.md"), "# old")
	docsWriteFile(t, filepath.Join(agent, "system", "edited.md"), "# v1")
	docsWriteFile(t, filepath.Join(agent, "knowledge", "memories", "patterns", "p-old.md"), "# p1")
	docsWriteFile(t, filepath.Join(agent, "knowledge", "memories", "patterns", "p-edited.md"), "# v1")
	docsGit(t, root, now, "init", "-q")
	docsGit(t, root, now.Add(-10*24*time.Hour), "add", "-A")
	docsGit(t, root, now.Add(-10*24*time.Hour), "commit", "-q", "-m", "add")

	// Added yesterday, brand new this week.
	docsWriteFile(t, filepath.Join(agent, "tasks", "TASK-9-new.md"), "# new")
	docsWriteFile(t, filepath.Join(agent, "knowledge", "memories", "learnings", "l-new.md"), "# l")
	docsGit(t, root, now.Add(-24*time.Hour), "add", "-A")
	docsGit(t, root, now.Add(-24*time.Hour), "commit", "-q", "-m", "add new")

	// Added 10 days ago, edited yesterday: updated, not created.
	docsWriteFile(t, filepath.Join(agent, "system", "edited.md"), "# v2")
	docsWriteFile(t, filepath.Join(agent, "knowledge", "memories", "patterns", "p-edited.md"), "# v2")
	docsGit(t, root, now.Add(-24*time.Hour), "commit", "-q", "-am", "edit")

	// Untracked file: no git date, must not count even though its mtime is now.
	docsWriteFile(t, filepath.Join(agent, "system", "untracked.md"), "# u")

	s := newTestServerWithDocsProject(root)
	got, _ := getDocsSummary(t, s)

	if got.Docs.CreatedThisWeek == nil || *got.Docs.CreatedThisWeek != 1 {
		t.Errorf("docs.createdThisWeek = %v, want 1 (only TASK-9-new.md)", got.Docs.CreatedThisWeek)
	}
	if got.Docs.UpdatedThisWeek == nil || *got.Docs.UpdatedThisWeek != 2 {
		t.Errorf("docs.updatedThisWeek = %v, want 2 (edited.md + TASK-9-new.md)", got.Docs.UpdatedThisWeek)
	}
	if got.Memory.Total != 3 {
		t.Errorf("memory.total = %d, want 3", got.Memory.Total)
	}
	if got.Memory.CreatedThisWeek == nil || *got.Memory.CreatedThisWeek != 1 {
		t.Errorf("memory.createdThisWeek = %v, want 1 (l-new.md)", got.Memory.CreatedThisWeek)
	}
	if got.Memory.UpdatedThisWeek == nil || *got.Memory.UpdatedThisWeek != 2 {
		t.Errorf("memory.updatedThisWeek = %v, want 2 (p-edited.md + l-new.md)", got.Memory.UpdatedThisWeek)
	}
}

func TestHandleDocsSummary_FreshCloneNotAllUpdated(t *testing.T) {
	requireGit(t)
	root := t.TempDir()
	now := time.Now()
	docsWriteFile(t, filepath.Join(root, ".agent", "system", "a.md"), "# a")
	docsGit(t, root, now, "init", "-q")
	docsGit(t, root, now.Add(-30*24*time.Hour), "add", "-A")
	docsGit(t, root, now.Add(-30*24*time.Hour), "commit", "-q", "-m", "old")
	// mtime of the file is "now" (as after a fresh clone); git says 30 days ago.

	got, _ := getDocsSummary(t, newTestServerWithDocsProject(root))
	if got.Docs.UpdatedThisWeek == nil || *got.Docs.UpdatedThisWeek != 0 {
		t.Errorf("docs.updatedThisWeek = %v, want 0", got.Docs.UpdatedThisWeek)
	}
}

func TestHandleDocsSummary_GraphPresentAndAbsent(t *testing.T) {
	requireGit(t)

	t.Run("with graph.json", func(t *testing.T) {
		root := buildDocsFixture(t)
		docsWriteFile(t, filepath.Join(root, ".agent", "knowledge", "graph.json"), `{
			"updated": "2026-10-15T10:28:29.793377+00:00",
			"last_updated": "2026-10-22T14:45:33.958570+00:00",
			"nodes": {"concepts": {"a": {}, "b": {}}, "tasks": {"TASK-1": {}}, "memories": {"m1": {}}},
			"edges": [{"from":"a","to":"b"}, {"from":"b","to":"a"}],
			"stats": {"total_nodes": 999, "total_edges": 999}
		}`)
		got, _ := getDocsSummary(t, newTestServerWithDocsProject(root))
		if got.Graph == nil {
			t.Fatal("graph = null, want object")
		}
		if got.Graph.Nodes != 4 || got.Graph.Edges != 2 {
			t.Errorf("graph nodes/edges = %d/%d, want 4/2", got.Graph.Nodes, got.Graph.Edges)
		}
		want := time.Date(2026, 10, 22, 14, 45, 33, 958570000, time.UTC)
		if got.Graph.UpdatedAt == nil || !got.Graph.UpdatedAt.Equal(want) {
			t.Errorf("graph.updatedAt = %v, want %v", got.Graph.UpdatedAt, want)
		}
	})

	t.Run("without graph.json", func(t *testing.T) {
		root := buildDocsFixture(t)
		if err := os.Remove(filepath.Join(root, ".agent", "knowledge", "graph.json")); err != nil {
			t.Fatal(err)
		}
		got, body := getDocsSummary(t, newTestServerWithDocsProject(root))
		if got.Graph != nil {
			t.Errorf("graph = %+v, want null", got.Graph)
		}
		if !strings.Contains(body, `"graph":null`) {
			t.Errorf("body must serialize graph as null: %s", body)
		}
	})
}

func TestHandleDocsSummary_ReadCounterIsNull(t *testing.T) {
	requireGit(t)
	root := buildDocsFixture(t)
	got, body := getDocsSummary(t, newTestServerWithDocsProject(root))
	if got.Docs.ReadByPilotThisWeek != nil || got.Memory.ReadByPilotThisWeek != nil {
		t.Errorf("readByPilotThisWeek must be nil: %+v %+v", got.Docs, got.Memory)
	}
	if n := strings.Count(body, `"readByPilotThisWeek":null`); n != 2 {
		t.Errorf("want 2 null readByPilotThisWeek fields, got %d: %s", n, body)
	}
}

func TestHandleDocsSummary_NotGitRepoYieldsNullCounts(t *testing.T) {
	requireGit(t)
	root := buildDocsFixture(t) // t.TempDir(), not a git repo
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(root))
	got, body := getDocsSummary(t, newTestServerWithDocsProject(root))
	if got.Docs.CreatedThisWeek != nil || got.Docs.UpdatedThisWeek != nil {
		t.Errorf("docs counts must be null without git: %s", body)
	}
	if got.Memory.Total != 5 {
		t.Errorf("memory.total = %d, want 5", got.Memory.Total)
	}
}

func TestHandleDocsSummary_ErrorLadder(t *testing.T) {
	root := buildDocsFixture(t)
	s := newTestServerWithDocsProject(root)

	w := newTestResponseRecorder()
	s.handleDocsSummary(w, httpTestRequest(t, http.MethodPost, "/api/v1/docs/summary", nil))
	if w.status != http.StatusMethodNotAllowed {
		t.Errorf("POST status = %d, want 405", w.status)
	}

	w = newTestResponseRecorder()
	s.handleDocsSummary(w, httpTestRequest(t, http.MethodGet, "/api/v1/docs/summary?project=/somewhere/else", nil))
	if w.status != http.StatusNotFound {
		t.Errorf("unknown project status = %d, want 404", w.status)
	}
}

func TestParseDocsGitLog(t *testing.T) {
	out := "\x011000\n\nM\tsystem/a.md\n\x01500\n\nA\tsystem/a.md\nA\tsystem/b.md\n"
	h := parseDocsGitLog(out)
	a := h["system/a.md"]
	if a.updated.Unix() != 1000 || a.created.Unix() != 500 {
		t.Errorf("a = %+v, want updated=1000 created=500", a)
	}
	b := h["system/b.md"]
	if b.updated.Unix() != 500 || b.created.Unix() != 500 {
		t.Errorf("b = %+v", b)
	}
}

// --- GH-7077: ?project= by name or configured path ----------------------

// docsByNameFixture holds the directories of the TestDocsProjectByName
// tests, all siblings under one temporary parent: own (the docs project of
// the daemon, with .agent), second (a configured project with .agent), bare
// (a configured project with no .agent) and outsider (a directory named x
// with .agent that is NOT in the config: "../x" seen from own).
type docsByNameFixture struct {
	own, second, bare, outsider string
	registry                    *fakeGitGraphProjects
}

func buildDocsByNameFixture(t *testing.T) docsByNameFixture {
	t.Helper()
	parent := t.TempDir()
	f := docsByNameFixture{
		own:      filepath.Join(parent, "own"),
		second:   filepath.Join(parent, "second"),
		bare:     filepath.Join(parent, "bare"),
		outsider: filepath.Join(parent, "x"),
	}
	docsWriteFile(t, filepath.Join(f.own, ".agent", "tasks", "own.md"), "# own doc\nneedle\n")
	docsWriteFile(t, filepath.Join(f.own, ".agent", "knowledge", "memories", "patterns", "p1.md"), "# p1")
	docsWriteFile(t, filepath.Join(f.second, ".agent", "tasks", "second.md"), "# second doc\nneedle\n")
	docsWriteFile(t, filepath.Join(f.second, ".agent", "tasks", "big.md"), "# big\n"+strings.Repeat("a", docsMaxFileBytes+1))
	docsWriteFile(t, filepath.Join(f.second, ".agent", "knowledge", "memories", "patterns", "p1.md"), "# p1")
	docsWriteFile(t, filepath.Join(f.second, ".agent", "knowledge", "memories", "pitfalls", "f1.md"), "# f1")
	if err := os.MkdirAll(f.bare, 0o755); err != nil {
		t.Fatalf("mkdir bare: %v", err)
	}
	docsWriteFile(t, filepath.Join(f.outsider, ".agent", "tasks", "outsider.md"), "# outsider secret\nneedle\n")
	docsWriteFile(t, filepath.Join(f.outsider, ".agent", "DEVELOPMENT-README.md"), "# outsider secret")
	f.registry = &fakeGitGraphProjects{projects: []*comms.ProjectInfo{
		{Name: "Pilot", Path: f.own},
		{Name: "second", Path: f.second},
		{Name: "bare", Path: f.bare},
	}}
	return f
}

// docsByNameScope is the dashboard scope of the server under test.
type docsByNameScope int

const (
	docsScopeAll docsByNameScope = iota
	docsScopeProject
	docsScopeNoRegistry // scope all, but no registry set (the GH-5003 server)
)

func (f docsByNameFixture) server(scope docsByNameScope) *Server {
	s := newTestServerWithDocsProject(f.own)
	switch scope {
	case docsScopeAll:
		s.SetGitGraphProjects(f.registry)
	case docsScopeProject:
		s.SetGitGraphProjects(f.registry)
		s.SetDashboardProjectPath(f.own)
	}
	return s
}

type docsByNameCase struct {
	name    string
	scope   docsByNameScope
	route   string // tree, file, search or summary
	project string // the ?project= value; "" = omitted
	path    string // the ?path= value of the file route
	status  int
	errBody string // the "error" value of a refused answer
	want    string // a text the body of a 200 answer must hold
}

func runDocsByNameCases(t *testing.T, f docsByNameFixture, tests []docsByNameCase) {
	t.Helper()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := f.server(tt.scope)
			q := url.Values{}
			if tt.project != "" {
				q.Set("project", tt.project)
			}
			var handler func(http.ResponseWriter, *http.Request)
			switch tt.route {
			case "tree":
				handler = s.handleDocsTree
			case "file":
				handler = s.handleDocsFile
				q.Set("path", tt.path)
			case "search":
				handler = s.handleDocsSearch
				q.Set("q", "needle")
			case "summary":
				handler = s.handleDocsSummary
			default:
				t.Fatalf("unknown route %q", tt.route)
			}
			w := newTestResponseRecorder()
			handler(w, httpTestRequest(t, http.MethodGet, "/api/v1/docs/"+tt.route+"?"+q.Encode(), nil))

			body := w.body.String()
			if w.status != tt.status {
				t.Fatalf("status = %d, want %d (body=%s)", w.status, tt.status, body)
			}
			if strings.Contains(body, "outsider") {
				t.Errorf("body holds a file of the directory outside the config: %s", body)
			}
			if tt.errBody != "" {
				var got docsErrorBody
				if err := json.Unmarshal(w.body.Bytes(), &got); err != nil {
					t.Fatalf("unmarshal: %v (body=%s)", err, body)
				}
				if got.Error != tt.errBody {
					t.Errorf("error = %q, want %q", got.Error, tt.errBody)
				}
			}
			if tt.want != "" && !strings.Contains(body, tt.want) {
				t.Errorf("body does not hold %q: %s", tt.want, body)
			}
		})
	}
}

func TestDocsProjectByName_Tree(t *testing.T) {
	f := buildDocsByNameFixture(t)
	tests := []docsByNameCase{
		{name: "docs project by name in another letter case, scope all", scope: docsScopeAll, route: "tree", project: "pILOT", status: http.StatusOK, want: "tasks/own.md"},
		{name: "docs project by name in another letter case, scope project", scope: docsScopeProject, route: "tree", project: "pILOT", status: http.StatusOK, want: "tasks/own.md"},
		{name: "docs project by path, scope project", scope: docsScopeProject, route: "tree", project: f.own, status: http.StatusOK, want: "tasks/own.md"},
		{name: "no value, scope project", scope: docsScopeProject, route: "tree", status: http.StatusOK, want: "tasks/own.md"},

		{name: "second project by name, scope all", scope: docsScopeAll, route: "tree", project: "second", status: http.StatusOK, want: "tasks/second.md"},
		{name: "second project by path, scope all", scope: docsScopeAll, route: "tree", project: f.second, status: http.StatusOK, want: "tasks/second.md"},
		{name: "second project by unclean path, scope all", scope: docsScopeAll, route: "tree", project: f.second + "/", status: http.StatusOK, want: "tasks/second.md"},
		{name: "project with no .agent by name, scope all", scope: docsScopeAll, route: "tree", project: "bare", status: http.StatusNotFound, errBody: "no .agent directory"},
		{name: "project with no .agent by path, scope all", scope: docsScopeAll, route: "tree", project: f.bare, status: http.StatusNotFound, errBody: "no .agent directory"},

		{name: "second project by name, scope project", scope: docsScopeProject, route: "tree", project: "second", status: http.StatusNotFound, errBody: docsNotFoundMsg},
		{name: "second project by path, scope project", scope: docsScopeProject, route: "tree", project: f.second, status: http.StatusNotFound, errBody: docsNotFoundMsg},
		{name: "project with no .agent by name, scope project", scope: docsScopeProject, route: "tree", project: "bare", status: http.StatusNotFound, errBody: docsNotFoundMsg},

		{name: "unknown name, scope all", scope: docsScopeAll, route: "tree", project: "nope", status: http.StatusNotFound, errBody: docsNotFoundMsg},
		{name: "relative value ../x, scope all", scope: docsScopeAll, route: "tree", project: "../x", status: http.StatusNotFound, errBody: docsNotFoundMsg},
		{name: "relative value ../x, scope project", scope: docsScopeProject, route: "tree", project: "../x", status: http.StatusNotFound, errBody: docsNotFoundMsg},
		{name: "absolute path not in the config, scope all", scope: docsScopeAll, route: "tree", project: f.outsider, status: http.StatusNotFound, errBody: docsNotFoundMsg},
		{name: "absolute path not in the config, scope project", scope: docsScopeProject, route: "tree", project: f.outsider, status: http.StatusNotFound, errBody: docsNotFoundMsg},

		{name: "no registry, no value", scope: docsScopeNoRegistry, route: "tree", status: http.StatusOK, want: "tasks/own.md"},
		{name: "no registry, docs project by path", scope: docsScopeNoRegistry, route: "tree", project: f.own, status: http.StatusOK, want: "tasks/own.md"},
		{name: "no registry, docs project by name", scope: docsScopeNoRegistry, route: "tree", project: "Pilot", status: http.StatusNotFound, errBody: docsNotFoundMsg},
		{name: "no registry, second project by path", scope: docsScopeNoRegistry, route: "tree", project: f.second, status: http.StatusNotFound, errBody: docsNotFoundMsg},
		{name: "no registry, relative value ../x", scope: docsScopeNoRegistry, route: "tree", project: "../x", status: http.StatusNotFound, errBody: docsNotFoundMsg},
	}
	runDocsByNameCases(t, f, tests)
}

func TestDocsProjectByName_File(t *testing.T) {
	f := buildDocsByNameFixture(t)
	tests := []docsByNameCase{
		{name: "docs project by name in another letter case", scope: docsScopeProject, route: "file", project: "pilot", path: "tasks/own.md", status: http.StatusOK, want: "own doc"},
		{name: "second project by name, scope all", scope: docsScopeAll, route: "file", project: "SECOND", path: "tasks/second.md", status: http.StatusOK, want: "second doc"},
		{name: "second project by path, scope all", scope: docsScopeAll, route: "file", project: f.second, path: "tasks/second.md", status: http.StatusOK, want: "second doc"},
		{name: "second project by name, scope project", scope: docsScopeProject, route: "file", project: "second", path: "tasks/second.md", status: http.StatusNotFound, errBody: docsNotFoundMsg},
		{name: "file over 512 KB of the second project", scope: docsScopeAll, route: "file", project: "second", path: "tasks/big.md", status: http.StatusRequestEntityTooLarge, errBody: "file exceeds 512KB limit"},
		{name: "traversal out of the second project", scope: docsScopeAll, route: "file", project: "second", path: "../../x/.agent/tasks/outsider.md", status: http.StatusNotFound, errBody: docsNotFoundMsg},
		{name: "relative value ../x", scope: docsScopeAll, route: "file", project: "../x", path: "tasks/outsider.md", status: http.StatusNotFound, errBody: docsNotFoundMsg},
		{name: "project with no .agent", scope: docsScopeAll, route: "file", project: "bare", path: "tasks/a.md", status: http.StatusNotFound, errBody: "no .agent directory"},
		{name: "no registry, docs project by name", scope: docsScopeNoRegistry, route: "file", project: "Pilot", path: "tasks/own.md", status: http.StatusNotFound, errBody: docsNotFoundMsg},
	}
	runDocsByNameCases(t, f, tests)
}

func TestDocsProjectByName_Search(t *testing.T) {
	f := buildDocsByNameFixture(t)
	tests := []docsByNameCase{
		{name: "docs project by name in another letter case", scope: docsScopeProject, route: "search", project: "PILOT", status: http.StatusOK, want: "tasks/own.md"},
		{name: "second project by name, scope all", scope: docsScopeAll, route: "search", project: "second", status: http.StatusOK, want: "tasks/second.md"},
		{name: "second project by path, scope all", scope: docsScopeAll, route: "search", project: f.second, status: http.StatusOK, want: "tasks/second.md"},
		{name: "second project by name, scope project", scope: docsScopeProject, route: "search", project: "second", status: http.StatusNotFound, errBody: docsNotFoundMsg},
		{name: "relative value ../x", scope: docsScopeAll, route: "search", project: "../x", status: http.StatusNotFound, errBody: docsNotFoundMsg},
		{name: "absolute path not in the config", scope: docsScopeAll, route: "search", project: f.outsider, status: http.StatusNotFound, errBody: docsNotFoundMsg},
		{name: "no registry, docs project by name", scope: docsScopeNoRegistry, route: "search", project: "Pilot", status: http.StatusNotFound, errBody: docsNotFoundMsg},
	}
	runDocsByNameCases(t, f, tests)
}

func TestDocsProjectByName_Summary(t *testing.T) {
	f := buildDocsByNameFixture(t)
	tests := []docsByNameCase{
		{name: "docs project by name in another letter case", scope: docsScopeProject, route: "summary", project: "pilot", status: http.StatusOK, want: `"total":1`},
		{name: "second project by name, scope all", scope: docsScopeAll, route: "summary", project: "second", status: http.StatusOK, want: `"total":2`},
		{name: "second project by path, scope all", scope: docsScopeAll, route: "summary", project: f.second, status: http.StatusOK, want: `"total":2`},
		{name: "second project by name, scope project", scope: docsScopeProject, route: "summary", project: "second", status: http.StatusNotFound, errBody: docsNotFoundMsg},
		{name: "project with no .agent, scope all", scope: docsScopeAll, route: "summary", project: "bare", status: http.StatusNotFound, errBody: "no .agent directory"},
		{name: "relative value ../x", scope: docsScopeAll, route: "summary", project: "../x", status: http.StatusNotFound, errBody: docsNotFoundMsg},
		{name: "no registry, docs project by name", scope: docsScopeNoRegistry, route: "summary", project: "Pilot", status: http.StatusNotFound, errBody: docsNotFoundMsg},
	}
	runDocsByNameCases(t, f, tests)
}
