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
	"github.com/fosrl/windows-linux/api"
	"github.com/fosrl/windows-linux/drop"
	"github.com/fosrl/windows-linux/tunnel"
	"github.com/pkg/browser"
)

// Drop sends files to the org's other devices and receives theirs, a Taildrop
// stand-in. Pangolin connects clients to sites, never to each other, so files
// wait in a small inbox server (dufs, one folder per device) until the
// receiving device collects them. The server is the current org's private
// resource named "drop"; orgs without one have no Drop. The protocol is in the
// drop package, shared with the pgdrop command line tool.
//
// While the tunnel is up and Drop is on, dropLoop collects this device's inbox
// every dropPollInterval into the Downloads folder, and writes drop.json for the
// Omarchy bar widget next to exit-nodes.json.

const (
	dropResourceName = "drop"
	dropPollInterval = 3 * time.Second
	// dropInboxesEvery is how many polls pass between refreshes of the other
	// inboxes' waiting counts (each is one request per inbox).
	dropInboxesEvery = 10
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
	dropRound      int
	dropStateLast  []byte
	// dropLastCollectErr is the last per-file collect error logged, so a file
	// that keeps failing is logged once rather than every poll.
	dropLastCollectErr string

	dropKick = make(chan struct{}, 1)

	// dropHTTP has no total timeout (sends and downloads may be large); the
	// drop client bounds short requests itself.
	dropHTTP = &http.Client{Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConnsPerHost:   2,
	}}
)

// kickDrop runs a Drop round now instead of at the next tick.
func kickDrop() {
	select {
	case dropKick <- struct{}{}:
	default:
	}
}

// startDrop starts the Drop loop; it runs for the life of the UI.
func startDrop() {
	go func() {
		t := time.NewTicker(dropPollInterval)
		defer t.Stop()
		for {
			dropRoundOnce()
			select {
			case <-t.C:
			case <-dropKick:
			}
		}
	}()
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
		dropScope = scope
		dropRound = 0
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
	c := &drop.Client{Base: base, HTTP: dropHTTP}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	dropMu.Lock()
	ready := dropReadyInbox == base+"|"+me
	round := dropRound
	dropRound++
	dropMu.Unlock()

	fail := func(err error) {
		msg := fmt.Sprintf("%s unreachable (%v)", base, err)
		dropMu.Lock()
		changed := dropError != msg
		dropError = msg
		dropMu.Unlock()
		if changed {
			logger.Info("Drop: %v", err)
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
		round = 0 // list the inboxes now
	}

	dir := dropDestDir()
	got, err := c.Collect(ctx, me, dir, time.Now())
	if len(got) > 0 {
		dropReceived(got, dir)
	}
	if err != nil {
		var se *drop.StatusError
		if errors.As(err, &se) || errors.Is(err, drop.ErrHashMismatch) || os.IsPermission(err) {
			dropMu.Lock()
			repeat := dropLastCollectErr == err.Error()
			dropLastCollectErr = err.Error()
			dropMu.Unlock()
			if !repeat {
				logger.Error("Drop: collecting %s: %v", me, err)
			}
		} else {
			fail(err)
			return
		}
	}

	if round%dropInboxesEvery == 0 {
		inboxes, err := dropListInboxes(ctx, c, me)
		if err != nil {
			fail(err)
			return
		}
		dropMu.Lock()
		changed := !sameInboxNames(dropInboxes, inboxes)
		dropInboxes = inboxes
		dropMu.Unlock()
		if changed {
			publish()
		}
	}
	dropMu.Lock()
	dropError = ""
	dropMu.Unlock()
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

// dropRefreshSoon refreshes the inbox list and collects at once, e.g. when the
// tray popup opens or the tunnel comes up.
func dropRefreshSoon() {
	dropMu.Lock()
	dropRound = 0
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
	dropMu.Lock()
	base, scope := dropBase, dropScope
	dropMu.Unlock()
	switch {
	case scope == "" || scope != currentResourcesScope():
		return "Sends and receives files between your devices when your organization has a Drop server."
	case base == "":
		return "This organization has no Drop server (a private resource named \"drop\")."
	case !dropTunnelRunning():
		return "Ready once connected. Received files go to " + dropDestDir() + "."
	}
	return "Received files go to " + dropDestDir() + "."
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
		Dir:      dropDestDir(),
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
