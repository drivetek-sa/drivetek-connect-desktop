package managers

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestRestartStateRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "restart-state.json")
	state := restartState{BootID: "boot-a", UIs: []uint32{1000, 1001}, AlwaysOn: []uint32{1000}}
	if err := writeRestartState(path, state); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("state file: %v, mode %v", err, info.Mode())
	}

	uis, alwaysOn := readRestartState(path, "boot-a")
	if !slices.Equal(uis, []uint32{1000, 1001}) || !slices.Equal(alwaysOn, []uint32{1000}) {
		t.Fatalf("got UIs %v, Always-On %v", uis, alwaysOn)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the state was not consumed: %v", err)
	}
	if uis, alwaysOn := readRestartState(path, "boot-a"); uis != nil || alwaysOn != nil {
		t.Fatalf("a second read returned UIs %v, Always-On %v", uis, alwaysOn)
	}
}

func TestRestartStateFromAnotherBootIsIgnored(t *testing.T) {
	path := filepath.Join(t.TempDir(), "restart-state.json")
	if err := writeRestartState(path, restartState{BootID: "boot-a", AlwaysOn: []uint32{1000}}); err != nil {
		t.Fatal(err)
	}
	if uis, alwaysOn := readRestartState(path, "boot-b"); uis != nil || alwaysOn != nil {
		t.Fatalf("got UIs %v, Always-On %v from another boot", uis, alwaysOn)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("a stale state was left behind: %v", err)
	}
}

func TestEmptyRestartStateRemovesTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "restart-state.json")
	if err := writeRestartState(path, restartState{BootID: "boot-a", UIs: []uint32{1000}}); err != nil {
		t.Fatal(err)
	}
	if err := writeRestartState(path, restartState{BootID: "boot-a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("an empty state left the file: %v", err)
	}
}

func TestSortedUIDs(t *testing.T) {
	got := sortedUIDs([]uint32{1001, 0, 1000, 1001})
	if !slices.Equal(got, []uint32{1000, 1001}) {
		t.Fatalf("got %v", got)
	}
}

// Upgrading from the version that kept Always-On only in memory: its restart
// state says who had it on; a user whose UI was open with it off keeps it off
// rather than getting the default, and a saved value is never overwritten.
func TestRestoreRestartStateSeedsSavedAlwaysOn(t *testing.T) {
	boot := currentBootID()
	if boot == "" {
		t.Skip("no boot ID")
	}
	useTempKeepAlive(t)
	oldFile := restartStateFile
	restartStateFile = filepath.Join(t.TempDir(), "restart-state.json")
	t.Cleanup(func() { restartStateFile = oldFile })

	setUserAlwaysOn("1002", true, keepAliveSourceShell)
	forgetAlwaysOn()
	state := restartState{BootID: boot, UIs: []uint32{1000, 1001, 1002}, AlwaysOn: []uint32{1000}}
	if err := writeRestartState(restartStateFile, state); err != nil {
		t.Fatal(err)
	}
	reopen := restoreRestartState()
	pendingRestartUIsLock.Lock()
	pendingRestartUIs = nil
	pendingRestartUIsLock.Unlock()
	if !slices.Equal(reopen, []uint32{1000, 1001, 1002}) {
		t.Fatalf("reopen %v", reopen)
	}
	forgetAlwaysOn()
	if !userAlwaysOn("1000") || userAlwaysOn("1001") || !userAlwaysOn("1002") {
		t.Fatalf("Always-On after restore: 1000 %v, 1001 %v, 1002 %v",
			userAlwaysOn("1000"), userAlwaysOn("1001"), userAlwaysOn("1002"))
	}
	if rec, _ := readKeepAliveRecord("1002"); rec.Source != keepAliveSourceShell {
		t.Fatalf("restore overwrote a saved value: %+v", rec)
	}
}

// useTempRestartState points the restart state at a temporary file for the
// test, and clears the pending reopen list it leaves behind.
func useTempRestartState(t *testing.T) {
	t.Helper()
	if currentBootID() == "" {
		t.Skip("no boot ID")
	}
	useTempKeepAlive(t)
	oldFile := restartStateFile
	restartStateFile = filepath.Join(t.TempDir(), "restart-state.json")
	t.Cleanup(func() {
		restartStateFile = oldFile
		pendingRestartUIsLock.Lock()
		pendingRestartUIs = nil
		pendingRestartUIsLock.Unlock()
	})
	forgetAlwaysOn()
}

// `--keepalive status` from a user who never opened the app caches the
// default (on) in memory; a restart must not turn that into a saved Always-On
// and start the app for them.
func TestRestartDoesNotAdoptUsersOnlyAskedAbout(t *testing.T) {
	useTempRestartState(t)
	_ = keepAliveSupervisor.status(1005)
	saveRestartState()
	forgetAlwaysOn()

	if reopen := restoreRestartState(); len(reopen) != 0 {
		t.Fatalf("reopen %v", reopen)
	}
	if rec, ok := readKeepAliveRecord("1005"); ok {
		t.Fatalf("uid 1005 got a saved Always-On: %+v", rec)
	}
}

// A saved Always-On wins over the restart state's list, so a restart never
// undoes a pause, and a paused user whose UI was closed isn't reopened.
func TestRestartKeepsASavedPause(t *testing.T) {
	useTempRestartState(t)
	setUserAlwaysOn("1003", false, keepAliveSourceShell)
	forgetAlwaysOn()
	state := restartState{BootID: currentBootID(), AlwaysOn: []uint32{1003}}
	if err := writeRestartState(restartStateFile, state); err != nil {
		t.Fatal(err)
	}

	if reopen := restoreRestartState(); len(reopen) != 0 {
		t.Fatalf("reopen %v", reopen)
	}
	forgetAlwaysOn()
	if userAlwaysOn("1003") {
		t.Fatal("the restart turned a saved pause back on")
	}
	if rec, _ := readKeepAliveRecord("1003"); rec.Source != keepAliveSourceShell {
		t.Fatalf("the restart overwrote the saved record: %+v", rec)
	}
}

// A user whose Always-On is saved on is listed and reopened after a restart.
func TestRestartReopensSavedAlwaysOnUsers(t *testing.T) {
	useTempRestartState(t)
	setUserAlwaysOn("1004", true, keepAliveSourceApp)
	saveRestartState()
	forgetAlwaysOn()

	if reopen := restoreRestartState(); !slices.Equal(reopen, []uint32{1004}) {
		t.Fatalf("reopen %v", reopen)
	}
}
