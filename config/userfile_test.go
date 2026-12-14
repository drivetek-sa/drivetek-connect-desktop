package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// layeredManager loads a manager for the user file at path over machine, as
// NewConfigManager does.
func layeredManager(path string, machine *Config) *ConfigManager {
	cm := &ConfigManager{configPath: path}
	cm.machine = machine
	user, err := cm.loadUserConfig()
	cm.userLoadErr = err
	if user == nil {
		user = &Config{}
	}
	cm.user = user
	cm.config = mergeConfig(machine, user)
	return cm
}

func brokenCopies(t *testing.T, dir string) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, ConfigFileName+".broken-*"))
	if err != nil {
		t.Fatal(err)
	}
	return matches
}

// A user file that can't be loaded is kept aside, never overwritten by the
// next save.
func TestSaveKeepsAnUnloadableUserFile(t *testing.T) {
	for name, content := range map[string]string{
		"truncated": `{"mtu": 1400, "dnsOverr`,
		"too large": `{"mtu": 1400, "x": "` + strings.Repeat("a", maxConfigFileSize) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, ConfigFileName)
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			cm := layeredManager(path, &Config{})
			if cm.userLoadErr == nil {
				t.Fatal("the broken file loaded")
			}
			if !cm.SetResourcesCollapsed(true) {
				t.Fatal("save failed")
			}
			copies := brokenCopies(t, dir)
			if len(copies) != 1 {
				t.Fatalf("broken copies: %v", copies)
			}
			if b, err := os.ReadFile(copies[0]); err != nil || string(b) != content {
				t.Fatalf("broken copy changed: %v", err)
			}
			if got := readUserFile(t, path); len(got) != 1 || got["resourcesCollapsed"] != true {
				t.Fatalf("user file %v", got)
			}
			// Later saves just save.
			if !cm.SetMTU(1300) || len(brokenCopies(t, dir)) != 1 {
				t.Fatal("second save")
			}
		})
	}
}

// A file that failed to load only by chance (a race with another writer)
// and reads fine at the next save gets the change applied to it.
func TestSaveRereadsAUserFileThatNowLoads(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ConfigFileName)
	if err := os.WriteFile(path, []byte(`{"mtu": 14`), 0o644); err != nil {
		t.Fatal(err)
	}
	cm := layeredManager(path, &Config{})
	if err := os.WriteFile(path, []byte(`{"mtu": 1400, "dropInbox": "laptop"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if !cm.SetResourcesCollapsed(true) {
		t.Fatal("save failed")
	}
	got := readUserFile(t, path)
	if got["mtu"] != float64(1400) || got["dropInbox"] != "laptop" || got["resourcesCollapsed"] != true {
		t.Fatalf("user file %v", got)
	}
	if copies := brokenCopies(t, dir); len(copies) != 0 {
		t.Fatalf("broken copies: %v", copies)
	}
	if cm.GetMTU() != 1400 {
		t.Fatalf("MTU %d", cm.GetMTU())
	}
}

func TestSaveIsAtomicAndKeepsNoTemporaryFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ConfigFileName)
	cm := layeredManager(path, &Config{})
	if !cm.SetMTU(1400) {
		t.Fatal("save failed")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != ConfigFileName {
		t.Fatalf("folder holds %v", entries)
	}
}

// A symlinked user file (dotfiles) is read through the link, and saving
// updates the link's target and keeps the link.
func TestUserFileSymlinkIsFollowed(t *testing.T) {
	dir := t.TempDir()
	dotfiles := filepath.Join(dir, "dotfiles")
	if err := os.Mkdir(dotfiles, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dotfiles, "dtc.json")
	if err := os.WriteFile(target, []byte(`{"mtu": 1400}`), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ConfigFileName)
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("can't make a symlink: %v", err)
	}
	cm := layeredManager(path, &Config{})
	if cm.userLoadErr != nil || cm.GetMTU() != 1400 {
		t.Fatalf("load through the link: %v, MTU %d", cm.userLoadErr, cm.GetMTU())
	}
	if !cm.SetResourcesCollapsed(true) {
		t.Fatal("save failed")
	}
	if fi, err := os.Lstat(path); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was replaced: %v", err)
	}
	if got := readUserFile(t, target); got["mtu"] != float64(1400) || got["resourcesCollapsed"] != true {
		t.Fatalf("target %v", got)
	}
	entries, _ := os.ReadDir(dotfiles)
	if len(entries) != 1 {
		t.Fatalf("dotfiles folder holds %v", entries)
	}

	// readConfigBytes keeps its rule: no links on Windows, where the manager
	// service reads users' files.
	_, err := readConfigBytes(path)
	if runtime.GOOS == "windows" && err == nil {
		t.Error("readConfigBytes followed a link on Windows")
	}
	if runtime.GOOS != "windows" && err != nil {
		t.Errorf("readConfigBytes on Linux: %v", err)
	}
	if _, err := readConfigFile(path, false); err == nil {
		t.Error("readConfigFile followed a link it shouldn't")
	}
}

// A symlinked user file whose target can't be loaded: the target is copied
// aside, the link kept, and this save and later ones update the target.
func TestSaveKeepsAnUnloadableLinkedUserFile(t *testing.T) {
	dir := t.TempDir()
	dotfiles := filepath.Join(dir, "dotfiles")
	if err := os.Mkdir(dotfiles, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dotfiles, "dtc.json")
	const broken = `{"mtu": 1400, "dnsOverr`
	if err := os.WriteFile(target, []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ConfigFileName)
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("can't make a symlink: %v", err)
	}
	cm := layeredManager(path, &Config{})
	if cm.userLoadErr == nil {
		t.Fatal("the broken file loaded")
	}
	if !cm.SetResourcesCollapsed(true) {
		t.Fatal("first save failed")
	}
	if !cm.SetMTU(1300) {
		t.Fatal("second save failed")
	}
	if fi, err := os.Lstat(path); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was replaced: %v", err)
	}
	if got := readUserFile(t, target); got["resourcesCollapsed"] != true || got["mtu"] != float64(1300) {
		t.Fatalf("target %v", got)
	}
	if fi, err := os.Stat(target); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("target mode changed: %v", err)
	}
	copies, err := filepath.Glob(target + ".broken-*")
	if err != nil || len(copies) != 1 {
		t.Fatalf("broken copies: %v %v", copies, err)
	}
	if b, err := os.ReadFile(copies[0]); err != nil || string(b) != broken {
		t.Fatalf("broken copy changed: %v", err)
	}
	if fi, err := os.Lstat(copies[0]); err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
		t.Fatalf("broken copy is not a 0600 regular file: %v", err)
	}
	if left := brokenCopies(t, dir); len(left) != 0 {
		t.Fatalf("copies next to the link: %v", left)
	}
}

// A link to a file that doesn't exist yet, in a folder that does: the save
// creates the file and keeps the link.
func TestSaveCreatesALinksMissingTarget(t *testing.T) {
	dir := t.TempDir()
	dotfiles := filepath.Join(dir, "dotfiles")
	if err := os.Mkdir(dotfiles, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ConfigFileName)
	// Relative, and through a second link, as dotfiles managers make them.
	if err := os.Symlink(filepath.Join("dotfiles", "dtc.json"), filepath.Join(dir, "hop")); err != nil {
		t.Skipf("can't make a symlink: %v", err)
	}
	if err := os.Symlink("hop", path); err != nil {
		t.Fatal(err)
	}
	cm := layeredManager(path, &Config{})
	if cm.userLoadErr != nil {
		t.Fatalf("load: %v", cm.userLoadErr)
	}
	if !cm.SetMTU(1400) {
		t.Fatal("save failed")
	}
	if fi, err := os.Lstat(path); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was replaced: %v", err)
	}
	target := filepath.Join(dotfiles, "dtc.json")
	if fi, err := os.Lstat(target); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("target not created: %v", err)
	}
	if got := readUserFile(t, path); got["mtu"] != float64(1400) {
		t.Fatalf("user file %v", got)
	}
	entries, _ := os.ReadDir(dotfiles)
	if len(entries) != 1 {
		t.Fatalf("dotfiles folder holds %v", entries)
	}
}

// A link into a folder that doesn't exist is left alone and the save
// refused.
func TestSaveRefusesADanglingLink(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ConfigFileName)
	if err := os.Symlink(filepath.Join(dir, "missing", "dtc.json"), path); err != nil {
		t.Skipf("can't make a symlink: %v", err)
	}
	cm := layeredManager(path, &Config{})
	if cm.SetMTU(1400) {
		t.Fatal("saved through a dangling link")
	}
	if fi, err := os.Lstat(path); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was replaced: %v", err)
	}
}

// userSettingsDisabled in a user file (older versions saved the merged
// config) neither locks the user out nor stays in the file.
func TestUserLayerUserSettingsDisabledIsIgnored(t *testing.T) {
	path := filepath.Join(t.TempDir(), ConfigFileName)
	if err := os.WriteFile(path, []byte(`{"userSettingsDisabled": true, "mtu": 1400}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cm := layeredManager(path, &Config{})
	if cm.GetUserSettingsDisabled() {
		t.Fatal("the user file locked settings")
	}
	if !cm.SetMTU(1300) {
		t.Fatal("save failed")
	}
	if got := readUserFile(t, path); got["userSettingsDisabled"] != nil || got["mtu"] != float64(1300) {
		t.Fatalf("user file %v", got)
	}
	// The machine's lock still holds.
	cm = layeredManager(path, &Config{UserSettingsDisabled: boolPtr(true)})
	if !cm.GetUserSettingsDisabled() {
		t.Fatal("machine lock lost")
	}
}

// Update applies its change to the config as it is under the lock, so
// changes made between two callers' reads aren't lost.
func TestUpdateKeepsOtherChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), ConfigFileName)
	cm := layeredManager(path, &Config{})
	if !cm.SetResourcesCollapsed(true) {
		t.Fatal("save failed")
	}
	if !cm.Update(func(cfg *Config) { cfg.DropEnabled = boolPtr(false) }) {
		t.Fatal("update failed")
	}
	if !cm.GetResourcesCollapsed() || cm.GetDropEnabled() {
		t.Fatalf("after Update: %+v", cm.config)
	}
}

func TestServerDNSThatIsNotAnIPIsIgnored(t *testing.T) {
	cm := &ConfigManager{config: &Config{PrimaryDNS: strPtr("9.9.9.9")}}
	for _, tc := range []struct {
		server          ClientSettings
		manages         bool
		primary, second string
	}{
		{ClientSettings{PrimaryDNS: "1.1.1.1", SecondaryDNS: "1.0.0.1"}, true, "1.1.1.1", "1.0.0.1"},
		{ClientSettings{PrimaryDNS: "dns.example"}, false, "9.9.9.9", ""},
		{ClientSettings{PrimaryDNS: "not an ip", SecondaryDNS: "2606:4700::1111"}, true, "", "2606:4700::1111"},
		{ClientSettings{PrimaryDNS: " 1.1.1.1"}, false, "9.9.9.9", ""},
	} {
		s := tc.server
		if got := s.ManagesUpstreamDNS(); got != tc.manages {
			t.Errorf("%+v: manages %v", s, got)
		}
		eff := cm.EffectiveSettings("", &s)
		if eff.PrimaryDNS != tc.primary || eff.SecondaryDNS != tc.second {
			t.Errorf("%+v: effective %q %q", s, eff.PrimaryDNS, eff.SecondaryDNS)
		}
	}
}
