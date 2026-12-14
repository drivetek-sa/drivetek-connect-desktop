package managers

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/fosrl/newt/logger"
	"github.com/t1nk333r/drivetek-connect-desktop/config"
	"github.com/t1nk333r/drivetek-connect-desktop/updater"
	"golang.org/x/sys/unix"
)

// The Linux daemon runs as root under systemd. Unlike the Windows service it
// doesn't start the UI: the UI starts in the user's session (app menu or
// autostart) and attaches over a Unix socket. The daemon checks the caller's
// UID with SO_PEERCRED, then hands it the same three pipes the Windows
// service gives the UI process, so the IPC protocol is shared.

// Requests a client sends as the first byte on the socket.
const (
	daemonRequestAttachUI byte = 'U' // reply: attachStatus, plus pipe FDs on success
	daemonRequestUIAction byte = 'A' // followed by a uint32 UIAction; reply: 0 delivered, 1 no UI
	// daemonRequestCLISecrets serves the Drivetek Connect CLI's companion mode. It is
	// followed by a uint32 UID, then the request in cli_secrets.go. The UID
	// must be the caller's own, except that root (the CLI under sudo) may
	// name the user it acts for.
	daemonRequestCLISecrets byte = 'S'
	// daemonRequestUpdateStatus asks whether an update is being installed, for
	// a UI told attachUpdating. Reply: 0 ready, 1 still installing.
	daemonRequestUpdateStatus byte = 'Q'
	// daemonRequestKeepAlive serves `drivetek-connect-client --keepalive`. It is
	// followed by a uint32 UID and an operation byte (keepalive_linux.go);
	// the UID rule is daemonRequestCLISecrets's.
	daemonRequestKeepAlive byte = 'K'
)

// Replies to daemonRequestAttachUI.
const (
	attachOK             byte = 0
	attachAlreadyRunning byte = 1
	attachFailed         byte = 2
	// attachUpdating means an update is being installed. The UI waits for it
	// with daemonRequestUpdateStatus, then starts again on the new version.
	attachUpdating byte = 3
)

// daemonSocketPath is where the daemon listens. Any local user may connect;
// requests are checked against the caller's UID.
func daemonSocketPath() string {
	return filepath.Join(config.RuntimeDir(), "manager.sock")
}

type attachedUI struct {
	done chan struct{}
	// subject names the UI process to polkit: "pid,start-time,uid".
	subject string
}

var (
	attachedUIs     = make(map[uint32]*attachedUI)
	attachedUIsLock sync.Mutex
	daemonStopping  bool
)

// Run runs the daemon until SIGTERM or SIGINT.
func Run() error {
	logger.Info("Drivetek Connect daemon starting")
	if os.Geteuid() != 0 {
		return errors.New("the daemon must run as root")
	}

	runtimeDir := config.RuntimeDir()
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", runtimeDir, err)
	}
	if err := os.Chmod(runtimeDir, 0o755); err != nil {
		return err
	}
	socketPath := daemonSocketPath()
	if err := os.Remove(socketPath); err != nil && !os.IsNotExist(err) {
		return err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socketPath, Net: "unix"})
	if err != nil {
		return fmt.Errorf("listen on %s: %w", socketPath, err)
	}
	listener.SetUnlinkOnClose(true)
	if err := os.Chmod(socketPath, 0o666); err != nil {
		listener.Close()
		return err
	}

	// Before any UI can attach: a UI that starts now must see the restored
	// Always-On to resume its tunnel.
	reopenUIs := restoreRestartState()

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)

	go func() {
		for {
			conn, err := listener.AcceptUnix()
			if err != nil {
				if !errors.Is(err, net.ErrClosed) {
					logger.Error("Daemon: accept failed: %v", err)
				}
				return
			}
			acceptDaemonConn(conn)
		}
	}()
	logger.Info("Drivetek Connect daemon listening on %s", socketPath)
	// An update downloaded before the daemon last stopped is installed before
	// any UI starts, as the Windows service does; UIs that start meanwhile wait.
	loadStagedUpdate()
	go func() {
		if !installStagedUpdate(0, false, func([]uint32) { restartUIsAfterUpdate(reopenUIs) }) {
			restartUIsAfterUpdate(reopenUIs)
		}
	}()
	go checkForUpdates()
	startKeepAlive()

	sig := <-signals
	logger.Info("Drivetek Connect daemon stopping on %v", sig)
	attachedUIsLock.Lock()
	daemonStopping = true
	attachedUIsLock.Unlock()
	saveRestartState()
	listener.Close()
	IPCServerNotifyManagerStopping()
	stopAllTunnelProcesses()
	logger.Info("Drivetek Connect daemon stopped")
	return nil
}

// Concurrent daemon socket requests: in all, and from one UID, so one user
// can't use up the slots and lock the others out.
const (
	maxDaemonConns       = 128
	maxDaemonConnsPerUID = 16
)

var (
	daemonConnSlots   = make(chan struct{}, maxDaemonConns)
	daemonConnsByUID  = make(map[uint32]int)
	daemonConnsByLock sync.Mutex
)

// daemonFirstByteTimeout is how long a client has to send its request byte.
const daemonFirstByteTimeout = time.Second

// acceptDaemonConn admits a connection, or closes it, without waiting on
// anything: it runs on the accept loop, so a slow step here would hold up
// every client. Any local user can connect, so the caller's UID must be
// within its per-UID allowance, then within the global one. A UID already
// known to have no passwd entry is refused at once. Any other UID not in
// the cache needs a lookup slot, taken here without waiting: when all
// maxConcurrentUIDLookups are busy the connection is closed, so requests
// waiting on a slow NSS lookup can't pile up and hold the global slots. The
// lookup itself runs on the request's own goroutine (handleDaemonConn). Each
// admitted request holds a goroutine for up to 10 s plus that lookup.
func acceptDaemonConn(conn *net.UnixConn) {
	uid, pid, err := peerCred(conn)
	if err != nil {
		logger.Error("Daemon: failed to read peer credentials: %v", err)
		conn.Close()
		return
	}
	// A process in a user namespace shows up as a host subordinate UID
	// (100000 and up) with no passwd entry; refusing those it has asked
	// about lately keeps its 65536 UIDs from each taking a global slot
	// while being looked up again.
	lookup := false
	if uid != 0 {
		known, cached := cachedUIDKnown(uid, time.Now())
		if cached && !known {
			conn.Close()
			return
		}
		// A known user whose answer expired is let in without a slot and
		// looked up again on the request's own goroutine (handleDaemonConn
		// via localUIDKnown, which waits for a slot), so only UIDs never seen
		// before compete for the slots taken here.
		if !cached && !knownUIDExpired(uid) {
			select {
			case uidLookupSlots <- struct{}{}:
				lookup = true
			default:
				conn.Close()
				return
			}
		}
	}
	releaseLookup := func() {
		if lookup {
			<-uidLookupSlots
		}
	}
	daemonConnsByLock.Lock()
	if daemonConnsByUID[uid] >= maxDaemonConnsPerUID {
		daemonConnsByLock.Unlock()
		releaseLookup()
		conn.Close()
		return
	}
	daemonConnsByUID[uid]++
	daemonConnsByLock.Unlock()
	releaseUID := func() {
		daemonConnsByLock.Lock()
		if daemonConnsByUID[uid]--; daemonConnsByUID[uid] <= 0 {
			delete(daemonConnsByUID, uid)
		}
		daemonConnsByLock.Unlock()
	}
	select {
	case daemonConnSlots <- struct{}{}:
		go func() {
			defer func() { <-daemonConnSlots }()
			defer releaseUID()
			handleDaemonConn(conn, uid, pid, lookup)
		}()
	default:
		releaseUID()
		releaseLookup()
		conn.Close()
	}
}

// How long a UID's passwd lookup is remembered. An account that exists
// stays for a while; "no such user" only briefly, since NSS (LDAP, SSSD) may
// not have been up yet when it was asked.
const (
	uidKnownTTL   = time.Minute
	uidUnknownTTL = 5 * time.Second
)

// maxUIDLookups bounds the remembered lookups. When the cache is full, the
// oldest "no such user" answer goes; a known user is dropped only if every
// entry is a known one, and then the oldest.
const maxUIDLookups = 4096

// maxConcurrentUIDLookups bounds the NSS lookups running at once, so many
// new UIDs connecting together can't pile up on a slow directory.
const maxConcurrentUIDLookups = 4

type uidLookup struct {
	known bool
	at    time.Time
}

// fresh reports whether the remembered answer still holds at now.
func (l uidLookup) fresh(now time.Time) bool {
	ttl := uidUnknownTTL
	if l.known {
		ttl = uidKnownTTL
	}
	return now.Sub(l.at) < ttl
}

var (
	uidLookups     = make(map[uint32]uidLookup)
	uidLookupsLock sync.Mutex
	uidLookupSlots = make(chan struct{}, maxConcurrentUIDLookups)
)

// cachedUIDKnown returns the remembered answer for uid, if it is fresh.
func cachedUIDKnown(uid uint32, now time.Time) (known, cached bool) {
	uidLookupsLock.Lock()
	defer uidLookupsLock.Unlock()
	l, ok := uidLookups[uid]
	if !ok || !l.fresh(now) {
		return false, false
	}
	return l.known, true
}

// knownUIDExpired reports whether uid was a known user when last looked up
// but that answer is no longer fresh.
func knownUIDExpired(uid uint32) bool {
	uidLookupsLock.Lock()
	defer uidLookupsLock.Unlock()
	l, ok := uidLookups[uid]
	return ok && l.known && !l.fresh(time.Now())
}

// rememberUIDLookup records the answer for uid, made at now.
func rememberUIDLookup(uid uint32, known bool, now time.Time) {
	uidLookupsLock.Lock()
	defer uidLookupsLock.Unlock()
	if _, ok := uidLookups[uid]; !ok && len(uidLookups) >= maxUIDLookups {
		evictUIDLookups(now)
	}
	uidLookups[uid] = uidLookup{known: known, at: now}
}

// evictUIDLookups makes room for one entry in the full cache (uidLookupsLock
// held) without forgetting the users who are known: the oldest "no such
// user" answer goes, and only if there is none, the oldest entry. One entry
// at a time, so a flood of unknown UIDs can't clear the others' answers and
// have them all looked up again.
func evictUIDLookups(now time.Time) {
	var oldest uint32
	var oldestAt time.Time
	found, foundUnknown := false, false
	for uid, l := range uidLookups {
		switch {
		case !l.known && (!foundUnknown || l.at.Before(oldestAt)):
			oldest, oldestAt, found, foundUnknown = uid, l.at, true, true
		case !foundUnknown && (!found || l.at.Before(oldestAt)):
			oldest, oldestAt, found = uid, l.at, true
		}
	}
	if found {
		delete(uidLookups, oldest)
	}
}

// lookupUID asks NSS whether uid has a passwd entry; ok is false when the
// lookup itself failed (NSS unavailable). Replaced in tests.
var lookupUID = func(uid uint32) (known, ok bool) {
	_, err := user.LookupId(strconv.FormatUint(uint64(uid), 10))
	var unknown user.UnknownUserIdError
	if err != nil && !errors.As(err, &unknown) {
		logger.Error("Daemon: looking up uid %d failed: %v", uid, err)
		return false, false
	}
	return err == nil, true
}

// resolveUID reports whether uid has a passwd entry, for a caller holding
// a uidLookupSlots slot. Only an account that is definitely unknown counts
// as such: a failed lookup lets the caller in and is not remembered. A UID
// in a range handed to user namespaces, containers or dynamic service users
// (uidNeedsLoginRecord) also needs a logind user record: NSS modules such as
// nss-systemd give those passwd entries too, and none is a person.
func resolveUID(uid uint32) bool {
	// Another request may have looked it up meanwhile.
	if known, cached := cachedUIDKnown(uid, time.Now()); cached {
		return known
	}
	known, ok := lookupUID(uid)
	if !ok {
		return true
	}
	if known && uidNeedsLoginRecord(uid) && !uidHasLoginRecord(uid) {
		logger.Debug("Daemon: refusing uid %d: a namespace, container or dynamic UID with no logind user", uid)
		known = false
	}
	rememberUIDLookup(uid, known, time.Now())
	if !known {
		// Debug: a user namespace can bring tens of thousands of these.
		logger.Debug("Daemon: refusing uid %d, which has no passwd entry", uid)
	}
	return known
}

// systemd's UID ranges (systemd's UIDS-GIDS.md, userdb dispositions
// "dynamic" and "container"): DynamicUser= services and nspawn containers.
const (
	dynamicUIDFirst   = 61184
	dynamicUIDLast    = 65519
	containerUIDFirst = 524288
	containerUIDLast  = 1879048191
)

// uidNeedsLoginRecord reports whether uid falls in a subordinate range in
// /etc/subuid or in systemd's dynamic or container ranges.
func uidNeedsLoginRecord(uid uint32) bool {
	if (uid >= dynamicUIDFirst && uid <= dynamicUIDLast) || (uid >= containerUIDFirst && uid <= containerUIDLast) {
		return true
	}
	return inSubordinateRange(uid, subordinateRanges())
}

// uidHasLoginRecord reports whether logind has a user record for uid, which
// it has while they have a session (or linger). When logind can't be asked
// the answer is no, so a doubtful UID is refused. Replaced in tests.
var uidHasLoginRecord = func(uid uint32) bool {
	props := loginctlProperties("show-user", strconv.FormatUint(uint64(uid), 10), "UID")
	return props["UID"] == strconv.FormatUint(uint64(uid), 10)
}

// localUIDKnown reports whether uid has a passwd entry (see resolveUID). At
// most maxConcurrentUIDLookups lookups run at once; here the rest wait their
// turn (the accept path doesn't wait: acceptDaemonConn). Replaced in tests.
var localUIDKnown = func(uid uint32) bool {
	if uid == 0 {
		return true
	}
	if known, cached := cachedUIDKnown(uid, time.Now()); cached {
		return known
	}
	uidLookupSlots <- struct{}{}
	defer func() { <-uidLookupSlots }()
	return resolveUID(uid)
}

// handleDaemonConn serves one request. lookup means acceptDaemonConn took a
// uidLookupSlots slot for this UID, which is given back once it is looked up.
func handleDaemonConn(conn *net.UnixConn, uid uint32, pid int32, lookup bool) {
	defer conn.Close()
	// Only real accounts are served (see acceptDaemonConn).
	var known bool
	if lookup {
		known = resolveUID(uid)
		<-uidLookupSlots
	} else {
		known = localUIDKnown(uid)
	}
	if !known {
		return
	}
	deadline := time.Now().Add(10 * time.Second)
	_ = conn.SetDeadline(deadline)
	// The request byte comes at once; a client that holds the connection
	// open without sending it gives up its slot quickly.
	_ = conn.SetReadDeadline(time.Now().Add(daemonFirstByteTimeout))
	var request [1]byte
	if _, err := conn.Read(request[:]); err != nil {
		return
	}
	_ = conn.SetReadDeadline(deadline)
	switch request[0] {
	case daemonRequestAttachUI:
		attachUI(conn, uid, pid)
	case daemonRequestUpdateStatus:
		reply := byte(0)
		if stagedUpdateInstalling() {
			reply = 1
		}
		_, _ = conn.Write([]byte{reply})
	case daemonRequestUIAction:
		var action uint32
		if err := binary.Read(conn, binary.LittleEndian, &action); err != nil {
			return
		}
		reply := byte(1)
		if uiAttached(uid) {
			logger.Info("UI action %d requested for uid %d", action, uid)
			IPCServerNotifyUIAction(uid, UIAction(action))
			reply = 0
		}
		_, _ = conn.Write([]byte{reply})
	case daemonRequestCLISecrets:
		var forUID uint32
		if err := binary.Read(conn, binary.LittleEndian, &forUID); err != nil {
			return
		}
		if uid != 0 && forUID != uid {
			logger.Error("Daemon: uid %d asked for the CLI secrets of uid %d", uid, forUID)
			writeCLISecretsResponse(conn, cliSecretsStatusError, []byte("permission denied"))
			return
		}
		serveCLISecrets(conn, strconv.FormatUint(uint64(forUID), 10))
	case daemonRequestKeepAlive:
		var forUID uint32
		if err := binary.Read(conn, binary.LittleEndian, &forUID); err != nil {
			return
		}
		var op [1]byte
		if _, err := io.ReadFull(conn, op[:]); err != nil {
			return
		}
		if uid != 0 && forUID != uid {
			logger.Error("Daemon: uid %d asked to change Always-On for uid %d", uid, forUID)
			writeKeepAliveReply(conn, 1, []byte("permission denied"))
			return
		}
		// Root may name any UID; save Always-On only for real accounts.
		if !localUIDKnown(forUID) {
			writeKeepAliveReply(conn, 1, []byte("no such user"))
			return
		}
		serveKeepAlive(conn, forUID, op[0])
	default:
		logger.Error("Daemon: unknown request %q from uid %d", request[0], uid)
	}
}

// peerCred returns the UID and PID of the process on the other end of conn.
func peerCred(conn *net.UnixConn) (uid uint32, pid int32, err error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, 0, err
	}
	var cred *unix.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return 0, 0, err
	}
	if credErr != nil {
		return 0, 0, credErr
	}
	return cred.Uid, cred.Pid, nil
}

func uiAttached(uid uint32) bool {
	attachedUIsLock.Lock()
	defer attachedUIsLock.Unlock()
	_, ok := attachedUIs[uid]
	return ok
}

// attachUI connects a UI process to the IPC server. Each user gets one UI;
// a second one is told the first is running.
func attachUI(conn *net.UnixConn, uid uint32, pid int32) {
	// Only a real account gets a UI record (and a saved Always-On).
	if !localUIDKnown(uid) {
		_, _ = conn.Write([]byte{attachFailed})
		return
	}
	attachedUIsLock.Lock()
	if daemonStopping {
		attachedUIsLock.Unlock()
		_, _ = conn.Write([]byte{attachFailed})
		return
	}
	if _, ok := attachedUIs[uid]; ok {
		attachedUIsLock.Unlock()
		_, _ = conn.Write([]byte{attachAlreadyRunning})
		return
	}
	// With automatic downloads on, a staged update is installed when the UI
	// launches unless another user's UI or tunnel is running, as on Windows
	// (installStagedUpdate checks the tunnels).
	if stagedUpdateInstalling() || (len(attachedUIs) == 0 && installStagedUpdate(uid, false, nil)) {
		attachedUIsLock.Unlock()
		logger.Info("UI for uid %d is waiting for an update to install", uid)
		_, _ = conn.Write([]byte{attachUpdating})
		return
	}
	ui := &attachedUI{done: make(chan struct{}), subject: polkitSubject(pid, uid)}
	attachedUIs[uid] = ui
	attachedUIsLock.Unlock()

	detach := func() {
		attachedUIsLock.Lock()
		if attachedUIs[uid] == ui {
			delete(attachedUIs, uid)
		}
		attachedUIsLock.Unlock()
		close(ui.done)
	}

	pipes, err := newIPCPipes()
	if err != nil {
		logger.Error("Daemon: failed to create IPC pipes for uid %d: %v", uid, err)
		_, _ = conn.Write([]byte{attachFailed})
		detach()
		return
	}
	rights := unix.UnixRights(int(pipes.theirReader.Fd()), int(pipes.theirWriter.Fd()), int(pipes.theirEvents.Fd()))
	_, _, err = conn.WriteMsgUnix([]byte{attachOK}, rights, nil)
	pipes.closeTheirs()
	if err != nil {
		logger.Error("Daemon: failed to pass IPC pipes to uid %d: %v", uid, err)
		pipes.closeOurs()
		detach()
		return
	}

	key := strconv.FormatUint(uint64(uid), 10)
	logger.Info("UI attached for uid %d", uid)
	keepAliveNoteAttached(uid)
	done := IPCServerListen(pipes.ourReader, pipes.ourWriter, pipes.ourEvents, tokenForUID(uid), key, uid)
	go func() {
		<-done
		pipes.closeOurs()
		detach()
		logger.Info("UI detached for uid %d", uid)
		if !installStagedUpdateAfterQuit(uid, key) {
			keepAliveUIDetached(uid)
		}
	}()
}

// userKeyForSession returns the user key (the UID as a string) for a
// "session", which on Linux is a UID, for installStagedUpdate's check that
// no other user is using the app.
func userKeyForSession(uid uint32) string {
	return strconv.FormatUint(uint64(uid), 10)
}

// quitSignOutGrace is how long after a UI goes away the daemon waits before
// asking logind whether its user signed out, which also closes the UI.
const quitSignOutGrace = 2 * time.Second

// installStagedUpdateAfterQuit installs a silently downloaded update once the
// user quits Drivetek Connect, if no other UI is running, as on Windows. Sign-out and
// Always-On (which relaunches the UI, so the launch installs it) don't count.
// It reports whether an install started.
func installStagedUpdateAfterQuit(uid uint32, key string) bool {
	attachedUIsLock.Lock()
	stopping := daemonStopping
	attachedUIsLock.Unlock()
	if stopping || userAlwaysOn(key) {
		return false
	}
	updateLock.Lock()
	hasStaged := stagedUpdate != nil
	updateLock.Unlock()
	if !hasStaged {
		return false
	}
	time.Sleep(quitSignOutGrace)
	if !userSignedIn(uid) {
		logger.Info("uid %d signed out; not installing the downloaded update now", uid)
		return false
	}
	attachedUIsLock.Lock()
	defer attachedUIsLock.Unlock()
	if daemonStopping || len(attachedUIs) > 0 {
		return false
	}
	return installStagedUpdate(uid, false, nil)
}

type ipcPipes struct {
	ourReader, ourWriter, ourEvents       *os.File
	theirReader, theirWriter, theirEvents *os.File
}

func newIPCPipes() (*ipcPipes, error) {
	p := &ipcPipes{}
	var err error
	if p.ourReader, p.theirWriter, err = os.Pipe(); err != nil {
		return nil, err
	}
	if p.theirReader, p.ourWriter, err = os.Pipe(); err != nil {
		p.closeOurs()
		p.closeTheirs()
		return nil, err
	}
	if p.theirEvents, p.ourEvents, err = os.Pipe(); err != nil {
		p.closeOurs()
		p.closeTheirs()
		return nil, err
	}
	return p, nil
}

func closeFiles(files ...*os.File) {
	for _, f := range files {
		if f != nil {
			f.Close()
		}
	}
}

func (p *ipcPipes) closeOurs()   { closeFiles(p.ourReader, p.ourWriter, p.ourEvents) }
func (p *ipcPipes) closeTheirs() { closeFiles(p.theirReader, p.theirWriter, p.theirEvents) }

// launchUIForUser starts the UI as a transient unit in the user's systemd
// instance, which carries their graphical session's environment. The UI is
// told the daemon started it, so it exits quietly if one is already running.
func launchUIForUser(uid uint32) error {
	u, err := user.LookupId(strconv.FormatUint(uint64(uid), 10))
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	out, err := exec.Command("systemd-run", "--user", "--machine="+u.Username+"@.host",
		"--collect", "--quiet", "--unit=drivetek-connect-client-ui-"+strconv.FormatInt(time.Now().UnixMilli(), 10),
		"--setenv="+KeepAliveLaunchEnv+"=1", exe).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, out)
	}
	return nil
}

// holdUpdateToken returns the token for an update to use. On Linux it is a
// flag, not a handle, so there is nothing to keep open.
func holdUpdateToken(token userToken) (held uintptr, release func(), err error) {
	return token, func() {}, nil
}

// prepareUpdateRestart records whose UI is open before an update, since the
// package restarts the daemon, which closes them.
func prepareUpdateRestart() {
	attachedUIsLock.Lock()
	uids := make([]uint32, 0, len(attachedUIs))
	for uid := range attachedUIs {
		uids = append(uids, uid)
	}
	attachedUIsLock.Unlock()
	updater.CancelUIRelaunchAfterUpdate()
	for _, uid := range uids {
		if err := updater.RelaunchUIAfterUpdate(uid); err != nil {
			logger.Error("Updater: failed to record the open UI for uid %d: %v", uid, err)
		}
	}
}

// restartUIsAfterUpdate reopens the UIs that were open when an update
// started, and the extra ones the restart state asks for (see
// restartstate_linux.go), once the updated daemon is running.
func restartUIsAfterUpdate(extra []uint32) {
	uids, _ := updater.TakeUIRelaunchAfterUpdate()
	defer func() {
		pendingRestartUIsLock.Lock()
		pendingRestartUIs = nil
		pendingRestartUIsLock.Unlock()
	}()
	for _, uid := range sortedUIDs(append(uids, extra...)) {
		if uiAttached(uid) {
			continue
		}
		if !userSignedIn(uid) {
			logger.Info("Not reopening the UI for uid %d: not signed in", uid)
			continue
		}
		if err := launchUIForUser(uid); err != nil {
			logger.Error("Failed to reopen the UI for uid %d after the update: %v", uid, err)
		} else {
			logger.Info("Reopened the UI for uid %d after the update", uid)
		}
	}
}
