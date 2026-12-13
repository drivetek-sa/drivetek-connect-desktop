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
