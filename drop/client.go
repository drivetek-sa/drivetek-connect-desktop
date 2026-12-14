// Package drop talks to a Drop server: dufs serving one inbox folder per
// device, published as an org's private resource named "drop". It is
// a Taildrop stand-in: a device sends a file to another device's inbox, and
// each device collects its own inbox. The protocol matches the pgdrop command
// line tool (the homelab repo's Drop server), so the two interoperate:
//
//   - list: GET /<inbox>/?json (dufs JSON); the inboxes are the folders of /.
//   - send: never overwrite. Pick a free name ("name (2).ext" on a clash,
//     checked with HEAD), PUT /<inbox>/.<name>.part, then MOVE it to the name.
//   - receive: see Collect.
//
// The server has no login of its own: only connected clients of the org reach it.
package drop

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Entry is one item of a dufs folder listing.
type Entry struct {
	Name     string `json:"name"`
	PathType string `json:"path_type"`
	// Mtime is the last write, in milliseconds since the epoch.
	Mtime int64 `json:"mtime"`
	Size  int64 `json:"size"`
}

// IsFile reports whether the entry is a file (dufs also lists folders and,
// with symlinks, SymlinkFile).
func (e Entry) IsFile() bool { return e.PathType == "File" || e.PathType == "SymlinkFile" }

// IsDir reports whether the entry is a folder.
func (e Entry) IsDir() bool { return e.PathType == "Dir" || e.PathType == "SymlinkDir" }

// Client is a Drop server at Base, e.g. https://drop.example.com.
type Client struct {
	Base string
	// HTTP sends the requests; nil uses a client without a total timeout,
	// since sends and downloads may take long, that follows redirects only
	// within the server (give your own client CheckRedirect for that). Short
	// requests get their own deadline from requestTimeout.
	HTTP *http.Client
	// MaxSize is the largest file Collect downloads; 0 is DefaultMaxSize.
	MaxSize int64
	// Logf, when set, gets problems that don't fail a request.
	Logf func(format string, args ...any)

	// The server's clock as of its last response (its Date header) and when
	// that response arrived here, for ServerNow.
	clockMu    sync.Mutex
	serverDate time.Time
	serverSeen time.Time
}

// ServerNow estimates the server's current time from the Date header of its
// last response, so readiness doesn't depend on this computer's clock. Before
// any response, or without the header, it is the local time.
func (c *Client) ServerNow() time.Time {
	c.clockMu.Lock()
	defer c.clockMu.Unlock()
	if c.serverDate.IsZero() {
		return time.Now()
	}
	// Date has whole seconds; assume the middle of that second.
	return c.serverDate.Add(500*time.Millisecond + time.Since(c.serverSeen))
}

func (c *Client) noteDate(resp *http.Response) {
	d, err := http.ParseTime(resp.Header.Get("Date"))
	if err != nil {
		return
	}
	c.clockMu.Lock()
	c.serverDate, c.serverSeen = d, time.Now()
	c.clockMu.Unlock()
}

// requestTimeout bounds every request that doesn't move a file's contents.
const requestTimeout = 20 * time.Second

// NewClient returns a client for base, without a trailing slash.
func NewClient(base string) *Client {
	return &Client{Base: strings.TrimRight(base, "/")}
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return defaultHTTP
}

// defaultHTTP is http.DefaultClient, but stays on the Drop server.
var defaultHTTP = &http.Client{CheckRedirect: CheckRedirect}

// URL is the address of a path below Base, each part escaped as one segment.
func (c *Client) URL(parts ...string) string {
	var b strings.Builder
	b.WriteString(c.Base)
	for _, p := range parts {
		b.WriteByte('/')
		b.WriteString(url.PathEscape(p))
	}
	return b.String()
}

// StatusError is a response other than the one a request expects.
type StatusError struct {
	Method string
	URL    string
	Code   int
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("%s %s: HTTP %d", e.Method, e.URL, e.Code)
}

// IsNotFound reports whether err is a 404 from the server.
func IsNotFound(err error) bool {
	var se *StatusError
	return errors.As(err, &se) && se.Code == http.StatusNotFound
}

// RedirectError is a redirect CheckRedirect refused. The request fails with a
// *url.Error wrapping it, but it is the server's answer, not a network
// failure (see IsNetworkError).
type RedirectError struct{ msg string }

func (e *RedirectError) Error() string { return e.msg }

// CheckRedirect is an http.Client CheckRedirect that follows a redirect only
// to the same scheme and host as the original request, so a Drop server can't
// send the client's requests elsewhere. A refusal is a *RedirectError.
func CheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return &RedirectError{"stopped after 10 redirects"}
	}
	// Same host only; the scheme may stay or go from http to https.
	if len(via) > 0 && (!strings.EqualFold(req.URL.Host, via[0].URL.Host) ||
		(req.URL.Scheme != via[0].URL.Scheme && !(via[0].URL.Scheme == "http" && req.URL.Scheme == "https"))) {
		return &RedirectError{fmt.Sprintf("refusing a redirect to %s://%s", req.URL.Scheme, req.URL.Host)}
	}
	return nil
}

// do sends a request and returns the response if its status is 2xx; the
// caller closes the body. short requests get requestTimeout.
func (c *Client) do(ctx context.Context, method, u string, body io.Reader, size int64, header http.Header, short bool) (*http.Response, context.CancelFunc, error) {
	cancel := context.CancelFunc(func() {})
	if short {
		ctx, cancel = context.WithTimeout(ctx, requestTimeout)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	if body != nil {
		req.ContentLength = size
	}
	for k, v := range header {
		req.Header[k] = v
	}
	resp, err := c.http().Do(req)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	c.noteDate(resp)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		cancel()
		return nil, nil, &StatusError{Method: method, URL: u, Code: resp.StatusCode}
	}
	return resp, cancel, nil
}

// simple sends a request that needs no answer.
func (c *Client) simple(ctx context.Context, method, u string, header http.Header) error {
	resp, cancel, err := c.do(ctx, method, u, nil, 0, header, true)
	if err != nil {
		return err
	}
	defer cancel()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	return resp.Body.Close()
}

// List returns the entries of a folder: the root with no parts, an inbox with one.
func (c *Client) List(ctx context.Context, parts ...string) ([]Entry, error) {
	u := c.URL(parts...) + "/?json"
	resp, cancel, err := c.do(ctx, http.MethodGet, u, nil, 0, nil, true)
	if err != nil {
		return nil, err
	}
	defer cancel()
	defer resp.Body.Close()
	var listing struct {
		Paths []Entry `json:"paths"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&listing); err != nil {
		return nil, fmt.Errorf("listing %s: %w", u, err)
	}
	return listing.Paths, nil
}

// MaxInboxes bounds how many inboxes Inboxes returns: each is a menu item and
// a request for its waiting count.
const MaxInboxes = 256

// Inboxes returns the inbox names, sorted, at most MaxInboxes. Names come from
// the server and end up in menus, titles, notifications and logs, so only
// names InboxName leaves unchanged (lowercase letters, digits, '.', '_', '-',
// at most 63 bytes, no leading dot) are kept.
func (c *Client) Inboxes(ctx context.Context) ([]string, error) {
	entries, err := c.List(ctx)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() && ValidInboxName(e.Name) {
			names = append(names, e.Name)
		}
	}
	sort.Strings(names)
	if len(names) > MaxInboxes {
		names = names[:MaxInboxes]
	}
	return names, nil
}

// ValidInboxName reports whether name is a usable inbox name: not empty and
// unchanged by InboxName.
func ValidInboxName(name string) bool {
	return name != "" && InboxName(name) == name
}

// Files returns the files waiting in an inbox, without upload temporaries.
func (c *Client) Files(ctx context.Context, inbox string) ([]Entry, error) {
	entries, err := c.List(ctx, inbox)
	if err != nil {
		return nil, err
	}
	var files []Entry
	for _, e := range entries {
		if e.IsFile() && !strings.HasPrefix(e.Name, ".") {
			files = append(files, e)
		}
	}
	return files, nil
}

// MakeInbox creates an inbox. An inbox that already exists is not an error.
func (c *Client) MakeInbox(ctx context.Context, inbox string) error {
	err := c.simple(ctx, "MKCOL", c.URL(inbox), nil)
	var se *StatusError
	if errors.As(err, &se) && (se.Code == http.StatusMethodNotAllowed || se.Code == http.StatusConflict) {
		// dufs answers 405 or 409 for a path that exists; check it's a folder.
		if _, lerr := c.List(ctx, inbox); lerr == nil {
			return nil
		}
	}
	return err
}

// Exists reports whether a file is in an inbox.
func (c *Client) Exists(ctx context.Context, inbox, name string) (bool, error) {
	err := c.simple(ctx, http.MethodHead, c.URL(inbox, name), nil)
	if err == nil {
		return true, nil
	}
	if IsNotFound(err) {
		return false, nil
	}
	return false, err
}

// FreeName returns name, or "stem (N).ext" for the lowest N ≥ 2 that taken
// reports free.
func FreeName(name string, taken func(string) (bool, error)) (string, error) {
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	if stem == "" { // ".bashrc": all extension, as Python's splitext sees it
		stem, ext = name, ""
	}
	candidate := name
	for n := 2; ; n++ {
		t, err := taken(candidate)
		if err != nil {
			return "", err
		}
		if !t {
			return candidate, nil
		}
		if n > 10000 {
			return "", fmt.Errorf("no free name for %s", name)
		}
		candidate = stem + " (" + strconv.Itoa(n) + ")" + ext
	}
}

// Send puts the file at path into an inbox without overwriting anything there,
// and returns the name it got. The upload goes to a hidden .part file of its
// own that is renamed into place once complete, so a receiver never sees half
// a file and two sends of one name can't mix. The server hides names starting
// with a dot, so those are sent without it (".env" arrives as "env").
func (c *Client) Send(ctx context.Context, inbox, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a file", path)
	}
	remote := strings.TrimLeft(filepath.Base(path), ".")
	if remote == "" {
		remote = "file"
	}
	tag := make([]byte, 6)
	_, _ = rand.Read(tag)
	part := "." + remote + "." + hex.EncodeToString(tag) + ".part"
	resp, cancel, err := c.do(ctx, http.MethodPut, c.URL(inbox, part), f, info.Size(), nil, false)
	if err != nil {
		return "", err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	cancel()

	// Pick the name only now, just before the move, so two sends of one name
	// clash only if both move within the same moment. Overwrite: F asks the
	// server to refuse a taken name (412, then the next free name is tried);
	// dufs 0.47 ignores it and overwrites, so that moment remains.
	for attempt := 0; attempt < 5; attempt++ {
		name, err := FreeName(remote, func(n string) (bool, error) { return c.Exists(ctx, inbox, n) })
		if err != nil {
			break
		}
		header := http.Header{"Destination": {c.URL(inbox, name)}, "Overwrite": {"F"}}
		err = c.simple(ctx, "MOVE", c.URL(inbox, part), header)
		var se *StatusError
		if errors.As(err, &se) && se.Code == http.StatusPreconditionFailed {
			continue
		}
		if err != nil {
			_ = c.simple(ctx, http.MethodDelete, c.URL(inbox, part), nil)
			return "", err
		}
		return name, nil
	}
	_ = c.simple(ctx, http.MethodDelete, c.URL(inbox, part), nil)
	return "", fmt.Errorf("no free name for %s in %s", remote, inbox)
}

// Hash returns the server's SHA-256 of a file, as lowercase hex.
func (c *Client) Hash(ctx context.Context, inbox, name string) (string, error) {
	// Not a short request: the server reads the whole file first.
	resp, cancel, err := c.do(ctx, http.MethodGet, c.URL(inbox, name)+"?hash", nil, 0, nil, false)
	if err != nil {
		return "", err
	}
	defer cancel()
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if err != nil {
		return "", err
	}
	return strings.ToLower(strings.TrimSpace(string(b))), nil
}

// Delete removes a file from an inbox.
func (c *Client) Delete(ctx context.Context, inbox, name string) error {
	return c.simple(ctx, http.MethodDelete, c.URL(inbox, name), nil)
}

// Busy is the server's upload list, /.status/busy: the server's time and
// the "inbox/name" files it still has open for writing.
type Busy struct {
	TimeMs int64
	Open   map[string]bool
}

// Busy reads the upload list. A missing or malformed list is an error; the
// caller then falls back to waiting until files are unchanged for a while.
func (c *Client) Busy(ctx context.Context) (*Busy, error) {
	resp, cancel, err := c.do(ctx, http.MethodGet, c.Base+"/.status/busy", nil, 0, nil, true)
	if err != nil {
		return nil, err
	}
	defer cancel()
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	return ParseBusy(string(b))
}

// ParseBusy parses an upload list: the server time in milliseconds on the
// first line, then one "inbox/name" per line.
func ParseBusy(text string) (*Busy, error) {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	t, err := strconv.ParseInt(strings.TrimSpace(lines[0]), 10, 64)
	if err != nil {
		return nil, fmt.Errorf("upload list: bad time %q", lines[0])
	}
	b := &Busy{TimeMs: t, Open: map[string]bool{}}
	for _, l := range lines[1:] {
		if l != "" {
			b.Open[l] = true
		}
	}
	return b, nil
}
