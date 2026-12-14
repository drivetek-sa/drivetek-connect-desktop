package managers

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fosrl/newt/logger"
	"github.com/t1nk333r/drivetek-connect-desktop/config"
)

// Always-On keepalive (Drivetek). Always-On means "this user wants the tunnel
// up". The daemon keeps it per user in /var/lib/drivetek-connect-client/keepalive/
// <uid>.json, so it survives daemon restarts and reboots, and it is on for a
// user who never turned it off (config.DefaultAlwaysOn). While it is on and
// the user has a graphical session, the daemon starts the UI when none is
// attached and asks an attached UI to connect when the user's tunnel is down,
// retrying with a backoff from 1 s to 2 min that never gives up for good.
//
// It is turned off (paused) by Disconnect or Quit in the app, or by
// `drivetek-connect-client --keepalive pause`, and on again by Connect or
// `--keepalive resume`.

const (
	// keepAliveTick is how often the daemon checks each user.
	keepAliveTick = 5 * time.Second
	// keepAliveBackoffMin and keepAliveBackoffMax bound the wait after a
	// failed attempt; it doubles with each failure in a row.
	keepAliveBackoffMin = time.Second
	keepAliveBackoffMax = 2 * time.Minute
	// keepAliveHealthyAfter is how long the tunnel must stay up before the
	// failure count starts again from zero.
	keepAliveHealthyAfter = time.Minute
	// keepAliveTunnelGrace is how long an attached UI's tunnel may be down
	// before the daemon asks the UI to connect. It leaves time for the UI's
	// own reconnect, an account switch, or a connect that is starting.
	keepAliveTunnelGrace = 20 * time.Second
	// keepAliveLaunchTimeout is how long a started UI has to attach before
	// the start counts as failed.
	keepAliveLaunchTimeout = 15 * time.Second
	// keepAliveLoginGrace is how long after a graphical session appears the
	// daemon waits before starting the UI itself, so the autostart entry
	// (or the relaunch after an update) gets there first.
	keepAliveLoginGrace = 15 * time.Second
)

// KeepAliveLaunchEnv is set on UIs the daemon starts. Such a UI exits quietly
// if another is already running instead of opening that one's window.
const KeepAliveLaunchEnv = "DRIVETEK_CONNECT_STARTED_BY_DAEMON"

// keepAliveBackoff is the wait after the given number of failed attempts in a row.
func keepAliveBackoff(failures int) time.Duration {
	if failures < 1 {
		return 0
	}
	d := keepAliveBackoffMin
	for i := 1; i < failures; i++ {
		d *= 2
		if d >= keepAliveBackoffMax {
			return keepAliveBackoffMax
		}
	}
	return d
}

// keepAliveRecord is a user's saved Always-On.
type keepAliveRecord struct {
	AlwaysOn bool      `json:"alwaysOn"`
	Source   string    `json:"source"`
	Changed  time.Time `json:"changed"`
}

// keepAliveDir holds the saved records; tests point it elsewhere.
var keepAliveDir = func() string {
	return filepath.Join(config.GetProgramDataDir(), "keepalive")
}

func keepAlivePath(key string) (string, error) {
	if _, err := strconv.ParseUint(key, 10, 32); err != nil {
		return "", fmt.Errorf("invalid uid %q", key)
	}
	return filepath.Join(keepAliveDir(), key+".json"), nil
}

func readKeepAliveRecord(key string) (keepAliveRecord, bool) {
	var rec keepAliveRecord
	path, err := keepAlivePath(key)
	if err != nil {
		return rec, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			logger.Error("Always-On: failed to read %s: %v", path, err)
		}
		return rec, false
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		logger.Error("Always-On: ignoring unreadable %s: %v", path, err)
		return keepAliveRecord{}, false
	}
	return rec, true
}

func writeKeepAliveRecord(key string, rec keepAliveRecord) error {
	path, err := keepAlivePath(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// alwaysOnDefault is a user's Always-On when the daemon has none in memory:
// the saved value, or config.DefaultAlwaysOn for a user who never set it.
func alwaysOnDefault(key string) bool {
	if rec, ok := readKeepAliveRecord(key); ok {
		return rec.AlwaysOn
	}
	return config.DefaultAlwaysOn
}

// alwaysOnChanged saves a user's Always-On and tells the keepalive. The caller
// holds alwaysOnUsersLock, so saves happen in the order of the changes.
func alwaysOnChanged(key string, enabled bool, source string) {
	if rec, ok := readKeepAliveRecord(key); !ok || rec.AlwaysOn != enabled {
		rec = keepAliveRecord{AlwaysOn: enabled, Source: source, Changed: time.Now()}
		if err := writeKeepAliveRecord(key, rec); err != nil {
			logger.Error("Always-On: failed to save for uid %s: %v", key, err)
		} else {
			logger.Info("Always-On: saved %v for uid %s (%s)", enabled, key, source)
		}
	}
	if uid, err := strconv.ParseUint(key, 10, 32); err == nil {
		keepAliveSupervisor.changed(uint32(uid), enabled, source)
	}
}

// keepAliveNoteAttached saves the default Always-On for a user whose UI
// attaches for the first time, so the keepalive looks after them from now on
// (users who never opened the app are left alone).
func keepAliveNoteAttached(uid uint32) {
	key := strconv.FormatUint(uint64(uid), 10)
	alwaysOnUsersLock.Lock()
	defer alwaysOnUsersLock.Unlock()
	enabled, ok := alwaysOnUsers[key]
	if !ok {
		enabled = config.DefaultAlwaysOn
	}
	saveAlwaysOnIfUnsetLocked(key, enabled, keepAliveSourceDefault)
}

// saveAlwaysOnIfUnset saves enabled as the Always-On of a user who has none
// saved yet, and does nothing for one who has.
func saveAlwaysOnIfUnset(uid uint32, enabled bool, source string) {
	alwaysOnUsersLock.Lock()
	defer alwaysOnUsersLock.Unlock()
	saveAlwaysOnIfUnsetLocked(strconv.FormatUint(uint64(uid), 10), enabled, source)
}

func saveAlwaysOnIfUnsetLocked(key string, enabled bool, source string) {
	if _, ok := readKeepAliveRecord(key); ok {
		return
	}
	alwaysOnUsers[key] = enabled
	rec := keepAliveRecord{AlwaysOn: enabled, Source: source, Changed: time.Now()}
	if err := writeKeepAliveRecord(key, rec); err != nil {
		logger.Error("Always-On: failed to save for uid %s: %v", key, err)
	}
}

type keepAliveAction int

const (
	keepAliveDoNothing keepAliveAction = iota
	keepAliveDoLaunchUI
	keepAliveDoAskConnect
)

// keepAliveObservation is what the daemon sees of one user on a tick.
type keepAliveObservation struct {
	alwaysOn    bool
	busy        bool // the daemon is stopping or installing an update
	uiAttached  bool
	tunnelMine  bool // a tunnel this user started is running
	tunnelOther bool // a tunnel another user started is running
	// graphical reports whether the user has a graphical session. It runs
	// loginctl, so it is only called when the UI needs starting.
	graphical func() bool
}

// keepAliveTracker is the keepalive's memory of one user.
type keepAliveTracker struct {
	failures           int
	nextTry            time.Time
	launchPendingUntil time.Time
	tunnelDownSince    time.Time
	healthySince       time.Time
	sessionSince       time.Time
	waitingForSession  bool
	state              string // for --keepalive status
}

func (t *keepAliveTracker) fail(now time.Time) {
	t.failures++
	t.nextTry = now.Add(keepAliveBackoff(t.failures))
}

// decide returns what to do for one user now, and a message to log when a
// try has failed for now.
func (t *keepAliveTracker) decide(o keepAliveObservation, now time.Time) (keepAliveAction, string) {
	if !o.alwaysOn {
		*t = keepAliveTracker{state: "paused"}
		return keepAliveDoNothing, ""
	}
	if o.busy {
		t.state = "waiting for the background service (stopping or updating)"
		return keepAliveDoNothing, ""
	}

	if o.uiAttached {
		t.launchPendingUntil = time.Time{}
		t.waitingForSession = false
		if t.sessionSince.IsZero() {
			t.sessionSince = now.Add(-keepAliveLoginGrace)
		}
		if o.tunnelMine {
			t.tunnelDownSince = time.Time{}
			if t.healthySince.IsZero() {
				t.healthySince = now
			}
			if t.failures > 0 && now.Sub(t.healthySince) >= keepAliveHealthyAfter {
				t.failures = 0
				t.nextTry = time.Time{}
			}
			t.state = "connected"
			return keepAliveDoNothing, ""
		}
		t.healthySince = time.Time{}
		if o.tunnelOther {
			t.tunnelDownSince = time.Time{}
			t.state = "another user's tunnel is running"
			return keepAliveDoNothing, ""
		}
		if t.tunnelDownSince.IsZero() {
			t.tunnelDownSince = now
		}
		t.state = "tunnel down, waiting for the app to connect"
		if now.Sub(t.tunnelDownSince) < keepAliveTunnelGrace || now.Before(t.nextTry) {
			return keepAliveDoNothing, ""
		}
		t.fail(now)
		return keepAliveDoAskConnect, ""
	}

	t.healthySince = time.Time{}
	t.tunnelDownSince = time.Time{}
	if !t.launchPendingUntil.IsZero() {
		if now.Before(t.launchPendingUntil) {
			t.state = "starting the app"
			return keepAliveDoNothing, ""
		}
		t.launchPendingUntil = time.Time{}
		wait := keepAliveBackoff(t.failures)
		t.nextTry = now.Add(wait)
		return keepAliveDoNothing, fmt.Sprintf("the app did not attach within %v; trying again in %v", keepAliveLaunchTimeout, wait)
	}
	if !o.graphical() {
		t.sessionSince = time.Time{}
		t.state = "waiting for a graphical session"
		if !t.waitingForSession {
			t.waitingForSession = true
			return keepAliveDoNothing, "no graphical session; waiting for one"
		}
		return keepAliveDoNothing, ""
	}
	t.waitingForSession = false
	if t.sessionSince.IsZero() {
		t.sessionSince = now
	}
	t.state = "app not running, waiting to start it"
	if now.Sub(t.sessionSince) < keepAliveLoginGrace || now.Before(t.nextTry) {
		return keepAliveDoNothing, ""
	}
	t.fail(now)
	t.launchPendingUntil = now.Add(keepAliveLaunchTimeout)
	t.state = "starting the app"
	return keepAliveDoLaunchUI, ""
}

// launchFailed records that starting the UI failed outright.
func (t *keepAliveTracker) launchFailed() {
	t.launchPendingUntil = time.Time{}
	t.state = "app failed to start, retrying"
}

// resume makes the next tick act at once, for --keepalive resume.
func (t *keepAliveTracker) resume(now time.Time) {
	*t = keepAliveTracker{
		sessionSince:    t.sessionSince,
		tunnelDownSince: now.Add(-keepAliveTunnelGrace),
	}
}

// Hooks into the rest of the daemon, replaced in tests.
var (
	keepAliveLaunchUI   = launchUIForUser
	keepAliveAskConnect = func(uid uint32) { IPCServerNotifyUIAction(uid, UIActionKeepAliveConnect) }
	keepAliveGraphical  = userHasGraphicalSession
	keepAliveUIAttached = uiAttached
	keepAliveTunnels    = userTunnels
	keepAliveBusy       = func() bool {
		attachedUIsLock.Lock()
		stopping := daemonStopping
		attachedUIsLock.Unlock()
		return stopping || stagedUpdateInstalling()
	}
	keepAliveAttachedUIDs = func() []uint32 {
		attachedUIsLock.Lock()
		defer attachedUIsLock.Unlock()
		uids := make([]uint32, 0, len(attachedUIs))
		for uid := range attachedUIs {
			uids = append(uids, uid)
		}
		return uids
	}
)

type keepAlive struct {
	mu    sync.Mutex
	users map[uint32]*keepAliveTracker
	wake  chan struct{}
}

var keepAliveSupervisor = newKeepAlive()

func newKeepAlive() *keepAlive {
	return &keepAlive{users: make(map[uint32]*keepAliveTracker), wake: make(chan struct{}, 1)}
}

// startKeepAlive runs the keepalive until the daemon stops. The daemon calls
// it once when it starts, which also starts gathering the device posture
// (startPostureRefresher), so the first connect doesn't wait for it.
func startKeepAlive() {
	startPostureRefresher()
	go func() {
		pruneKeepAliveRecords()
		ticker := time.NewTicker(keepAliveTick)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
			case <-keepAliveSupervisor.wake:
			}
			attachedUIsLock.Lock()
			stopping := daemonStopping
			attachedUIsLock.Unlock()
			if stopping {
				return
			}
			keepAliveSupervisor.tick(time.Now())
		}
	}()
}

// pruneKeepAliveRecords removes the saved Always-On of a user namespace's
// subordinate UIDs that attached before the daemon refused them, so the
// keepalive stops looking after them. Only a UID inside a range in
// /etc/subuid that also has no passwd entry is removed. Any other UID is
// kept even without a passwd entry: at boot the daemon can start before
// LDAP or SSSD answers, and removing a directory user's record would turn
// their Always-On back on (config.DefaultAlwaysOn).
func pruneKeepAliveRecords() {
	entries, err := os.ReadDir(keepAliveDir())
	if err != nil {
		return
	}
	ranges := subordinateRanges()
	if len(ranges) == 0 {
		return
	}
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		uid, err := strconv.ParseUint(name, 10, 32)
		if err != nil || !inSubordinateRange(uint32(uid), ranges) || localUIDKnown(uint32(uid)) {
			continue
		}
		if err := os.Remove(filepath.Join(keepAliveDir(), e.Name())); err == nil {
			logger.Info("Always-On: removed the saved value of uid %d, a subordinate UID with no passwd entry", uid)
		}
	}
}

// kick makes the keepalive check every user now.
func (k *keepAlive) kick() {
	select {
	case k.wake <- struct{}{}:
	default:
	}
}

// keepAliveUIDetached runs after a user's UI goes away, unless that started
// an update install. Quit turns Always-On off first, so it only restarts a UI
// that crashed or was killed, after a short delay as before.
func keepAliveUIDetached(uid uint32) {
	time.Sleep(time.Second)
	keepAliveSupervisor.kick()
}

func (k *keepAlive) tracker(uid uint32) *keepAliveTracker {
	t := k.users[uid]
	if t == nil {
		t = &keepAliveTracker{}
		k.users[uid] = t
	}
	return t
}

func (k *keepAlive) changed(uid uint32, enabled bool, source string) {
	if !enabled {
		return // the next tick resets the tracker
	}
	if source == keepAliveSourceShell {
		k.mu.Lock()
		k.tracker(uid).resume(time.Now())
		k.mu.Unlock()
	}
	k.kick()
}

// uids lists the users the keepalive looks after: those with a saved
// Always-On, plus any whose UI is attached.
func (k *keepAlive) uids() []uint32 {
	seen := make(map[uint32]bool)
	if entries, err := os.ReadDir(keepAliveDir()); err == nil {
		for _, e := range entries {
			name, ok := strings.CutSuffix(e.Name(), ".json")
			if !ok {
				continue
			}
			if uid, err := strconv.ParseUint(name, 10, 32); err == nil {
				seen[uint32(uid)] = true
			}
		}
	}
	for _, uid := range keepAliveAttachedUIDs() {
		seen[uid] = true
	}
	uids := make([]uint32, 0, len(seen))
	for uid := range seen {
		uids = append(uids, uid)
	}
	sort.Slice(uids, func(i, j int) bool { return uids[i] < uids[j] })
	return uids
}

func (k *keepAlive) tick(now time.Time) {
	for _, uid := range k.uids() {
		k.step(uid, now)
	}
}

func (k *keepAlive) observe(uid uint32) keepAliveObservation {
	mine, other := keepAliveTunnels(uid)
	return keepAliveObservation{
		alwaysOn:    userAlwaysOn(strconv.FormatUint(uint64(uid), 10)),
		busy:        keepAliveBusy(),
		uiAttached:  keepAliveUIAttached(uid),
		tunnelMine:  mine,
		tunnelOther: other,
		graphical:   func() bool { return keepAliveGraphical(uid) },
	}
}

func (k *keepAlive) step(uid uint32, now time.Time) {
	obs := k.observe(uid)
	k.mu.Lock()
	t := k.tracker(uid)
	action, note := t.decide(obs, now)
	failures, retry := t.failures, keepAliveBackoff(t.failures)
	k.mu.Unlock()

	if note != "" {
		logger.Info("Always-On: uid %d: %s", uid, note)
	}
	switch action {
	case keepAliveDoLaunchUI:
		logger.Info("Always-On: starting the app for uid %d (attempt %d)", uid, failures)
		if err := keepAliveLaunchUI(uid); err != nil {
			k.mu.Lock()
			t.launchFailed()
			k.mu.Unlock()
			logger.Error("Always-On: failed to start the app for uid %d: %v; trying again in %v", uid, err, retry)
		}
	case keepAliveDoAskConnect:
		logger.Info("Always-On: the tunnel for uid %d is down; asking the app to connect (attempt %d, next try in %v if it stays down)",
			uid, failures, retry)
		keepAliveAskConnect(uid)
	}
}

// userTunnels reports whether a tunnel started by uid, or by another user
// who is still signed in, is running. A signed-out user's tunnel is free
// (tunnelHeldByOther), so it doesn't stop uid's keepalive from connecting.
func userTunnels(uid uint32) (mine, other bool) {
	tunnelProcsLock.Lock()
	names := make([]string, 0, len(tunnelProcs))
	for name := range tunnelProcs {
		names = append(names, name)
	}
	tunnelProcsLock.Unlock()
	owners := make(map[string]uint32, len(names))
	activeTunnelsLock.RLock()
	for _, name := range names {
		if owner, ok := activeTunnels[name]; ok {
			owners[name] = owner
		}
	}
	activeTunnelsLock.RUnlock()
	key := strconv.FormatUint(uint64(uid), 10)
	for _, name := range names {
		owner, ok := owners[name]
		ownerKey := strconv.FormatUint(uint64(owner), 10)
		if !ok {
			// Not started over IPC: judged by the owner in its config, as
			// tunnelHeldByOther does.
			ownerKey = runningTunnelOwner(name)
		}
		switch {
		case ownerKey == key:
			mine = true
		case ownerKey != "" && !tunnelOwnerSignedIn(ownerKey):
			// Its owner signed out: free.
		default:
			other = true
		}
	}
	return mine, other
}

// userHasGraphicalSession reports whether uid is signed in to an X11 or
// Wayland session that is not closing, the only kind the UI can start in.
func userHasGraphicalSession(uid uint32) bool {
	props := loginctlProperties("show-user", strconv.FormatUint(uint64(uid), 10), "State", "Display")
	switch props["State"] {
	case "active", "online":
	default:
		return false
	}
	if props["Display"] == "" {
		return false
	}
	session := loginctlProperties("show-session", props["Display"], "Type", "State")
	switch session["Type"] {
	case "x11", "wayland", "mir":
	default:
		return false
	}
	return session["State"] == "active" || session["State"] == "online"
}

func loginctlProperties(verb, id string, names ...string) map[string]string {
	args := []string{verb, id}
	for _, n := range names {
		args = append(args, "--property="+n)
	}
	// Bounded, since the keepalive holds its lock meanwhile.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "loginctl", args...).Output()
	props := make(map[string]string)
	if err != nil {
		return props
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			props[k] = v
		}
	}
	return props
}

// KeepAliveStatus is the reply to a --keepalive request.
type KeepAliveStatus struct {
	UID        uint32    `json:"uid"`
	AlwaysOn   bool      `json:"alwaysOn"`
	Source     string    `json:"source,omitempty"`
	Changed    time.Time `json:"changed,omitzero"`
	AppRunning bool      `json:"appRunning"`
	TunnelUp   bool      `json:"tunnelUp"`
	State      string    `json:"state,omitempty"`
	Failures   int       `json:"failures"`
	NextTry    time.Time `json:"nextTry,omitzero"`
}

func (k *keepAlive) status(uid uint32) KeepAliveStatus {
	key := strconv.FormatUint(uint64(uid), 10)
	mine, _ := keepAliveTunnels(uid)
	st := KeepAliveStatus{
		UID:        uid,
		AlwaysOn:   userAlwaysOn(key),
		Source:     keepAliveSourceDefault,
		AppRunning: keepAliveUIAttached(uid),
		TunnelUp:   mine,
	}
	if rec, ok := readKeepAliveRecord(key); ok {
		st.Source, st.Changed = rec.Source, rec.Changed
	}
	k.mu.Lock()
	if t := k.users[uid]; t != nil {
		st.State, st.Failures = t.state, t.failures
		if t.failures > 0 && time.Now().Before(t.nextTry) {
			st.NextTry = t.nextTry
		}
	}
	k.mu.Unlock()
	if !st.AlwaysOn {
		st.State = "paused"
	} else if st.State == "" {
		st.State = "checking"
	}
	return st
}

// --keepalive requests on the daemon socket: daemonRequestKeepAlive, a
// uint32 UID, then one of these. The reply is a status byte (0 OK, 1 error),
// a uint32 length, then a KeepAliveStatus as JSON or an error message.
const (
	keepAliveOpStatus byte = 's'
	keepAliveOpPause  byte = 'p'
	keepAliveOpResume byte = 'r'
)

const keepAliveReplyMax = 64 << 10

// serveKeepAlive answers a --keepalive request for uid.
func serveKeepAlive(w io.Writer, uid uint32, op byte) {
	key := strconv.FormatUint(uint64(uid), 10)
	switch op {
	case keepAliveOpStatus:
	case keepAliveOpPause:
		logger.Info("Always-On paused from the shell for uid %d", uid)
		setUserAlwaysOn(key, false, keepAliveSourceShell)
	case keepAliveOpResume:
		logger.Info("Always-On resumed from the shell for uid %d", uid)
		setUserAlwaysOn(key, true, keepAliveSourceShell)
	default:
		writeKeepAliveReply(w, 1, []byte(fmt.Sprintf("unknown keepalive request %q", op)))
		return
	}
	data, err := json.Marshal(keepAliveSupervisor.status(uid))
	if err != nil {
		writeKeepAliveReply(w, 1, []byte(err.Error()))
		return
	}
	writeKeepAliveReply(w, 0, data)
}

func writeKeepAliveReply(w io.Writer, status byte, payload []byte) {
	buf := make([]byte, 0, 5+len(payload))
	buf = append(buf, status)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(payload)))
	buf = append(buf, payload...)
	_, _ = w.Write(buf)
}

// keepAliveRequest sends a --keepalive request over conn and reads the reply.
func keepAliveRequest(conn io.ReadWriter, uid uint32, op byte) (KeepAliveStatus, error) {
	var st KeepAliveStatus
	req := []byte{daemonRequestKeepAlive}
	req = binary.LittleEndian.AppendUint32(req, uid)
	req = append(req, op)
	if _, err := conn.Write(req); err != nil {
		return st, err
	}
	var head [5]byte
	if _, err := io.ReadFull(conn, head[:]); err != nil {
		if errors.Is(err, io.EOF) {
			return st, errors.New("the background service did not answer; it may be an older version without --keepalive")
		}
		return st, err
	}
	n := binary.LittleEndian.Uint32(head[1:])
	if n > keepAliveReplyMax {
		return st, fmt.Errorf("reply too long (%d bytes)", n)
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(conn, payload); err != nil {
		return st, err
	}
	if head[0] != 0 {
		return st, errors.New(string(payload))
	}
	err := json.Unmarshal(payload, &st)
	return st, err
}

const keepAliveUsage = `Usage: drivetek-connect-client --keepalive [status|pause|resume]

  status  show whether Always-On is on and what it is doing (the default)
  pause   turn Always-On off: nothing reconnects by itself until you connect
          in the app or resume (the tunnel is left as it is)
  resume  turn Always-On on: the app is started and connects if needed
`

// KeepAliveCommand runs `drivetek-connect-client --keepalive ...` and returns the
// exit code. Under sudo it acts for the user who ran sudo.
func KeepAliveCommand(args []string) int {
	op := keepAliveOpStatus
	if len(args) > 1 {
		fmt.Fprint(os.Stderr, keepAliveUsage)
		return 2
	}
	if len(args) == 1 {
		switch args[0] {
		case "status":
		case "pause":
			op = keepAliveOpPause
		case "resume":
			op = keepAliveOpResume
		case "-h", "--help", "help":
			fmt.Print(keepAliveUsage)
			return 0
		default:
			fmt.Fprint(os.Stderr, keepAliveUsage)
			return 2
		}
	}
	uid := uint32(os.Getuid())
	if uid == 0 {
		if s, err := strconv.ParseUint(os.Getenv("SUDO_UID"), 10, 32); err == nil {
			uid = uint32(s)
		}
	}
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: daemonSocketPath(), Net: "unix"})
	if err != nil {
		fmt.Fprintf(os.Stderr, "Can't reach the Drivetek Connect background service: %v\n", err)
		return 1
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	st, err := keepAliveRequest(conn, uid, op)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Always-On: %v\n", err)
		return 1
	}
	switch op {
	case keepAliveOpPause:
		fmt.Println("Always-On paused. Drivetek Connect won't reconnect by itself until you connect in the app or run `drivetek-connect-client --keepalive resume`. The tunnel is left as it is.")
	case keepAliveOpResume:
		fmt.Println("Always-On resumed. Drivetek Connect starts and connects by itself when needed.")
	}
	fmt.Print(st.text(time.Now()))
	return 0
}

func (st KeepAliveStatus) text(now time.Time) string {
	var b strings.Builder
	onOff := "paused"
	if st.AlwaysOn {
		onOff = "on"
	}
	from := map[string]string{
		keepAliveSourceDefault: "the default",
		keepAliveSourceApp:     "set in the app",
		keepAliveSourceShell:   "set from the shell",
		keepAliveSourceRestart: "kept from before a restart",
	}[st.Source]
	if from == "" {
		from = st.Source
	}
	if !st.Changed.IsZero() {
		from += ", " + st.Changed.Local().Format("2006-01-02 15:04")
	}
	yesNo := func(v bool, yes, no string) string {
		if v {
			return yes
		}
		return no
	}
	fmt.Fprintf(&b, "Always-On: %s (%s)\n", onOff, from)
	fmt.Fprintf(&b, "App:       %s\n", yesNo(st.AppRunning, "running", "not running"))
	fmt.Fprintf(&b, "Tunnel:    %s\n", yesNo(st.TunnelUp, "up", "down"))
	state := st.State
	if st.AlwaysOn && st.Failures > 0 {
		state += fmt.Sprintf(" (%d failed tries", st.Failures)
		if !st.NextTry.IsZero() && st.NextTry.After(now) {
			state += fmt.Sprintf(", next in %v", st.NextTry.Sub(now).Round(time.Second))
		}
		state += ")"
	}
	fmt.Fprintf(&b, "Keepalive: %s\n", state)
	return b.String()
}
