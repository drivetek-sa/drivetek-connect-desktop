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
	// logsInTail is set when logsFilePos is inside an over-long line whose
	// start was already shown: the rest of it is dropped, not parsed as an
	// entry of its own.
	logsInTail bool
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
	logsFilePos, logsSize, logsInTail = 0, 0, false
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
	consumed, inTail, _ := scanLogLines(io.LimitReader(file, logsSize), false, func(line string) {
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
	logsFilePos, logsInTail = consumed, inTail
}

// maxLogLineLen is the most of one log line kept for display; the rest of a
// longer line is skipped.
const maxLogLineLen = 16 << 10

// scanLogLines calls emit with each complete line in r, cut to maxLogLineLen
// (not counting its newline) and cleaned for display (see cleanLogLine), and
// returns how many bytes it consumed. Unlike bufio.Scanner, a long line
// doesn't stop it. A last line without its newline isn't consumed, so the
// next read sees it whole, unless it is already longer than maxLogLineLen:
// then its start is emitted and consumed, and inTail reports that r ended
// inside that line. Pass inTail as tail to the next call, which then drops
// the rest of the line (a continuation, not an entry of its own).
func scanLogLines(r io.Reader, tail bool, emit func(string)) (consumed int64, inTail bool, err error) {
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		var line []byte
		var n int64
		long := false
		for {
			chunk, err := br.ReadSlice('\n')
			n += int64(len(chunk))
			if err == nil {
				chunk = chunk[:len(chunk)-1] // the newline doesn't count
			}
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
					if !tail {
						emit(cleanLogLine(line, true))
					}
					return consumed, true, nil
				}
				return consumed, tail, nil
			case err != nil:
				return consumed, tail, err
			}
			break
		}
		consumed += n
		if !tail {
			emit(cleanLogLine(line, long))
		}
		tail = false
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
		logsFilePos, logsInTail = 0, false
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
	consumed, inTail, _ := scanLogLines(io.LimitReader(file, currentSize-logsFilePos), logsInTail, func(line string) {
		if p := parseLogLine(line); p != nil {
			newLines = append(newLines, *p)
		}
	})
	logsFilePos += consumed
	logsInTail = inTail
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
