package drop

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// SettleMs is how long a file must be unchanged before it is collected
	// when the server's upload list can't be used.
	SettleMs = 30_000
	// BusyStaleMs is the age past which the upload list is not trusted.
	BusyStaleMs = 30_000
	// busyMarginMs: a file last written this close to the list's time may
	// still be closing.
	busyMarginMs = 500
	// StallTimeout ends a download that receives nothing for this long.
	StallTimeout = 2 * time.Minute
	// hashTimeout bounds ?hash: the server reads the whole file first.
	hashTimeout = 15 * time.Minute
	// DefaultMaxSize is the largest file Collect downloads when
	// Client.MaxSize is 0.
	DefaultMaxSize = 4 << 30
	// diskReserve is the space left free on the receiving disk: a file that
	// would leave less is not downloaded.
	diskReserve = 64 << 20
)

// ErrTooLarge is a file over the size limit; it is left on the server.
var ErrTooLarge = errors.New("larger than the size limit; left on the server")

// ErrNoSpace is a file the receiving disk has no room for.
var ErrNoSpace = errors.New("not enough free disk space; left on the server")

// ErrSizeMismatch is a download longer than the size the server listed.
var ErrSizeMismatch = errors.New("download is larger than the server listed; left on the server")

// ErrStalled is a download that received nothing for StallTimeout.
var ErrStalled = errors.New("download stalled")

// IsNetworkError reports whether err is the connection failing rather than the
// file or the server's answer about it: the request couldn't be sent or its
// answer read (*url.Error, net.Error, a body cut short), a download stalled,
// or a deadline passed. Such a failure says nothing about the file, so it
// doesn't count toward putting it on hold. A redirect CheckRedirect refused
// arrives as a *url.Error too, but it is the server's answer, not the
// connection, so it isn't one.
func IsNetworkError(err error) bool {
	var urlErr *url.Error
	var netErr net.Error
	var redirectErr *RedirectError
	if errors.As(err, &redirectErr) {
		return false
	}
	return errors.As(err, &urlErr) || errors.As(err, &netErr) ||
		errors.Is(err, ErrStalled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET)
}

// FileError is the failure of one file in a Collect.
type FileError struct {
	Entry Entry
	Err   error
}

// Error shows the name as SafeFileName makes it (at most 200 bytes, no control
// or bidi characters) and quotes it, and cuts the cause short, since both come
// from the server: a crafted name can't forge log lines, and a huge one can't
// flood the log (the cause of a failed request repeats the name in its URL).
func (e *FileError) Error() string {
	return fmt.Sprintf("%q: %s", SafeFileName(e.Entry.Name), ShortError(e.Err, maxCauseLen))
}

// maxCauseLen bounds the cause in a FileError's message.
const maxCauseLen = 300

// ShortError is err's message with control characters replaced and cut to
// about max bytes, for logs and notifications that show text from the server.
func ShortError(err error, max int) string {
	if err == nil {
		return ""
	}
	s := strings.Map(func(r rune) rune {
		if r < 0x20 || r >= 0x7F && r <= 0x9F || spoofingFormatChar(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(err.Error(), "�"))
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !isRuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

func (e *FileError) Unwrap() error { return e.Err }

// FileErrors returns the per-file failures in an error from Collect.
func FileErrors(err error) []*FileError {
	var out []*FileError
	var walk func(error)
	walk = func(err error) {
		if fe, ok := err.(*FileError); ok {
			out = append(out, fe)
			return
		}
		if j, ok := err.(interface{ Unwrap() []error }); ok {
			for _, e := range j.Unwrap() {
				walk(e)
			}
		}
	}
	walk(err)
	return out
}

func (c *Client) logf(format string, args ...any) {
	if c.Logf != nil {
		c.Logf(format, args...)
	}
}

// maxSize is the largest file this client downloads.
func (c *Client) maxSize() int64 {
	if c.MaxSize > 0 {
		return c.MaxSize
	}
	return DefaultMaxSize
}

// Ready reports whether a file listed in inbox is completely uploaded. The
// server rewrites its upload list every second; a file it doesn't list as
// open, last written before the list's time, is complete. Without a fresh
// list, a file counts as complete once nobody has written to it for SettleMs.
// nowMs is the server's time (Client.ServerNow), as mtimes are.
func Ready(e Entry, inbox string, busy *Busy, nowMs int64) bool {
	if busy != nil && nowMs-busy.TimeMs < BusyStaleMs {
		return !busy.Open[inbox+"/"+e.Name] && e.Mtime < busy.TimeMs-busyMarginMs
	}
	return nowMs-e.Mtime >= SettleMs
}

// Arrival is a file collected from the inbox.
type Arrival struct {
	Name string `json:"name"`
	Path string `json:"path"`
	// Time is when it arrived, in seconds since the epoch.
	Time int64 `json:"time"`
	// Undeleted is set when the file was saved but the server copy could not
	// be deleted; Entry identifies it, so the caller can skip it next time
	// instead of downloading it again.
	Undeleted bool  `json:"-"`
	Entry     Entry `json:"-"`
}

// Key identifies a listed file by name, size and last write, for skip lists.
func (e Entry) Key() string { return fmt.Sprintf("%s|%d|%d", e.Name, e.Size, e.Mtime) }

// Collect moves the complete files waiting in inbox into dir: each is
// downloaded to a hidden temporary file, checked against the server's SHA-256,
// synced to disk, linked to a free name in dir (never overwriting) and then
// deleted from the server. A file that fails stays on the server for the next
// round; its error is returned along with what did arrive. skip, when not nil,
// leaves out files it returns true for.
func (c *Client) Collect(ctx context.Context, inbox, dir string, skip func(Entry) bool) ([]Arrival, error) {
	files, err := c.Files(ctx, inbox)
	if err != nil || len(files) == 0 {
		return nil, err
	}
	busy, berr := c.Busy(ctx)
	if berr != nil {
		busy = nil
	}
	nowMs := c.ServerNow().UnixMilli()
	return c.collect(ctx, inbox, dir, files, skip, func(e Entry) bool { return Ready(e, inbox, busy, nowMs) })
}

// CollectReady is Collect for the files a Wait reported ready: those are
// complete, so they are collected without the upload list or its margin.
func (c *Client) CollectReady(ctx context.Context, inbox, dir string, ready []string, skip func(Entry) bool) ([]Arrival, error) {
	if len(ready) == 0 {
		return nil, nil
	}
	files, err := c.Files(ctx, inbox)
	if err != nil || len(files) == 0 {
		return nil, err
	}
	names := make(map[string]bool, len(ready))
	for _, n := range ready {
		names[n] = true
	}
	return c.collect(ctx, inbox, dir, files, skip, func(e Entry) bool { return names[e.Name] })
}

func (c *Client) collect(ctx context.Context, inbox, dir string, files []Entry, skip, ready func(Entry) bool) ([]Arrival, error) {
	var got []Arrival
	var errs []error
	for _, e := range files {
		if (skip != nil && skip(e)) || !ready(e) {
			continue
		}
		path, err := c.collectOne(ctx, inbox, e, dir)
		if path != "" {
			got = append(got, Arrival{Name: filepath.Base(path), Path: path, Time: time.Now().Unix(),
				Undeleted: err != nil, Entry: e})
		}
		if err != nil {
			errs = append(errs, &FileError{Entry: e, Err: err})
		}
	}
	return got, errors.Join(errs...)
}

// ErrHashMismatch is a download whose contents differ from the server's hash.
var ErrHashMismatch = errors.New("download does not match the server's SHA-256; left on the server")

// ErrNotDeleted wraps the error of a server delete after the file was saved.
var ErrNotDeleted = errors.New("saved, but the server copy could not be deleted")

// collectOne saves one file and returns where. A non-empty path with an
// error means it was saved but not deleted from the server. A file over the
// size limit, or larger than the disk's free space, is not downloaded; a
// download is cut off once it passes the listed size.
func (c *Client) collectOne(ctx context.Context, inbox string, e Entry, dir string) (string, error) {
	name := e.Name
	limit := c.maxSize()
	if e.Size > limit {
		return "", fmt.Errorf("%w (%d bytes, limit %d)", ErrTooLarge, e.Size, limit)
	}
	limit = e.Size
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if free, err := freeSpace(dir); err == nil && uint64(e.Size)+diskReserve > free {
		return "", fmt.Errorf("%w (%d bytes, %d free)", ErrNoSpace, e.Size, free)
	}

	// The server reads the whole file to answer ?hash, so ask while the
	// download runs instead of before it: a large file arrives in about the
	// time of the slower of the two, not both.
	hctx, hcancel := context.WithTimeout(ctx, hashTimeout)
	defer hcancel()
	type hashResult struct {
		sum string
		err error
	}
	hashed := make(chan hashResult, 1)
	go func() {
		sum, err := c.Hash(hctx, inbox, name)
		hashed <- hashResult{sum, err}
	}()

	safe := SafeFileName(name)
	tmp, err := os.CreateTemp(dir, "."+truncateName(safe, 100)+".*.drop")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	keep := false
	defer func() {
		if !keep {
			tmp.Close()
			os.Remove(tmpPath)
		}
	}()

	dctx, dcancel := context.WithCancel(ctx)
	defer dcancel()
	resp, cancel, err := c.do(dctx, http.MethodGet, c.URL(inbox, name), nil, 0, nil, false)
	if err != nil {
		return "", err
	}
	if resp.ContentLength > limit {
		resp.Body.Close()
		cancel()
		return "", fmt.Errorf("%w (%d bytes, listed %d)", ErrSizeMismatch, resp.ContentLength, e.Size)
	}
	h := sha256.New()
	// One byte past the limit tells a longer body from one of exactly limit.
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(stallReader(resp.Body, StallTimeout, dcancel), limit+1))
	resp.Body.Close()
	cancel()
	if err == nil && n > limit {
		return "", fmt.Errorf("%w (listed %d)", ErrSizeMismatch, e.Size)
	}
	if err != nil {
		if dctx.Err() != nil && ctx.Err() == nil {
			err = fmt.Errorf("%w for %v", ErrStalled, StallTimeout)
		}
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	want := <-hashed
	if want.err != nil {
		return "", want.err
	}
	if hex.EncodeToString(h.Sum(nil)) != want.sum {
		return "", ErrHashMismatch
	}
	// The Mark of the Web goes on before the file appears under its name, and
	// the link or rename keeps it. Windows only; a volume without alternate
	// data streams can't hold it, which doesn't stop the receive.
	if err := markFromInternet(tmpPath, c.URL(inbox, name)); err != nil {
		c.logf("Drop: marking %q as downloaded from the internet: %v", safe, err)
	}
	target, err := renameFree(tmpPath, dir, safe)
	if err != nil {
		return "", err
	}
	keep = true
	syncDir(dir)
	// Only now, with the file safely on disk, the server copy goes.
	if err := c.Delete(ctx, inbox, name); err != nil && !IsNotFound(err) {
		// A 404: another receiver took it first.
		return target, fmt.Errorf("%w: %v", ErrNotDeleted, err)
	}
	return target, nil
}

// stallReader cancels the request when nothing arrives for d.
func stallReader(r io.Reader, d time.Duration, cancel context.CancelFunc) io.Reader {
	t := time.AfterFunc(d, cancel)
	return readerFunc(func(p []byte) (int, error) {
		n, err := r.Read(p)
		if n > 0 {
			t.Reset(d)
		}
		if err != nil {
			t.Stop()
		}
		return n, err
	})
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// syncDir flushes a folder's entries, so a new name survives a crash. Not
// every system can (Windows can't open folders this way); that is ignored.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
}

// renameFree moves tmp to the first free name in dir. os.Link fails when the
// target exists, so two receivers can't take the same name; where hard links
// aren't supported it falls back to renameNoReplace, which also never
// replaces an existing file.
func renameFree(tmp, dir, name string) (string, error) {
	var target string
	_, err := FreeName(name, func(candidate string) (bool, error) {
		target = filepath.Join(dir, candidate)
		if err := os.Link(tmp, target); err == nil {
			return false, nil
		} else if errors.Is(err, os.ErrExist) {
			return true, nil
		}
		if err := renameNoReplace(tmp, target); err != nil {
			if errors.Is(err, os.ErrExist) {
				return true, nil
			}
			return false, err
		}
		return false, nil
	})
	if err != nil {
		return "", err
	}
	os.Remove(tmp) // gone already after a rename
	return target, nil
}

// renameReserved is renameNoReplace for file systems that can't refuse an
// existing target themselves: it first takes the name by creating an empty
// file there with O_EXCL, which fails if the name exists, then renames onto
// that file of its own. Another receiver's O_EXCL fails meanwhile, so no one
// else's file is replaced.
func renameReserved(from, to string) error {
	f, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	f.Close()
	if err := os.Rename(from, to); err != nil {
		os.Remove(to)
		return err
	}
	return nil
}

// windowsReserved are names Windows refuses for a file, with any extension.
var windowsReserved = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true, "COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true, "LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
	// Windows also takes the superscript digits ¹²³ as device numbers.
	"COM\u00B9": true, "COM\u00B2": true, "COM\u00B3": true,
	"LPT\u00B9": true, "LPT\u00B2": true, "LPT\u00B3": true,
	"CONIN$": true, "CONOUT$": true,
}

// SafeFileName makes a name received from the server safe to create in a
// folder on any system: no path separators, no leading dots or spaces,
// nothing Windows refuses, and short enough to leave room for " (N)".
// Control and invisible characters (bidi overrides such as U+202E,
// zero-width characters, U+FEFF, invisible combining marks) become '_', so
// a name can't pass off "evil\u202Etxt.exe" as a text file or hide
// characters in a log line, and blank-looking characters count as spaces.
// The England, Scotland and Wales flags, the only emoji written with tag
// characters, are kept.
func SafeFileName(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	for i := 0; i < len(name); {
		if n := subdivisionFlagLen(name[i:]); n > 0 {
			b.WriteString(name[i : i+n])
			i += n
			continue
		}
		r, size := utf8.DecodeRuneInString(name[i:])
		i += size
		switch {
		case r == utf8.RuneError && size == 1:
			b.WriteRune('_')
		case r < 0x20, r >= 0x7F && r <= 0x9F, strings.ContainsRune(`/\:*?"<>|`, r),
			unicode.In(r, unicode.Zl, unicode.Zp), spoofingFormatChar(r), invisibleMark(r):
			b.WriteRune('_')
		case r == 0x2800:
			// The Braille blank looks like a space; padding with it could
			// push an extension out of sight like spaces.
			b.WriteRune(' ')
		default:
			b.WriteRune(r)
		}
	}
	name = b.String()
	name = collapseSpaces(name)
	// Dots and spaces both, in any order: ". notes.txt" would otherwise
	// keep a leading space.
	name = strings.TrimLeftFunc(strings.TrimSpace(name), func(r rune) bool { return r == '.' || unicode.IsSpace(r) })
	// Trimmed again after the cut, which can leave a trailing dot or space
	// (Windows drops those, so the file would get another name than shown).
	name = strings.TrimRight(truncateName(strings.TrimRight(name, ". "), 200), ". ")
	if name == "" {
		return "file"
	}
	// Checked after the cut too: cutting "CON    x.txt" can leave "CON    .txt".
	stem := name
	if i := strings.IndexByte(stem, '.'); i >= 0 {
		stem = stem[:i]
	}
	if windowsReserved[strings.ToUpper(strings.TrimSpace(stem))] {
		name = strings.TrimRight(truncateName("_"+name, 200), ". ")
	}
	return name
}

// spoofingFormatChar reports whether r is an invisible character that can
// disguise a name: every format character (Unicode category Cf: the bidi
// embeddings, overrides and isolates, which can show "invoice\u202Efdp.exe"
// as "invoiceexe.pdf", the zero-width space, word joiner, BOM, soft hyphen
// and tag characters U+E0000-U+E007F among them) and the blank Hangul
// fillers U+115F, U+1160, U+3164 and U+FFA0. The zero-width joiner and
// non-joiner (emoji sequences, Persian) and the LRM, RLM and ALM marks common
// in Arabic text are kept: they can't reorder a name.
func spoofingFormatChar(r rune) bool {
	switch r {
	case 0x200C, 0x200D, 0x200E, 0x200F, 0x061C:
		return false
	case 0x115F, 0x1160, 0x3164, 0xFFA0:
		return true
	}
	return r >= 0xE0000 && r <= 0xE007F || unicode.Is(unicode.Cf, r)
}

// invisibleMark reports whether r is a combining mark that Unicode makes
// default-ignorable, so it shows as nothing: the combining grapheme joiner
// U+034F, the Khmer inherent vowels U+17B4 and U+17B5 and the Mongolian
// free variation selectors U+180B-U+180F.
func invisibleMark(r rune) bool {
	return r == 0x034F || r == 0x17B4 || r == 0x17B5 || r >= 0x180B && r <= 0x180F
}

// subdivisionFlags are the tag letters of the flag emoji written with tag
// characters: England, Scotland and Wales.
var subdivisionFlags = map[string]bool{"gbeng": true, "gbsct": true, "gbwls": true}

// subdivisionFlagLen returns the length in bytes of the England, Scotland
// or Wales flag at the start of s (U+1F3F4, the tag letters, then the
// cancel tag U+E007F), or 0 when s doesn't start with one.
func subdivisionFlagLen(s string) int {
	r, size := utf8.DecodeRuneInString(s)
	if r != 0x1F3F4 {
		return 0
	}
	var letters strings.Builder
	for i := size; i < len(s) && letters.Len() <= 5; {
		r, n := utf8.DecodeRuneInString(s[i:])
		i += n
		switch {
		case r == 0xE007F:
			if subdivisionFlags[letters.String()] {
				return i
			}
			return 0
		case r >= 0xE0061 && r <= 0xE007A: // tag a-z
			letters.WriteRune(r - 0xE0000)
		default:
			return 0
		}
	}
	return 0
}

// collapseSpaces replaces each run of two or more whitespace characters in s
// with one space, so a name can't push its real extension out of sight
// ("report.pdf<many spaces>.exe").
func collapseSpaces(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	var first rune
	run := 0
	flush := func() {
		switch {
		case run == 1:
			b.WriteRune(first)
		case run > 1:
			b.WriteByte(' ')
		}
		run = 0
	}
	for _, r := range s {
		if unicode.IsSpace(r) {
			if run == 0 {
				first = r
			}
			run++
			continue
		}
		flush()
		b.WriteRune(r)
	}
	flush()
	return b.String()
}

// truncateName shortens name to at most max bytes, keeping its extension and
// whole UTF-8 characters.
func truncateName(name string, max int) string {
	if len(name) <= max {
		return name
	}
	ext := filepath.Ext(name)
	if len(ext) > max/2 {
		ext = ""
	}
	stem := name[:len(name)-len(ext)]
	cut := max - len(ext)
	for cut > 0 && cut < len(stem) && !isRuneStart(stem[cut]) {
		cut--
	}
	return stem[:cut] + ext
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }
