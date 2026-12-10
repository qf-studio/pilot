package gateway

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/qf-studio/pilot/internal/executor/secretpatterns"
)

// daemonLogMaxReadBytes is the most of the daemon log file that one request
// of GET /api/v1/daemon-log reads: the last 32 MB. It bounds the time and the
// memory of a request on a large file; a range that starts before it is
// reported as truncated (GH-6998).
const daemonLogMaxReadBytes int64 = 32 << 20

// daemonLogReadRange is the read range in force; tests set a small value.
var daemonLogReadRange = daemonLogMaxReadBytes

const (
	daemonLogDefaultWindow   = 15 * time.Minute
	daemonLogDefaultLimit    = 100
	daemonLogMaxLimit        = 500
	daemonLogMaxContainsRune = 200
	daemonLogMaxLineRunes    = 2000
)

// daemonLogResponse is the body of GET /api/v1/daemon-log. Lines is never
// null; From and To are the times of the first and the last line, empty when
// no line matched.
type daemonLogResponse struct {
	Lines     []string `json:"lines"`
	Truncated bool     `json:"truncated"`
	From      string   `json:"from"`
	To        string   `json:"to"`
}

// daemonLogQuery is the parsed filter of one request.
type daemonLogQuery struct {
	since, until time.Time // until zero = no upper bound
	level        slog.Level
	hasLevel     bool
	component    string
	task         string
	contains     string // lower case; "" = no filter
	limit        int
}

// daemonLogRecord is the part of one slog text line that the filter reads.
type daemonLogRecord struct {
	time      time.Time
	hasTime   bool
	level     slog.Level
	hasLevel  bool
	component string
	task      string
}

// handleDaemonLog serves GET /api/v1/daemon-log: the last lines of the log
// file of this daemon that match the filter, each one redacted again on read
// (GH-6998). The caller never names a file.
func (s *Server) handleDaemonLog(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	s.mu.RLock()
	path := s.daemonLogPath
	nowFn := s.nowFn
	s.mu.RUnlock()

	if path == "" || path == "off" {
		http.Error(w, "daemon log file not configured", http.StatusServiceUnavailable)
		return
	}

	now := time.Now()
	if nowFn != nil {
		now = nowFn()
	}
	q, msg := parseDaemonLogQuery(r, now)
	if msg != "" {
		http.Error(w, msg, http.StatusBadRequest)
		return
	}

	resp, err := readDaemonLog(r, path, q)
	if err != nil {
		http.Error(w, "failed to read daemon log", http.StatusInternalServerError)
		return
	}
	writeJSON(w, resp)
}

// parseDaemonLogQuery reads the query values; a non-empty msg is the text of
// the 400 answer.
func parseDaemonLogQuery(r *http.Request, now time.Time) (daemonLogQuery, string) {
	v := r.URL.Query()
	q := daemonLogQuery{since: now.Add(-daemonLogDefaultWindow), limit: daemonLogDefaultLimit}

	if s := v.Get("since"); s != "" {
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return q, "malformed time"
		}
		q.since = t
	}
	if s := v.Get("until"); s != "" {
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return q, "malformed time"
		}
		q.until = t
	}
	if s := v.Get("level"); s != "" {
		switch strings.ToLower(s) {
		case "debug":
			q.level = slog.LevelDebug
		case "info":
			q.level = slog.LevelInfo
		case "warn":
			q.level = slog.LevelWarn
		case "error":
			q.level = slog.LevelError
		default:
			return q, "malformed level"
		}
		q.hasLevel = true
	}
	q.component = v.Get("component")
	q.task = v.Get("task")
	if s := v.Get("contains"); s != "" {
		if utf8.RuneCountInString(s) > daemonLogMaxContainsRune {
			return q, "contains must have at most 200 characters"
		}
		q.contains = strings.ToLower(s)
	}
	if s := v.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			return q, "malformed limit"
		}
		q.limit = min(n, daemonLogMaxLimit)
	}
	return q, ""
}

// readDaemonLog reads the last daemonLogReadRange bytes of the file at path
// and keeps the last q.limit lines that match, in the order of the file. A
// file that does not exist is an empty answer: the daemon has not logged yet.
func readDaemonLog(r *http.Request, path string, q daemonLogQuery) (daemonLogResponse, error) {
	resp := daemonLogResponse{Lines: []string{}}

	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return resp, nil
		}
		return resp, err
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return resp, err
	}
	size := info.Size()
	start := int64(0)
	if size > daemonLogReadRange {
		start = size - daemonLogReadRange
	}
	cut := start > 0
	// Read from one byte before the range and drop through the first newline:
	// the first line kept is the first full line inside the range, also when
	// the range starts right after a newline.
	readFrom := start
	if cut {
		readFrom = start - 1
	}
	if _, err := f.Seek(readFrom, io.SeekStart); err != nil {
		return resp, err
	}
	// Decision: read only up to the size seen at Stat — lines that the daemon
	// writes during the read are left for the next request.
	br := bufio.NewReaderSize(io.LimitReader(f, size-readFrom), 64*1024)
	if cut {
		// A first partial line longer than the buffer comes back in parts.
		_, err := br.ReadSlice('\n')
		for errors.Is(err, bufio.ErrBufferFull) {
			_, err = br.ReadSlice('\n')
		}
		if errors.Is(err, io.EOF) {
			resp.Truncated = true // no full line inside the range
			return resp, nil
		}
		if err != nil {
			return resp, err
		}
	}

	type kept struct {
		line string
		at   time.Time
	}
	ring := make([]kept, 0, q.limit)
	next := 0 // the oldest entry of ring once it is full
	matched := 0
	var lastTime, firstTime time.Time
	sawTime := false

	ctx := r.Context()
	for n := 0; ; n++ {
		if n%4096 == 0 && ctx.Err() != nil {
			return resp, ctx.Err()
		}
		raw, readErr := br.ReadBytes('\n')
		if len(raw) == 0 && readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return resp, readErr
		}
		raw = bytes.TrimRight(raw, "\r\n")

		rec := parseDaemonLogLine(raw)
		if rec.hasTime {
			lastTime = rec.time
			if !sawTime {
				firstTime = rec.time
				sawTime = true
			}
		} else {
			// A line without time= (a part of a panic text, for example) has
			// the time of the line before it.
			rec.time = lastTime
		}

		if daemonLogMatches(rec, q) {
			// Decision: redact before the contains filter, so contains cannot
			// probe for a secret value that the answer masks.
			line := string(secretpatterns.RedactBytes(raw))
			if q.contains == "" || strings.Contains(strings.ToLower(line), q.contains) {
				matched++
				entry := kept{line: cutRunes(line, daemonLogMaxLineRunes), at: rec.time}
				if len(ring) < q.limit {
					ring = append(ring, entry)
				} else {
					ring[next] = entry
					next = (next + 1) % q.limit
				}
			}
		}
		if readErr != nil {
			break // the last line of the file has no newline
		}
	}

	for i := range ring {
		e := ring[(next+i)%len(ring)]
		resp.Lines = append(resp.Lines, e.line)
	}
	if len(ring) > 0 {
		resp.From = ring[next%len(ring)].at.Format(time.RFC3339Nano)
		resp.To = ring[(next+len(ring)-1)%len(ring)].at.Format(time.RFC3339Nano)
	}
	// The range cut the search when the file goes on before it and its first
	// line is later than since: lines that match can lie before the range.
	rangeCut := cut && (!sawTime || firstTime.After(q.since))
	resp.Truncated = matched > q.limit || rangeCut
	return resp, nil
}

// daemonLogMatches applies every filter but contains. A line without its own
// time matches only a request with no filter of level, component or task.
func daemonLogMatches(rec daemonLogRecord, q daemonLogQuery) bool {
	if rec.time.Before(q.since) {
		return false
	}
	if !q.until.IsZero() && rec.time.After(q.until) {
		return false
	}
	if !rec.hasTime {
		return !q.hasLevel && q.component == "" && q.task == ""
	}
	if q.hasLevel && (!rec.hasLevel || rec.level < q.level) {
		return false
	}
	if q.component != "" && rec.component != q.component {
		return false
	}
	if q.task != "" && rec.task != q.task {
		return false
	}
	return true
}

// parseDaemonLogLine reads the pairs of one line of the slog text handler and
// keeps time=, level=, component= and task_id= (msg= and every other pair are
// read past, so a quoted message that holds "component=x" is no pair).
// hasTime is false when the line does not start with a time= pair that
// parses. A value in double quotes can hold spaces and escaped quotes; the
// first pair of a key wins.
func parseDaemonLogLine(line []byte) daemonLogRecord {
	var rec daemonLogRecord
	if !bytes.HasPrefix(line, []byte("time=")) {
		return rec
	}
	var haveComponent, haveTask bool
	for i := 0; i < len(line); {
		for i < len(line) && line[i] == ' ' {
			i++
		}
		keyStart := i
		for i < len(line) && line[i] != '=' && line[i] != ' ' {
			i++
		}
		if i >= len(line) || line[i] == ' ' {
			continue // a word without '=': not a pair
		}
		key := string(line[keyStart:i])
		i++ // '='
		var value string
		if i < len(line) && line[i] == '"' {
			end := i + 1
			for end < len(line) && line[end] != '"' {
				if line[end] == '\\' {
					end++
				}
				end++
			}
			if end >= len(line) {
				end = len(line) - 1 // an open quote runs to the end of the line
			}
			quoted := string(line[i : end+1])
			if v, err := strconv.Unquote(quoted); err == nil {
				value = v
			} else {
				value = strings.Trim(quoted, `"`)
			}
			i = end + 1
		} else {
			valueStart := i
			for i < len(line) && line[i] != ' ' {
				i++
			}
			value = string(line[valueStart:i])
		}

		switch key {
		case "time":
			if keyStart == 0 {
				if t, err := time.Parse(time.RFC3339Nano, value); err == nil {
					rec.time, rec.hasTime = t, true
				}
			}
		case "level":
			if !rec.hasLevel {
				var lv slog.Level
				if err := lv.UnmarshalText([]byte(value)); err == nil {
					rec.level, rec.hasLevel = lv, true
				}
			}
		case "component":
			if !haveComponent {
				rec.component, haveComponent = value, true
			}
		case "task_id":
			if !haveTask {
				rec.task, haveTask = value, true
			}
		}
		if !rec.hasTime {
			return rec // time= did not parse: the line has no time of its own
		}
	}
	return rec
}

// cutRunes returns s cut to at most n runes.
func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	count := 0
	for i := range s {
		if count == n {
			return s[:i]
		}
		count++
	}
	return s
}
