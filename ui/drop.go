package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fosrl/newt/logger"
	"github.com/pkg/browser"
	"github.com/t1nk333r/drivetek-connect-desktop/api"
	"github.com/t1nk333r/drivetek-connect-desktop/drop"
	"github.com/t1nk333r/drivetek-connect-desktop/tunnel"
)

// Drop sends files to the org's other devices and receives theirs, a Taildrop
// stand-in. The server connects clients to sites, never to each other, so files
// wait in a small inbox server (dufs, one folder per device) until the
// receiving device collects them. The server is the current org's private
// resource named "drop"; orgs without one have no Drop. The protocol is in the
// drop package, shared with the pgdrop command line tool.
//
// While the tunnel is up and Drop is on, the Drop loop collects this device's
// inbox into the Downloads folder and writes drop.json for the Omarchy bar
// widget next to exit-nodes.json. Between rounds it holds a /.wait/ request,
// which the server answers the moment a file is ready, so a send arrives as
// soon as its upload ends; a server without /.wait/ is polled every
// dropPollInterval instead.

const (
	dropResourceName = "drop"
	dropPollInterval = 3 * time.Second
	// dropFastWaitUnder is how soon a /.wait/ answer counts as at once (see
	// dropPause).
	dropFastWaitUnder = time.Second
	// dropInboxesEvery is how often the other inboxes' waiting counts are
	// refreshed (each is one request per inbox).
	dropInboxesEvery = 30 * time.Second
	// dropRediscoverAfter is how long a found (or missing) drop resource is
	// trusted before the org is asked again.
	dropRediscoverAfter = 5 * time.Minute
	dropStateFile       = "drop.json"
	dropHistoryFile     = "drop-received.json"
)

// Menu item IDs for Drop.
const (
	menuIDDropOpen = "drop.open"
	// menuPrefixDropSend is followed by the inbox name.
	menuPrefixDropSend = "drop.send:"
)

// dropInbox is an inbox as drop.json and the tray menu show it.
type dropInbox struct {
	Name    string `json:"name"`
	Waiting int    `json:"waiting"`
	Me      bool   `json:"me"`
}

// dropWidgetState is drop.json, the shape of `pgdrop status` plus the app's
// own fields, so the widget can read either.
type dropWidgetState struct {
	// Enabled is the user's setting; Available is true while Drop works: on,
	// connected, and the org has a drop resource.
	Enabled   bool           `json:"enabled"`
	Available bool           `json:"available"`
	Device    string         `json:"device"`
	URL       string         `json:"url"`
	Dir       string         `json:"dir"`
	Inboxes   []dropInbox    `json:"inboxes"`
	Received  []drop.Arrival `json:"received"`
	Sending   int            `json:"sending"`
	Error     string         `json:"error"`
}

var (
	dropMu sync.Mutex
	// dropScope is the org scope (currentResourcesScope) dropBase belongs to.
	dropScope string
	// dropBase is the drop resource's URL, "" when the org has none.
	dropBase       string
	dropDiscovered time.Time
	// dropReadyInbox is base|inbox once that inbox is known to exist.
	dropReadyInbox string
	dropInboxes    []dropInbox
	dropError      string
	dropSending    int
	// dropInboxesAt is when the inbox list was last refreshed; zero lists it
	// in the next round.
	dropInboxesAt time.Time
	dropStateLast []byte
	// dropWaitKey is the base|inbox dropWaitState belongs to; dropWaitState
	// is the last /.wait/ token ("" asks for an answer at once).
	dropWaitKey, dropWaitState string
	// dropWaitReady holds the files the last /.wait/ answer reported ready,
	// for the next round to collect; nil makes the round check the inbox
	// itself, by the upload list.
	dropWaitReady []string
	// dropNoWaitUntil: the server had no /.wait/, so poll until then.
	dropNoWaitUntil time.Time
	// dropLastCollectErr is the last per-file collect error logged at Error
	// level, so a file that keeps failing is logged once rather than every
	// poll.
	dropLastCollectErr string
	// dropCollectErrHeld is the last different collect error only logged at
	// debug level since then, logged at Error once the quiet minute is over.
	dropCollectErrHeld string
	// dropSkip holds files (drop.Entry.Key) that were saved but couldn't be
	// deleted from the server, so they aren't downloaded again every poll,
	// with the order they were added in (oldest goes first when full). Files
	// no longer listed are forgotten (dropSkipListed).
	dropSkip     = map[string]uint64{}
	dropSkipNext uint64
	// dropSkipListed is the keys listed in the current round, nil until the
	// round lists the inbox.
	dropSkipListed map[string]bool
	// dropFastWait is set when the last /.wait/ answered at once.
	dropFastWait bool
	// dropSawFiles is set when the round received files or the /.wait/
	// after it reported files ready, so the next round may start at once.
	dropSawFiles bool
	// dropFailures puts a file that keeps failing on hold (drop.Failures),
	// so it isn't downloaded again every round.
	dropFailures = &drop.Failures{}

	dropKick = make(chan struct{}, 1)

	// dropHTTP has no total timeout (sends and downloads may be large); the
	// drop client bounds short requests itself.
	dropHTTP = &http.Client{Transport: &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
		// ?hash answers only after the server has read the whole file; short
		// requests have their own deadline in the drop client.
		ResponseHeaderTimeout: 15 * time.Minute,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConnsPerHost:   2,
	},
		// A redirect may not lead off the Drop server.
		CheckRedirect: drop.CheckRedirect,
	}
)

// kickDrop runs a Drop round now instead of at the next tick.
func kickDrop() {
	select {
	case dropKick <- struct{}{}:
	default:
	}
}

// startDrop starts the Drop loop; it runs for the life of the UI. Rounds
// start at least dropPollInterval apart unless the last one received files
// or a /.wait/ reported new ones: kicks (tunnel state changes, "receive
// now" from the bar widget) and a server whose /.wait/ answers at once can't
// drive a tight loop.
func startDrop() {
	go func() {
		for {
			started := time.Now()
			dropRoundOnce()
			dropPause()
			dropMu.Lock()
			sawFiles := dropSawFiles
			dropSawFiles = false
			dropMu.Unlock()
			if wait := dropPollInterval - time.Since(started); !sawFiles && wait > 0 {
				time.Sleep(wait)
			}
		}
	}()
}

// dropSleep waits d, or less if kicked.
func dropSleep(d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-dropKick:
	}
}

// dropPause waits for the next round. With the inbox ready on a server that
// has /.wait/, it holds a wait until a file is ready there (or drop.WaitHold
// passes) and leaves the ready files for the round; otherwise it sleeps
// dropPollInterval. A kick ends either at once.
func dropPause() {
	base, me := dropActiveBase(), dropMyInbox()
	key := base + "|" + me
	dropMu.Lock()
	if dropWaitKey != key {
		dropWaitKey, dropWaitState = key, ""
	}
	state := dropWaitState
	useWait := base != "" && dropReadyInbox == key && time.Now().After(dropNoWaitUntil)
	dropMu.Unlock()
	if !useWait {
		dropMu.Lock()
		dropFastWait = false
		dropMu.Unlock()
		dropSleep(dropPollInterval)
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		select {
		case <-dropKick:
			cancel()
		case <-done:
		}
	}()
	c := &drop.Client{Base: base, HTTP: dropHTTP}
	started := time.Now()
	r, err := c.Wait(ctx, me, state, drop.WaitHold)
	close(done)
	kicked := ctx.Err() != nil
	cancel()
	elapsed := time.Since(started)

	dropMu.Lock()
	switch {
	case err == nil:
		dropWaitState = r.State
		dropWaitReady = r.Ready
		if dropWaitReady == nil {
			dropWaitReady = []string{}
		}
		if len(dropWaitReady) > 0 {
			dropSawFiles = true
		}
		// A wait answered at once is normal now and then (the first one, or
		// a file that was ready already), but a server that always does
		// would drive a tight loop: after two in a row, wait out
		// dropPollInterval.
		fast := elapsed < dropFastWaitUnder
		throttle := fast && dropFastWait
		dropFastWait = fast
		if throttle {
			dropMu.Unlock()
			dropSleep(dropPollInterval - elapsed)
			return
		}
	case kicked:
		dropWaitReady, dropFastWait = nil, false
	case errors.Is(err, drop.ErrNoWait):
		dropWaitReady, dropFastWait = nil, false
		dropNoWaitUntil = time.Now().Add(dropRediscoverAfter)
		logger.Debug("Drop: %s has no /.wait/; polling every %v", base, dropPollInterval)
	default:
		// The inbox is gone or the server can't be reached: the next round
		// finds out and reports it. Don't spin on a failing wait.
		dropWaitReady, dropWaitState, dropFastWait = nil, "", false
		dropMu.Unlock()
		dropSleep(dropPollInterval)
		return
	}
	dropMu.Unlock()
}

// dropEnabled is the user's setting.
func dropEnabled() bool {
	return configManager == nil || configManager.GetDropEnabled()
}

// dropMyInbox is this device's inbox name: the setting, else the host name.
func dropMyInbox() string {
	if configManager != nil {
		if name := drop.InboxName(configManager.GetDropInbox()); name != "" {
			return name
		}
	}
	return dropDefaultInbox()
}

func dropDefaultInbox() string {
	host, _ := os.Hostname()
	return drop.DefaultInbox(host)
}

func dropTunnelRunning() bool {
	return tunnelManager != nil && tunnelManager.State() == tunnel.StateRunning
}

// dropActiveBase returns the drop server to use now, or "" when Drop is off,
// the tunnel is down or the org has no drop resource.
func dropActiveBase() string {
	if !dropEnabled() || !dropTunnelRunning() {
		return ""
	}
	dropMu.Lock()
	defer dropMu.Unlock()
	if dropScope != currentResourcesScope() {
		return ""
	}
	return dropBase
}

// dropBaseFromResource returns the web address of a private resource named
// "drop", or "".
func dropBaseFromResource(r api.LauncherResource) string {
	if !r.IsPrivate() || !r.Enabled || !strings.EqualFold(strings.TrimSpace(r.Name), dropResourceName) {
		return ""
	}
	raw := resourceBrowserURL(r)
	if raw == "" && r.Mode == "http" {
		// Older servers give HTTP resources only their domain.
		if host := strings.TrimSpace(r.AccessCopyValue); host != "" && !strings.ContainsAny(host, "/ ") {
			raw = "https://" + host
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	return strings.TrimRight(u.Scheme+"://"+u.Host+u.EscapedPath(), "/")
}

// discoverDrop looks for the org's drop resource.
func discoverDrop(scope string) (string, error) {
	if authManager == nil || apiClient == nil {
		return "", nil
	}
	org := authManager.CurrentOrg()
	if org == nil {
		return "", nil
	}
	resp, err := apiClient.ListLauncherPrivateResources(org.Id, dropResourceName, 1, resourcesPageSize)
	if err != nil {
		return "", err
	}
	for _, r := range resp.Resources {
		if base := dropBaseFromResource(r); base != "" {
			return base, nil
		}
	}
	return "", nil
}

// dropRoundOnce is one pass of the Drop loop: find the server for the current
// org when needed, collect this device's inbox, now and then refresh the other
// inboxes, and publish what changed.
func dropRoundOnce() {
	defer func() {
		if r := recover(); r != nil {
			logger.Error("Drop: panic: %v", r)
		}
	}()

	scope := currentResourcesScope()
	enabled := dropEnabled()

	dropMu.Lock()
	hadBase := dropBase != ""
	needDiscover := enabled && scope != "" &&
		(scope != dropScope || time.Since(dropDiscovered) > dropRediscoverAfter)
	if scope != dropScope || !enabled {
		dropBase, dropInboxes, dropError, dropReadyInbox = "", nil, "", ""
		dropSkip = map[string]uint64{}
		dropFailures.Reset()
		dropResetHeldLocked()
		dropScope = scope
		dropInboxesAt = time.Time{}
		dropWaitReady, dropWaitState, dropNoWaitUntil = nil, "", time.Time{}
		dropDiscovered = time.Time{} // look again once on and in an org
	}
	dropMu.Unlock()

	if needDiscover {
		base, err := discoverDrop(scope)
		dropMu.Lock()
		if currentResourcesScope() == scope {
			dropDiscovered = time.Now()
			if err != nil {
				logger.Debug("Drop: looking for the drop resource: %v", err)
				// Try again in half a minute rather than dropRediscoverAfter.
				dropDiscovered = dropDiscovered.Add(30*time.Second - dropRediscoverAfter)
			} else {
				if base != dropBase {
					logger.Info("Drop: server %q", base)
					dropInboxes, dropReadyInbox = nil, ""
					dropSkip = map[string]uint64{}
					dropFailures.Reset()
					dropResetHeldLocked()
				}
				dropBase = base
			}
		}
		dropMu.Unlock()
	}

	base := dropActiveBase()
	if base != "" {
		dropServe(base)
	} else {
		dropMu.Lock()
		dropInboxes, dropError = nil, ""
		dropMu.Unlock()
	}

	dropMu.Lock()
	hasBase := dropBase != ""
	dropMu.Unlock()
	writeDropState()
	if hadBase != hasBase {
		publish()
	}
}

// dropServe collects the inbox and refreshes the inbox list on base.
func dropServe(base string) {
	me := dropMyInbox()
	c := &drop.Client{Base: base, HTTP: dropHTTP, Logf: logger.Info}
	// No total deadline: a large download may take long. Short requests have
	// their own, and a stalled download ends after drop.StallTimeout.
	ctx := context.Background()

	dropMu.Lock()
	ready := dropReadyInbox == base+"|"+me
	listInboxes := time.Since(dropInboxesAt) >= dropInboxesEvery
	waitReady := dropWaitReady
	dropWaitReady = nil
	dropMu.Unlock()

	fail := func(err error) {
		text := dropErrText(err)
		msg := fmt.Sprintf("%s unreachable (%s)", base, text)
		dropMu.Lock()
		changed := dropError != msg
		dropError = msg
		dropMu.Unlock()
		if changed {
			logger.Info("Drop: %s", text)
		}
	}

	if !ready {
		if err := c.MakeInbox(ctx, me); err != nil {
			fail(fmt.Errorf("creating inbox %s: %w", me, err))
			return
		}
		dropMu.Lock()
		dropReadyInbox = base + "|" + me
		dropMu.Unlock()
		listInboxes = true
	}

	dir := dropDestDir()
	skip := func(e drop.Entry) bool {
		// Failures.Skip first, for every listed file: it notes the listing,
		// so files no longer listed are forgotten.
		held := dropFailures.Skip(e)
		dropMu.Lock()
		if dropSkipListed == nil {
			dropSkipListed = map[string]bool{}
		}
		dropSkipListed[e.Key()] = true
		_, skipped := dropSkip[e.Key()]
		dropMu.Unlock()
		return skipped || held
	}
	dropMu.Lock()
	dropSkipListed = nil
	dropMu.Unlock()
	var got []drop.Arrival
	var err error
	if waitReady != nil {
		// The server said which files are complete: take them now.
		got, err = c.CollectReady(ctx, me, dir, waitReady, skip)
	} else {
		got, err = c.Collect(ctx, me, dir, skip)
	}
	// A file that keeps failing is put on hold and reported once.
	dropReportHeld(me, dropFailures.Record(got, err))
	dropMu.Lock()
	dropNoteSkipsLocked(got)
	if len(got) > 0 {
		dropSawFiles = true
	}
	dropMu.Unlock()
	if len(got) > 0 {
		dropReceived(got, dir)
	}
	var urlErr *url.Error
	var statusErr *drop.StatusError
	switch {
	case err == nil:
		// Logs a different error held back during the quiet minute.
		dropLogCollectErr(me, "")
	case errors.As(err, &statusErr) && statusErr.Code == http.StatusNotFound && statusErr.URL == c.URL(me)+"/?json":
		// The inbox itself is gone (the server was rebuilt or cleaned):
		// create it again next round.
		dropMu.Lock()
		dropReadyInbox = ""
		dropMu.Unlock()
		fail(fmt.Errorf("inbox %s is missing", me))
		return
	case errors.As(err, &urlErr):
		// The server can't be reached.
		fail(err)
		return
	default:
		// A file failed (hash mismatch, a full or read-only disk, a delete
		// the server refused); the others are fine. Log each problem once,
		// and new ones at most once a minute (the rest at debug level), so a
		// server that keeps changing its files can't flood the log.
		dropLogCollectErr(me, dropErrText(err))
	}

	if listInboxes {
		inboxes, err := dropListInboxes(ctx, c, me)
		if err != nil {
			fail(err)
			return
		}
		dropMu.Lock()
		changed := !sameInboxNames(dropInboxes, inboxes)
		dropInboxes = inboxes
		dropInboxesAt = time.Now()
		dropMu.Unlock()
		if changed {
			publish()
		}
	}
	dropMu.Lock()
	dropError = ""
	dropMu.Unlock()
}

const (
	// dropHeldNotifyEvery is the least time between "Could Not Receive"
	// notifications; files put on hold in between are counted into the next.
	dropHeldNotifyEvery = 10 * time.Minute
	// dropCollectErrLogEvery is the least time between logged collect errors
	// that differ from the last one.
	dropCollectErrLogEvery = time.Minute
	// dropHeldLogged is how many files put on hold in one round are named in
	// the log.
	dropHeldLogged = 3
)

var (
	dropLastCollectErrAt time.Time
	// dropHeldPending counts files put on hold since the last notification;
	// dropHeldFirst is the first of them, named when it's the only one.
	dropHeldPending  int
	dropHeldFirst    *drop.FileError
	dropHeldNotified time.Time
)

// dropErrText is a collect error for the log and drop.json: per-file errors
// are summarized as the first one and a count, since a server can list a
// great many failing files, and each message is bounded.
func dropErrText(err error) string {
	fes := drop.FileErrors(err)
	switch len(fes) {
	case 0:
		return drop.ShortError(err, 500)
	case 1:
		return fes[0].Error()
	}
	return fmt.Sprintf("%v (and %d more files)", fes[0], len(fes)-1)
}

// dropLogCollectErr logs a collect error (text, "" for none this round):
// each problem once, and new ones at most once a minute (the rest at debug
// level), so a server that keeps changing its files can't flood the log. One
// held back is logged once the minute is over if it (or another) still
// happens, so a new lasting error isn't hidden behind the last one logged;
// a clean round drops it, as it no longer applies.
func dropLogCollectErr(me, text string) {
	errs, debug := dropCollectErrLogLines(text, time.Now())
	for _, e := range errs {
		logger.Error("Drop: collecting %s: %s", me, e)
	}
	if debug != "" {
		logger.Debug("Drop: collecting %s: %s", me, debug)
	}
}

// dropCollectErrLogLines decides what dropLogCollectErr logs at Error level
// and at debug level.
func dropCollectErrLogLines(text string, now time.Time) (errs []string, debug string) {
	dropMu.Lock()
	defer dropMu.Unlock()
	if text == "" {
		dropCollectErrHeld = ""
		return nil, ""
	}
	quiet := now.Sub(dropLastCollectErrAt) < dropCollectErrLogEvery
	if held := dropCollectErrHeld; held != "" && !quiet && held != text {
		errs = append(errs, held)
		dropLastCollectErr, dropLastCollectErrAt, dropCollectErrHeld = held, now, ""
		quiet = true
	}
	if text == "" || text == dropLastCollectErr {
		return errs, ""
	}
	if quiet {
		dropCollectErrHeld = text
		return errs, text
	}
	errs = append(errs, text)
	dropLastCollectErr, dropLastCollectErrAt, dropCollectErrHeld = text, now, ""
	return errs, ""
}

// dropNoteSkipsLocked updates dropSkip after a collect: files saved but not
// deleted are added (the oldest goes when it holds drop.MaxTrackedFailures),
// and, when the round listed the inbox, files no longer listed are
// forgotten. Caller holds dropMu.
func dropNoteSkipsLocked(got []drop.Arrival) {
	if dropSkipListed != nil {
		for key := range dropSkip {
			if !dropSkipListed[key] {
				delete(dropSkip, key)
			}
		}
		dropSkipListed = nil
	}
	for _, a := range got {
		key := a.Entry.Key()
		if _, ok := dropSkip[key]; !a.Undeleted || ok {
			continue
		}
		if len(dropSkip) >= drop.MaxTrackedFailures {
			oldest, found := "", false
			for k, seq := range dropSkip {
				if !found || seq < dropSkip[oldest] {
					oldest, found = k, true
				}
			}
			delete(dropSkip, oldest)
		}
		dropSkip[key] = dropSkipNext
		dropSkipNext++
	}
}

// dropReportHeld logs the files Failures.Record just put on hold and shows at
// most one notification per round, and then none for dropHeldNotifyEvery:
// files put on hold meanwhile are counted into the next one. Call it every
// round, so that one comes once the time is up.
func dropReportHeld(me string, held []*drop.FileError) {
	for i, fe := range held {
		if i == dropHeldLogged {
			logger.Error("Drop: collecting %s: %d more files on hold", me, len(held)-i)
			break
		}
		logger.Error("Drop: collecting %s: %v; trying again in %v", me, fe, drop.DefaultFailureHold)
	}
	title, body, ok := dropHeldNotice(held, time.Now())
	if ok {
		notify(title, body)
	}
}

// dropHeldNotice adds held to the files waiting to be reported and returns
// the notification to show now, if one is due.
func dropHeldNotice(held []*drop.FileError, now time.Time) (title, body string, ok bool) {
	dropMu.Lock()
	defer dropMu.Unlock()
	if dropHeldPending == 0 && len(held) > 0 {
		dropHeldFirst = held[0]
	}
	dropHeldPending += len(held)
	if dropHeldPending == 0 || now.Sub(dropHeldNotified) < dropHeldNotifyEvery {
		return "", "", false
	}
	n, fe := dropHeldPending, dropHeldFirst
	dropHeldPending, dropHeldFirst, dropHeldNotified = 0, nil, now
	if n > 1 || fe == nil {
		return fmt.Sprintf("Could Not Receive %d Files", n),
			fmt.Sprintf("%d files could not be received. They stay on the server; the app tries again later.", n), true
	}
	// A file over the size limit is never retried; its error already says it
	// stays on the server.
	body = drop.ShortError(fe.Err, 300) + ". The app tries again later."
	if errors.Is(fe.Err, drop.ErrTooLarge) {
		body = drop.ShortError(fe.Err, 300) + "."
	}
	return "Could Not Receive " + drop.SafeFileName(fe.Entry.Name), body, true
}

// dropResetHeldLocked forgets files waiting to be reported, e.g. when the
// server changes. Caller holds dropMu.
func dropResetHeldLocked() {
	dropHeldPending, dropHeldFirst = 0, nil
}

func dropListInboxes(ctx context.Context, c *drop.Client, me string) ([]dropInbox, error) {
	names, err := c.Inboxes(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]dropInbox, 0, len(names))
	for _, n := range names {
		in := dropInbox{Name: n, Me: n == me}
		if files, err := c.Files(ctx, n); err == nil {
			in.Waiting = len(files)
		}
		out = append(out, in)
	}
	return out, nil
}

func sameInboxNames(a, b []dropInbox) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Name != b[i].Name || a[i].Me != b[i].Me {
			return false
		}
	}
	return true
}

// dropReceived records and announces arrivals.
func dropReceived(got []drop.Arrival, dir string) {
	names := make([]string, len(got))
	for i, a := range got {
		names[i] = a.Name
		logger.Info("Drop: received %s", a.Path)
	}
	if _, err := drop.AppendHistory(dropHistoryPath(), got); err != nil {
		logger.Error("Drop: saving the arrival history: %v", err)
	}
	title := "File Received"
	msg := strings.Join(names, ", ")
	if len(got) > 1 {
		title = "Files Received"
	}
	if len(got) > 3 {
		msg = fmt.Sprintf("%d files in %s", len(got), dir)
	}
	notify(title, msg)
}

var (
	dropDirMu      sync.Mutex
	dropDir        string
	dropDirChecked time.Time
)

// dropDestDir is where received files go: Downloads, or ~/Drop when Downloads
// can't be written. The answer is kept for a minute, so Downloads isn't
// probed on every poll.
func dropDestDir() string {
	dropDirMu.Lock()
	defer dropDirMu.Unlock()
	if dropDir != "" && time.Since(dropDirChecked) < time.Minute {
		return dropDir
	}
	dir := downloadsDir()
	if dir == "" || !dirWritable(dir) {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, "Drop")
	}
	if dir != dropDir && dropDir != "" {
		logger.Info("Drop: received files now go to %s", dir)
	}
	dropDir, dropDirChecked = dir, time.Now()
	return dir
}

// dropShownDir is where received files go, for display: the folder last
// checked, else Downloads, without probing it.
func dropShownDir() string {
	dropDirMu.Lock()
	dir := dropDir
	dropDirMu.Unlock()
	if dir == "" {
		dir = downloadsDir()
	}
	return dir
}

// dropRefreshSoon refreshes the inbox list and collects at once, e.g. when the
// tray popup opens or the tunnel comes up.
func dropRefreshSoon() {
	dropMu.Lock()
	dropInboxesAt = time.Time{}
	dropMu.Unlock()
	kickDrop()
}

func dirWritable(dir string) bool {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false
	}
	f, err := os.CreateTemp(dir, ".drop-probe-*")
	if err != nil {
		return false
	}
	f.Close()
	os.Remove(f.Name())
	return true
}

func dropHistoryPath() string {
	return filepath.Join(dropStateDir(), dropHistoryFile)
}

// dropStatusText says, for Settings, whether Drop works in the current org.
func dropStatusText() string {
	if !dropEnabled() {
		return "Sends and receives files between your devices through your organization's Drop server."
	}
	shown := dropShownDir()
	dropMu.Lock()
	base, scope := dropBase, dropScope
	dropMu.Unlock()
	switch {
	case scope == "" || scope != currentResourcesScope():
		return "Sends and receives files between your devices when your organization has a Drop server."
	case base == "":
		return "This organization has no Drop server (a private resource named \"drop\")."
	case !dropTunnelRunning():
		return "Ready once connected. Received files go to " + shown + "."
	}
	return "Received files go to " + shown + "."
}

// dropMenuInputs fills the Drop part of the tray menu's inputs.
func dropMenuInputs(in *menuInputs) {
	if dropActiveBase() == "" {
		return
	}
	in.DropAvailable = true
	dropMu.Lock()
	defer dropMu.Unlock()
	for _, i := range dropInboxes {
		if !i.Me {
			in.DropInboxes = append(in.DropInboxes, i.Name)
		}
	}
	in.DropSending = dropSending > 0
}

// dropSection is the tray menu's Drop section: send to another device, and
// open the folder received files go to.
func dropSection(in menuInputs) []MenuItem {
	var sub []MenuItem
	for _, name := range in.DropInboxes {
		sub = append(sub, item(menuPrefixDropSend+name, name+"…", true))
	}
	if len(sub) == 0 {
		sub = append(sub, label("No other devices yet.", ""))
	}
	sub = append([]MenuItem{insetHeader("Send File To")}, sub...)
	title := "Send File To"
	if in.DropSending {
		title = "Sending…"
	}
	return []MenuItem{
		header("Drop"),
		{ID: "drop.send", Kind: MenuKindSubmenu, Label: title, Enabled: true, Items: sub},
		item(menuIDDropOpen, "Open Received Files", true),
	}
}

// invokeDropAction handles a Drop menu item.
func invokeDropAction(id string) {
	switch {
	case id == menuIDDropOpen:
		dir := dropDestDir()
		if err := os.MkdirAll(dir, 0o755); err == nil {
			if err := browser.OpenFile(dir); err != nil {
				logger.Error("Drop: opening %s: %v", dir, err)
			}
		}
	case strings.HasPrefix(id, menuPrefixDropSend):
		sendDropFiles(strings.TrimPrefix(id, menuPrefixDropSend))
	}
}

// sendDropFileAt handles the bar widget's send action: index is into
// drop.json's inboxes as last written.
func sendDropFileAt(index int) {
	dropMu.Lock()
	var name string
	if index >= 0 && index < len(dropInboxes) {
		name = dropInboxes[index].Name
	}
	dropMu.Unlock()
	if name == "" {
		logger.Error("Drop: no inbox at index %d", index)
		return
	}
	sendDropFiles(name)
}

// sendDropFiles asks for files and sends them to inbox. The picker's title
// names the inbox, so the user sees where the files go before choosing.
func sendDropFiles(inbox string) {
	// The name comes back from the menu or the widget; only a plain inbox
	// name may reach a title, a notification or the log.
	if !drop.ValidInboxName(inbox) {
		logger.Error("Drop: not an inbox name: %q", drop.SafeFileName(inbox))
		return
	}
	base := dropActiveBase()
	if base == "" || app == nil {
		notify("Drop Unavailable", "Connect to an organization with a Drop server first.")
		return
	}
	paths, err := app.Dialog.OpenFile().
		SetTitle("Send to " + inbox).
		CanChooseFiles(true).
		CanChooseDirectories(false).
		PromptForMultipleSelection()
	if err != nil {
		logger.Error("Drop: file picker: %v", err)
		return
	}
	if len(paths) == 0 {
		return
	}
	if dropActiveBase() != base {
		notify("Not Sent to "+inbox, "The organization or connection changed while you were choosing files.")
		return
	}

	dropMu.Lock()
	dropSending++
	dropMu.Unlock()
	writeDropState()
	publish()
	defer func() {
		dropMu.Lock()
		dropSending--
		dropMu.Unlock()
		writeDropState()
		publish()
	}()

	c := &drop.Client{Base: base, HTTP: dropHTTP}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Hour)
	defer cancel()
	var sent []string
	for _, p := range paths {
		name, err := c.Send(ctx, inbox, p)
		if err != nil {
			logger.Error("Drop: sending %s to %s: %v", p, inbox, err)
			msg := fmt.Sprintf("%s: %v", filepath.Base(p), err)
			if len(sent) > 0 {
				msg = fmt.Sprintf("Sent %d of %d. %s", len(sent), len(paths), msg)
			}
			notify("Could Not Send to "+inbox, msg)
			return
		}
		logger.Info("Drop: sent %s to %s/%s", p, inbox, name)
		sent = append(sent, filepath.Base(p))
	}
	what := sent[0]
	if len(sent) > 1 {
		what = fmt.Sprintf("%d files", len(sent))
	}
	notify("Sent to "+inbox, what)
	// The recipient's waiting count changed.
	dropRefreshSoon()
}

// writeDropState saves drop.json for the bar widget, like exit-nodes.json.
func writeDropState() {
	s := dropWidgetState{
		Enabled:  dropEnabled(),
		Device:   dropMyInbox(),
		Dir:      dropShownDir(),
		Inboxes:  []dropInbox{},
		Received: []drop.Arrival{},
	}
	base := dropActiveBase()
	s.Available = base != ""
	dropMu.Lock()
	s.URL = dropBase
	if s.Available {
		s.Inboxes = append(s.Inboxes, dropInboxes...)
		s.Error = dropError
	}
	s.Sending = dropSending
	dropMu.Unlock()
	hist := drop.LoadHistory(dropHistoryPath())
	for i := len(hist) - 1; i >= 0; i-- {
		s.Received = append(s.Received, hist[i])
	}
	data, err := json.Marshal(s)
	if err != nil {
		return
	}
	writeRuntimeFile(dropStateFile, append(data, '\n'), &dropStateLast)
}
