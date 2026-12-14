package ui

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fosrl/newt/logger"
	"github.com/t1nk333r/drivetek-connect-desktop/config"
)

const (
	maxLogLinesDisplayed = 10000
	maxInitialLogLines   = 1000
)

// LogEntry is a log line as sent to the Logs tab. Seq increases with every
// line read, so the frontend can drop appends it already has.
type LogEntry struct {
	Seq   uint64 `json:"seq"`
	Stamp string `json:"stamp"`
	Level string `json:"level"`
	Line  string `json:"line"`
}

// LogsSnapshot replaces everything shown in the Logs tab.
type LogsSnapshot struct {
	Entries []LogEntry `json:"entries"`
}

type logEntryItem struct {
	seq  uint64
	line LogLine
}

var (
	logsMu      sync.Mutex
	logsQuit    chan struct{}
	logsItems   []logEntryItem
	logsSeq     uint64
	logsFilePos int64
	logsSize    int64
)

// logFilePath is the log the Logs tab shows: the one the manager service and
// tunnels write, where connection problems show up.
func logFilePath() string {
	return filepath.Join(config.DaemonLogDir(), config.LogFileName)
}

func toLogEntry(it logEntryItem) LogEntry {
	return LogEntry{Seq: it.seq, Stamp: it.line.Stamp.Format(logStampFormat), Level: it.line.Level, Line: it.line.Line}
}

// logsSnapshotLocked must be called with logsMu held.
func logsSnapshotLocked() LogsSnapshot {
	entries := make([]LogEntry, len(logsItems))
	for i, it := range logsItems {
		entries[i] = toLogEntry(it)
	}
	return LogsSnapshot{Entries: entries}
}

func currentLogsSnapshot() LogsSnapshot {
	logsMu.Lock()
	defer logsMu.Unlock()
	return logsSnapshotLocked()
}

// appendLogLinesLocked must be called with logsMu held.
func appendLogLinesLocked(lines []LogLine) []LogEntry {
	added := make([]LogEntry, 0, len(lines))
	for _, l := range lines {
		logsSeq++
		it := logEntryItem{seq: logsSeq, line: l}
		logsItems = append(logsItems, it)
		added = append(added, toLogEntry(it))
	}
	if len(logsItems) > maxLogLinesDisplayed {
		logsItems = logsItems[len(logsItems)-maxLogLinesDisplayed:]
	}
	return added
}

// startLogTail loads the last lines of the log file and tails it once a second.
func startLogTail() {
	logsMu.Lock()
	if logsQuit != nil {
		logsMu.Unlock()
		return
	}
	logsQuit = make(chan struct{})
	quit := logsQuit
	logsItems = nil
	logsFilePos, logsSize = 0, 0
	loadInitialLogsLocked()
	snapshot := logsSnapshotLocked()
	logsMu.Unlock()

	app.Event.Emit(eventLogsReset, snapshot)

	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-quit:
				return
			case <-ticker.C:
				readNewLogLines(quit)
			}
		}
	}()
}

func stopLogTail() {
	logsMu.Lock()
	defer logsMu.Unlock()
	if logsQuit != nil {
		close(logsQuit)
		logsQuit = nil
	}
}

func loadInitialLogsLocked() {
	file, err := os.Open(logFilePath())
	if err != nil {
		// The file may not exist yet.
		return
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return
	}
	logsSize = info.Size()

	lines := make([]string, 0, maxInitialLogLines)
	consumed, _ := scanLogLines(io.LimitReader(file, logsSize), func(line string) {
		lines = append(lines, line)
		if len(lines) > maxInitialLogLines {
			lines = lines[1:]
		}
	})

	parsed := make([]LogLine, 0, len(lines))
	for _, line := range lines {
		if p := parseLogLine(line); p != nil {
			parsed = append(parsed, *p)
		}
	}
	appendLogLinesLocked(parsed)
	logsFilePos = consumed
}

// maxLogLineLen is the most of one log line kept for display; the rest of a
// longer line is skipped.
const maxLogLineLen = 16 << 10

// scanLogLines calls emit with each complete line in r, cut to maxLogLineLen
// and cleaned for display (see cleanLogLine), and returns how many bytes it
// consumed. Unlike bufio.Scanner, a long line doesn't stop it. A last line
// without its newline isn't consumed, so the next read sees it whole, unless
// it is already longer than maxLogLineLen.
func scanLogLines(r io.Reader, emit func(string)) (int64, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	var consumed int64
	for {
		var line []byte
		var n int64
		long := false
		for {
			chunk, err := br.ReadSlice('\n')
			n += int64(len(chunk))
			if room := maxLogLineLen - len(line); room > 0 {
				if len(chunk) > room {
					chunk, long = chunk[:room], true
				}
				line = append(line, chunk...)
			} else if len(chunk) > 0 {
				long = true
			}
			switch {
			case err == bufio.ErrBufferFull:
				continue
			case err == io.EOF:
				if n > maxLogLineLen {
					consumed += n
					emit(cleanLogLine(line, true))
				}
				return consumed, nil
			case err != nil:
				return consumed, err
			}
			break
		}
		consumed += n
		emit(cleanLogLine(line, long))
	}
}

// cleanLogLine makes a log line safe to show: no line ending, CR or other
// control characters (a tab becomes a space), no bidi overrides, valid UTF-8,
// and "…" where it was cut.
func cleanLogLine(b []byte, cut bool) string {
	s := strings.ToValidUTF8(string(b), "�")
	if cut {
		// The cut may have split a character; ToValidUTF8 marked it.
		s = strings.TrimSuffix(s, "�")
	}
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\t':
			return ' '
		case r < 0x20, r >= 0x7F && r <= 0x9F, r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069:
			return -1
		}
		return r
	}, s)
	if cut {
		s += "…"
	}
	return s
}

func readNewLogLines(quit chan struct{}) {
	file, err := os.Open(logFilePath())
	if err != nil {
		return
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return
	}
	currentSize := info.Size()

	logsMu.Lock()
	defer logsMu.Unlock()
	if logsQuit != quit {
		return
	}

	rotated := false
	if currentSize < logsSize {
		// The file was rotated; start over.
		logsFilePos = 0
		logsItems = nil
		rotated = true
	}
	if currentSize <= logsFilePos {
		logsSize = currentSize
		if rotated {
			app.Event.Emit(eventLogsReset, logsSnapshotLocked())
		}
		return
	}

	if _, err := file.Seek(logsFilePos, 0); err != nil {
		return
	}
	var newLines []LogLine
	// Only up to the size checked above, and the position moves only past
	// what was read: a line still being written is read next time.
	consumed, _ := scanLogLines(io.LimitReader(file, currentSize-logsFilePos), func(line string) {
		if p := parseLogLine(line); p != nil {
			newLines = append(newLines, *p)
		}
	})
	logsFilePos += consumed
	logsSize = currentSize

	added := appendLogLinesLocked(newLines)
	if rotated {
		app.Event.Emit(eventLogsReset, logsSnapshotLocked())
	} else if len(added) > 0 {
		app.Event.Emit(eventLogsAppend, LogsSnapshot{Entries: added})
	}
}

func clearLogs() {
	logsMu.Lock()
	logsItems = nil
	snapshot := logsSnapshotLocked()
	logsMu.Unlock()
	app.Event.Emit(eventLogsReset, snapshot)
}

// formatLogLines formats the lines with the given sequence numbers for the clipboard or a file.
func formatLogLines(seqs []uint64) string {
	want := make(map[uint64]bool, len(seqs))
	for _, s := range seqs {
		want[s] = true
	}
	var b strings.Builder
	logsMu.Lock()
	defer logsMu.Unlock()
	for _, it := range logsItems {
		if seqs == nil || want[it.seq] {
			b.WriteString(it.line.String())
		}
	}
	return b.String()
}

func copyLogLines(seqs []uint64) {
	if len(seqs) == 0 {
		return
	}
	app.Clipboard.SetText(formatLogLines(seqs))
}

// exportLogs asks for a file and writes all displayed log lines to it.
func exportLogs() {
	owner := settingsWindowOrNil()
	d := app.Dialog.SaveFile().
		SetFilename(fmt.Sprintf("drivetek-connect-log-%s.txt", time.Now().Format("2006-01-02T150405"))).
		SetMessage("Export log to file").
		AddFilter("Text Files (*.txt)", "*.txt").
		AddFilter("All Files (*.*)", "*.*")
	if owner != nil {
		d.AttachToWindow(owner)
	}
	path, err := d.PromptForSingleSelection()
	if err != nil || path == "" {
		return
	}
	if filepath.Ext(path) == "" {
		path += ".txt"
	}

	if _, err := os.Stat(path); err == nil {
		if !confirm(owner, "File Exists",
			fmt.Sprintf("The file %s already exists. Do you want to overwrite it?", filepath.Base(path)), false) {
			return
		}
	}

	if err := os.WriteFile(path, []byte(formatLogLines(nil)), 0o644); err != nil {
		logger.Error("Failed to write log file: %v", err)
		showError(owner, "Save Failed", fmt.Sprintf("Failed to write file: %v", err))
		return
	}
	showInfo(owner, "Save Successful", fmt.Sprintf("Log saved to %s", path))
}
