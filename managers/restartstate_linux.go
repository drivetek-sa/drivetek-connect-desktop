package managers

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/fosrl/newt/logger"
	"github.com/t1nk333r/drivetek-connect-desktop/config"
)

// A package upgrade (pacman -U, apt, dnf) or any other service restart stops
// the daemon, which closes every UI and stops every tunnel. So the daemon
// saves who had a UI open and who had Always-On when it stops, and the next
// daemon started in the same boot reopens those UIs at once; each UI then
// resumes its tunnel as after an Always-On relaunch. The in-app updater has
// its own record (updater.RestartUIFile); both are merged on startup.
//
// Always-On itself is saved per user and survives reboots
// (keepalive_linux.go), and the keepalive starts the UI whenever it is
// needed, so the restart state only speeds up the reopen. Its Always-On list
// matters only when the stopping daemon is a version from before the
// keepalive, which kept Always-On in memory: restoring seeds the saved value
// of users who have none yet and never changes a saved one.
//
// The boot ID keeps a state saved at shutdown from reopening anything at the
// next boot; the keepalive covers that.

var restartStateFile = filepath.Join(config.GetProgramDataDir(), "restart-state.json")

const bootIDFile = "/proc/sys/kernel/random/boot_id"

type restartState struct {
	BootID   string   `json:"bootId"`
	UIs      []uint32 `json:"uis,omitempty"`
	AlwaysOn []uint32 `json:"alwaysOn,omitempty"`
}

var (
	// pendingRestartUIs holds the UIs a restart state asked to reopen until
	// they are reopened, so a daemon stopped again before then (a staged
	// update installed at startup) passes them on.
	pendingRestartUIs     []uint32
	pendingRestartUIsLock sync.Mutex
)

func currentBootID() string {
	data, err := os.ReadFile(bootIDFile)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// saveRestartState records the open UIs and Always-On users as the daemon
// stops. Call it after setting daemonStopping and before stopping tunnels, so
// UIs reacting to the stop can't change what is saved.
func saveRestartState() {
	attachedUIsLock.Lock()
	uis := make([]uint32, 0, len(attachedUIs))
	for uid := range attachedUIs {
		uis = append(uis, uid)
	}
	attachedUIsLock.Unlock()
	pendingRestartUIsLock.Lock()
	uis = append(uis, pendingRestartUIs...)
	pendingRestartUIsLock.Unlock()

	// Only users whose Always-On is saved: the in-memory map also caches the
	// default for users who were merely asked about (`--keepalive status`),
	// and they must not come back as Always-On users after the restart.
	alwaysOnUsersLock.Lock()
	var alwaysOn []uint32
	for key, on := range alwaysOnUsers {
		uid, err := strconv.ParseUint(key, 10, 32)
		if !on || err != nil || uid == 0 {
			continue
		}
		if rec, ok := readKeepAliveRecord(key); ok && rec.AlwaysOn {
			alwaysOn = append(alwaysOn, uint32(uid))
		}
	}
	alwaysOnUsersLock.Unlock()

	state := restartState{BootID: currentBootID(), UIs: sortedUIDs(uis), AlwaysOn: sortedUIDs(alwaysOn)}
	if err := writeRestartState(restartStateFile, state); err != nil {
		logger.Error("Failed to save the restart state: %v", err)
		return
	}
	if len(state.UIs) > 0 || len(state.AlwaysOn) > 0 {
		logger.Info("Saved restart state: UIs %v, Always-On %v", state.UIs, state.AlwaysOn)
	}
}

func writeRestartState(path string, state restartState) error {
	if state.BootID == "" || (len(state.UIs) == 0 && len(state.AlwaysOn) == 0) {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// readRestartState consumes the state at path. It returns nothing when there
// is none, it can't be read, or it was saved in another boot.
func readRestartState(path, bootID string) (uis, alwaysOn []uint32) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil
	}
	if err := os.Remove(path); err != nil {
		logger.Error("Failed to remove %s: %v", path, err)
	}
	var state restartState
	if err := json.Unmarshal(data, &state); err != nil {
		logger.Error("Ignoring an unreadable restart state: %v", err)
		return nil, nil
	}
	if bootID == "" || state.BootID != bootID {
		logger.Info("Ignoring a restart state from an earlier boot")
		return nil, nil
	}
	return sortedUIDs(state.UIs), sortedUIDs(state.AlwaysOn)
}

// restoreRestartState reads the state the last daemon saved and returns the
// UIs to reopen: the ones that were open, and the Always-On users'. Call it
// before UIs can attach, so a UI that starts meanwhile sees Always-On and
// resumes its tunnel.
//
// After an upgrade from a version that kept Always-On in memory, it seeds the
// saved Always-On of users who have none: on for the state's Always-On users,
// off for a user whose UI was open with it off (instead of the default, on).
// A saved value always wins, so a restart never undoes a pause.
func restoreRestartState() []uint32 {
	uis, alwaysOn := readRestartState(restartStateFile, currentBootID())
	reopen := slices.Clone(uis)
	for _, uid := range alwaysOn {
		saveAlwaysOnIfUnset(uid, true, keepAliveSourceRestart)
		if userAlwaysOn(strconv.FormatUint(uint64(uid), 10)) {
			reopen = append(reopen, uid)
		}
	}
	for _, uid := range uis {
		if !slices.Contains(alwaysOn, uid) {
			saveAlwaysOnIfUnset(uid, false, keepAliveSourceRestart)
		}
	}
	reopen = sortedUIDs(reopen)
	if len(reopen) > 0 {
		logger.Info("Restored the state from before the restart: reopening UIs %v, Always-On %v", reopen, alwaysOn)
	}
	pendingRestartUIsLock.Lock()
	pendingRestartUIs = reopen
	pendingRestartUIsLock.Unlock()
	return reopen
}

// sortedUIDs returns uids sorted, without duplicates or root.
func sortedUIDs(uids []uint32) []uint32 {
	out := slices.DeleteFunc(slices.Clone(uids), func(uid uint32) bool { return uid == 0 })
	slices.Sort(out)
	return slices.Compact(out)
}
