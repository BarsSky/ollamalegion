// log_journal.go — R1097: durable previous-session log tail for the balancer.
//
// The live broker is in-memory only. That is sufficient for tailing while the
// process runs, but after a container recreate/restart the old ring buffer and
// the old container's stdout are gone. This journal keeps a bounded JSONL tail
// under the persistent balancer data volume and rotates it on startup so the
// last session can be restored into the live broker and seen in the existing
// WebUI/export paths.
//
// Files (inside dir):
//
//	balancer-logs-current.jsonl   — entries written by the running session
//	balancer-logs-previous.jsonl  — entries of the previous session/segment
//
// Rotation is intentionally one-deep: after a restart only the last session is
// restored. During a very long session the current file rotates when it reaches
// maxBytes; the newest segment remains current and the older segment is kept as
// previous until the next restart.
package logger

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	logJournalCurrentName  = "balancer-logs-current.jsonl"
	logJournalPreviousName = "balancer-logs-previous.jsonl"
	// DefaultLogJournalMaxBytes caps one on-disk log segment. 32 MiB is far
	// larger than the 5000-entry live ring, but still small enough for a
	// persistent data volume and a fast startup scan.
	DefaultLogJournalMaxBytes int64 = 32 << 20
)

// LogJournal is an append-only JSONL writer with a previous-session file.
// It is deliberately independent from LogBroker: a write failure must never
// recurse through the logger that is publishing the entry.
type LogJournal struct {
	mu       sync.Mutex
	dir      string
	current  string
	previous string

	file     *os.File
	bytes    int64
	maxBytes int64
	prev     []LogEntry
	closed   bool
}

// OpenLogJournal rotates the current session file to previous and reads the
// previous entry list. A missing/empty current file leaves the existing
// previous file intact. The returned journal is ready for Append.
func OpenLogJournal(dir string, maxBytes int64) (*LogJournal, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, fmt.Errorf("log journal directory is empty")
	}
	if maxBytes <= 0 {
		maxBytes = DefaultLogJournalMaxBytes
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create log history directory: %w", err)
	}
	j := &LogJournal{
		dir:      dir,
		current:  filepath.Join(dir, logJournalCurrentName),
		previous: filepath.Join(dir, logJournalPreviousName),
		maxBytes: maxBytes,
	}
	if st, err := os.Stat(j.current); err == nil && st.Size() > 0 {
		// Windows does not rename over an existing target. Remove previous
		// first; if this fails, let the caller decide whether persistence is
		// unavailable instead of silently losing the old file.
		if err := os.Remove(j.previous); err != nil && !os.IsNotExist(err) {
			return nil, fmt.Errorf("remove old previous log history: %w", err)
		}
		if err := os.Rename(j.current, j.previous); err != nil {
			return nil, fmt.Errorf("rotate current log history: %w", err)
		}
	}
	j.prev = readLogJournalEntries(j.previous)
	f, err := os.OpenFile(j.current, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open current log history: %w", err)
	}
	j.file = f
	if st, err := f.Stat(); err == nil {
		j.bytes = st.Size()
	}
	return j, nil
}

// PreviousEntries returns at most limit entries in oldest→newest order.
// Entries are read once during OpenLogJournal; the returned slice is a copy.
func (j *LogJournal) PreviousEntries(limit int) []LogEntry {
	if j == nil {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return copyLogEntriesTail(j.prev, limit)
}

// Append persists one raw entry. It is safe to call concurrently; failures are
// ignored so a full/read-only data volume cannot block the live log broker.
func (j *LogJournal) Append(entry LogEntry) {
	if j == nil {
		return
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return
	}
	line = append(line, '\n')
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed || j.file == nil {
		return
	}
	n, err := j.file.Write(line)
	if err != nil {
		return
	}
	j.bytes += int64(n)
	if j.bytes >= j.maxBytes {
		j.rotateLocked()
	}
}

// rotateLocked keeps the newest current segment as previous and starts a fresh
// current file. It is called with j.mu held.
func (j *LogJournal) rotateLocked() {
	_ = j.file.Close()
	if err := os.Remove(j.previous); err != nil && !os.IsNotExist(err) {
		// Keep the current file open/usable if old-file cleanup failed only if
		// it is still there; re-open current append so logging can continue.
		if f, openErr := os.OpenFile(j.current, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); openErr == nil {
			j.file = f
		}
		return
	}
	if err := os.Rename(j.current, j.previous); err != nil {
		if f, openErr := os.OpenFile(j.current, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); openErr == nil {
			j.file = f
		}
		return
	}
	f, err := os.OpenFile(j.current, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		j.file = nil
		return
	}
	j.file = f
	j.bytes = 0
}

// Close flushes and closes the current file. It is idempotent.
func (j *LogJournal) Close() error {
	if j == nil {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return nil
	}
	j.closed = true
	if j.file == nil {
		return nil
	}
	err := j.file.Close()
	j.file = nil
	return err
}

// readLogJournalEntries reads a JSONL file, skipping a torn final line. The
// journal is bounded, so reading the whole segment is acceptable and avoids
// platform-specific reverse-file scanning.
func readLogJournalEntries(path string) []LogEntry {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []LogEntry
	sc := bufio.NewScanner(f)
	// A log entry can contain a long message/fields; keep the scanner generous.
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var e LogEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}
		out = append(out, e)
	}
	return out
}

func copyLogEntriesTail(entries []LogEntry, limit int) []LogEntry {
	if len(entries) == 0 {
		return nil
	}
	if limit > 0 && len(entries) > limit {
		entries = entries[len(entries)-limit:]
	}
	out := make([]LogEntry, len(entries))
	copy(out, entries)
	return out
}
