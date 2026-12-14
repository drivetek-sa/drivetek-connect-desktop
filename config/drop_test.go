package config

import "testing"

// mergeConfig and copyConfig list fields by hand; a field missing from either
// is silently dropped.
func TestDropSettingsMergeAndCopy(t *testing.T) {
	off, inbox := false, "laptop"
	user := &Config{DropEnabled: &off, DropInbox: &inbox}

	merged := mergeConfig(&Config{}, user)
	if merged.DropEnabled == nil || *merged.DropEnabled || merged.DropInbox == nil || *merged.DropInbox != "laptop" {
		t.Fatalf("merge lost the Drop settings: %+v", merged)
	}
	copied := copyConfig(user)
	if copied.DropEnabled == nil || *copied.DropEnabled || copied.DropInbox == nil || *copied.DropInbox != "laptop" {
		t.Fatalf("copy lost the Drop settings: %+v", copied)
	}
	if copied.DropInbox == user.DropInbox {
		t.Fatal("copy shares the inbox pointer")
	}

	cm := &ConfigManager{config: &Config{}}
	if !cm.GetDropEnabled() || cm.GetDropInbox() != "" {
		t.Fatal("Drop should default to on with no inbox name set")
	}
	cm.config = user
	if cm.GetDropEnabled() || cm.GetDropInbox() != "laptop" {
		t.Fatal("getters ignore the settings")
	}
}
