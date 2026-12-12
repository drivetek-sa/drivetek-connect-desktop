package drop

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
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
)

// Ready reports whether a file listed in inbox is completely uploaded. The
// server rewrites its upload list every second; a file it doesn't list as
// open, last written before the list's time, is complete. Without a fresh
// list, a file counts as complete once nobody has written to it for SettleMs.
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
}

// Collect moves the complete files waiting in inbox into dir: each is
// downloaded to a hidden temporary file, checked against the server's SHA-256,
// renamed to a free name in dir (never overwriting) and then deleted from the
// server. A file that fails stays on the server for the next round; its error
// is returned along with what did arrive.
func (c *Client) Collect(ctx context.Context, inbox, dir string, now time.Time) ([]Arrival, error) {
	return c.collect(ctx, inbox, dir, now, nil)
}

// collect is Collect limited to the files only accepts (all when nil).
func (c *Client) collect(ctx context.Context, inbox, dir string, now time.Time, only func(Entry) bool) ([]Arrival, error) {
	files, err := c.Files(ctx, inbox)
	if err != nil || len(files) == 0 {
		return nil, err
	}
	busy, berr := c.Busy(ctx)
	if berr != nil {
		busy = nil
	}
	nowMs := now.UnixMilli()
	var got []Arrival
	var errs []error
	for _, e := range files {
		if (only != nil && !only(e)) || !Ready(e, inbox, busy, nowMs) {
			continue
		}
		path, err := c.collectOne(ctx, inbox, e.Name, dir)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", e.Name, err))
			continue
		}
		got = append(got, Arrival{Name: filepath.Base(path), Path: path, Time: now.Unix()})
	}
	return got, errors.Join(errs...)
}

// ErrHashMismatch is a download whose contents differ from the server's hash.
var ErrHashMismatch = errors.New("download does not match the server's SHA-256; left on the server")

func (c *Client) collectOne(ctx context.Context, inbox, name, dir string) (string, error) {
	want, err := c.Hash(ctx, inbox, name)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	safe := SafeFileName(name)
	tmp, err := os.CreateTemp(dir, "."+safe+".*.drop")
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

	resp, cancel, err := c.do(ctx, http.MethodGet, c.URL(inbox, name), nil, 0, nil, false)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(tmp, h), resp.Body)
	resp.Body.Close()
	cancel()
	if err != nil {
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if hex.EncodeToString(h.Sum(nil)) != want {
		return "", ErrHashMismatch
	}
	target, err := renameFree(tmpPath, dir, safe)
	if err != nil {
		return "", err
	}
	keep = true
	if err := c.Delete(ctx, inbox, name); err != nil && !IsNotFound(err) {
		// The file is saved; another receiver may have deleted it first, and a
		// copy left behind is collected again, so this is not worth failing on.
		return target, nil
	}
	return target, nil
}

// renameFree moves tmp to the first free name in dir. os.Link fails when the
// target exists, so two receivers can't take the same name; where hard links
// aren't supported it falls back to a checked rename.
func renameFree(tmp, dir, name string) (string, error) {
	var target string
	_, err := FreeName(name, func(candidate string) (bool, error) {
		target = filepath.Join(dir, candidate)
		if err := os.Link(tmp, target); err == nil {
			return false, nil
		} else if errors.Is(err, os.ErrExist) {
			return true, nil
		}
		if _, err := os.Lstat(target); err == nil {
			return true, nil
		}
		if err := os.Rename(tmp, target); err != nil {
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

// SafeFileName makes a name received from the server safe to create in a
// folder: no path separators, no leading dots, nothing Windows refuses.
func SafeFileName(name string) string {
	name = strings.Map(func(r rune) rune {
		switch {
		case r < 0x20, strings.ContainsRune(`/\:*?"<>|`, r):
			return '_'
		}
		return r
	}, name)
	name = strings.TrimLeft(strings.TrimSpace(name), ".")
	name = strings.TrimRight(name, ". ")
	if name == "" {
		return "file"
	}
	return name
}
