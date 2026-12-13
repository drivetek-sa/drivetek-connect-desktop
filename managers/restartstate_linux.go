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
// the daemon, which closes every UI and stops every tunnel, and Always-On only
// lives in the daemon's memory. So the daemon saves who had a UI open and who
// had Always-On when it stops, and the next daemon started in the same boot
// restores Always-On and reopens those UIs; each UI then resumes its tunnel
// as after an Always-On relaunch. The in-app updater has its own record
// (updater.RestartUIFile); both are merged on startup.
//
// The boot ID keeps a state saved at shutdown from reconnecting anyone at the
// next boot: there, open-at-login and connect-at-login decide as before.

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

	alwaysOnUsersLock.Lock()
	var alwaysOn []uint32
	for key, on := range alwaysOnUsers {
		if uid, err := strconv.ParseUint(key, 10, 32); on && err == nil && uid != 0 {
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

// restoreRestartState restores Always-On from the state the last daemon saved
// and returns the UIs to reopen. Call it before UIs can attach, so a UI that
// starts meanwhile sees Always-On and resumes its tunnel.
//
// Always-On is also saved per user (keepalive_linux.go), so this only adds
// something after an upgrade from a version that kept it in memory: a user
// whose UI was open with Always-On off keeps it off instead of getting the
// default (on).
func restoreRestartState() []uint32 {
	uis, alwaysOn := readRestartState(restartStateFile, currentBootID())
	for _, uid := range alwaysOn {
		setUserAlwaysOn(strconv.FormatUint(uint64(uid), 10), true, keepAliveSourceRestart)
	}
	for _, uid := range uis {
		if !slices.Contains(alwaysOn, uid) {
			saveAlwaysOnIfUnset(uid, false, keepAliveSourceRestart)
		}
	}
	reopen := sortedUIDs(append(uis, alwaysOn...))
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
