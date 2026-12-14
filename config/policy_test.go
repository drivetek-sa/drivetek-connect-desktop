package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func boolPtr(b bool) *bool { return &b }
func intPtr(i int) *int    { return &i }

func TestMergeConfigMachinePolicyWins(t *testing.T) {
	machine := &Config{UserSettingsDisabled: boolPtr(true), MTU: intPtr(1300), AutoDownloadUpdatesEnabled: boolPtr(false)}
	user := &Config{
		MTU: intPtr(1400), DNSOverride: boolPtr(false), DropInbox: strPtr("x"),
		UserSettingsDisabled: boolPtr(false), AutoDownloadUpdatesEnabled: boolPtr(true),
		ResourcesCollapsed: boolPtr(true), OnboardingSeenWelcome: boolPtr(true),
		Orgs: map[string]OrgConfig{"a": {MTU: intPtr(1), ExitNodeResourceID: intPtr(7)}, "b": {MTU: intPtr(2)}},
	}
	m := mergeConfig(machine, user)
	if m.UserSettingsDisabled == nil || !*m.UserSettingsDisabled {
		t.Error("user turned userSettingsDisabled off")
	}
	if m.AutoDownloadUpdatesEnabled == nil || *m.AutoDownloadUpdatesEnabled {
		t.Error("user turned autoDownloadUpdatesEnabled on")
	}
	if *m.MTU != 1300 || m.DNSOverride != nil || m.DropInbox != nil {
		t.Errorf("user settings applied while locked: %+v", m)
	}
	if m.ResourcesCollapsed == nil || !*m.ResourcesCollapsed || m.OnboardingSeenWelcome == nil {
		t.Error("the user's own state was dropped")
	}
	if a := m.Orgs["a"]; a.MTU != nil || a.ExitNodeResourceID == nil || *a.ExitNodeResourceID != 7 {
		t.Errorf("org a: %+v", a)
	}
	if _, ok := m.Orgs["b"]; ok {
		t.Error("org b's settings applied while locked")
	}
	if user.MTU == nil || *user.MTU != 1400 || user.UserSettingsDisabled == nil {
		t.Error("mergeConfig changed its input")
	}

	// Not locked: the user's settings apply, but the machine's
	// autoDownloadUpdatesEnabled still wins.
	m = mergeConfig(&Config{MTU: intPtr(1300), AutoDownloadUpdatesEnabled: boolPtr(false)}, user)
	if *m.MTU != 1400 || m.DNSOverride == nil || *m.AutoDownloadUpdatesEnabled {
		t.Errorf("unlocked merge: %+v", m)
	}
	// Machine silent: the user's choice stands, but userSettingsDisabled is
	// the machine's alone.
	m = mergeConfig(&Config{}, user)
	if !*m.AutoDownloadUpdatesEnabled || m.UserSettingsDisabled != nil {
		t.Errorf("machine silent: %+v", m)
	}
	m = mergeConfig(&Config{}, &Config{UserSettingsDisabled: boolPtr(true)})
	if m.UserSettingsDisabled != nil {
		t.Error("the user file locked settings")
	}
}

func readUserFile(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestSaveWritesOnlyTheUserLayer(t *testing.T) {
	path := filepath.Join(t.TempDir(), ConfigFileName)
	machine := &Config{MTU: intPtr(1300), DNSOverride: boolPtr(true), DefaultServerURL: strPtr("https://corp.example"),
		Orgs: map[string]OrgConfig{"a": {MTU: intPtr(1300)}}}
	user := &Config{PrimaryDNS: strPtr("9.9.9.9")}
	cm := &ConfigManager{configPath: path, machine: machine, user: user, config: mergeConfig(machine, user)}

	cfg := cm.GetConfigCopy()
	cfg.DropEnabled = boolPtr(false)
	cfg.DNSOverride = boolPtr(true) // the machine's value: not the user's own
	if !cm.Save(cfg) {
		t.Fatal("save failed")
	}
	got := readUserFile(t, path)
	if len(got) != 2 || got["dropEnabled"] != false || got["primaryDNS"] != "9.9.9.9" {
		t.Fatalf("user file %v", got)
	}
	if cm.GetMTU() != 1300 || cm.GetDefaultServerURL() != "https://corp.example" {
		t.Fatal("machine values lost from the merged config")
	}

	// A later machine change takes effect, since it wasn't copied.
	cm.machine = &Config{MTU: intPtr(1350)}
	cm.config = mergeConfig(cm.machine, cm.user)
	if cm.GetMTU() != 1350 {
		t.Fatalf("MTU %d", cm.GetMTU())
	}

	// Values the user sets, and removes, are theirs.
	if !cm.SetMTU(1400) || !cm.SetPrimaryDNS("") {
		t.Fatal("set failed")
	}
	got = readUserFile(t, path)
	if got["mtu"] != float64(1400) || got["primaryDNS"] != nil {
		t.Fatalf("user file %v", got)
	}

	// Org sections are per key: only the user's change is written.
	cm.machine = machine
	cm.config = mergeConfig(machine, cm.user)
	if !cm.UpdateOrgConfig("a", OrgConfig{DNSTunnel: boolPtr(true)}) {
		t.Fatal("update failed")
	}
	got = readUserFile(t, path)
	org, _ := got["orgs"].(map[string]any)["a"].(map[string]any)
	if len(org) != 1 || org["dnsTunnel"] != true {
		t.Fatalf("org a in the user file: %v", got["orgs"])
	}
	if o := cm.GetOrgConfig("a"); o.MTU == nil || *o.MTU != 1300 || o.DNSTunnel == nil {
		t.Fatalf("merged org a: %+v", o)
	}

	if !cm.Clear() {
		t.Fatal("clear failed")
	}
	if got = readUserFile(t, path); len(got) != 0 {
		t.Fatalf("user file after Clear: %v", got)
	}
	if cm.GetMTU() != 1300 {
		t.Fatal("Clear lost the machine config")
	}
}

func TestSaveWhileLockedKeepsPolicy(t *testing.T) {
	path := filepath.Join(t.TempDir(), ConfigFileName)
	machine := &Config{UserSettingsDisabled: boolPtr(true)}
	user := &Config{MTU: intPtr(1400)}
	cm := &ConfigManager{configPath: path, machine: machine, user: user, config: mergeConfig(machine, user)}
	if !cm.SetResourcesCollapsed(true) {
		t.Fatal("save failed")
	}
	if cm.GetMTU() != DefaultMTU || !cm.GetUserSettingsDisabled() || !cm.GetResourcesCollapsed() {
		t.Fatalf("merged after save: %+v", cm.config)
	}
	if got := readUserFile(t, path); got["userSettingsDisabled"] != nil {
		t.Fatalf("machine policy copied into the user file: %v", got)
	}

	// Clear removes the settings the lock hides too, so they don't come
	// back when the machine lifts it.
	if !cm.Clear() {
		t.Fatal("clear failed")
	}
	if got := readUserFile(t, path); len(got) != 0 {
		t.Fatalf("user file after Clear: %v", got)
	}
	cm.machine = &Config{}
	cm.config = mergeConfig(cm.machine, cm.user)
	if cm.GetMTU() != DefaultMTU || cm.GetResourcesCollapsed() {
		t.Fatalf("merged after Clear and unlock: %+v", cm.config)
	}
}

func TestServerMTUOutOfRangeIsIgnored(t *testing.T) {
	cm := &ConfigManager{config: &Config{MTU: intPtr(1300)}}
	for mtu, want := range map[int]int{100: 1300, 575: 1300, 576: 576, 1400: 1400, 9000: 9000, 9001: 1300, 1 << 30: 1300, -1: 1300} {
		if got := cm.EffectiveSettings("", &ClientSettings{MTU: intPtr(mtu)}).MTU; got != want {
			t.Errorf("server MTU %d: got %d, want %d", mtu, got, want)
		}
	}
}
