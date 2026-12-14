package ui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/t1nk333r/drivetek-connect-desktop/config"
)

func readSettingsFile(t *testing.T) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(config.UserDataDir(), config.ConfigFileName))
	if os.IsNotExist(err) {
		return map[string]any{}
	}
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]any{}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// Saving the form writes only what it changes: values left alone aren't
// pinned in the user file, where a later machine config change couldn't
// reach them.
func TestApplySettingsSavesOnlyChanges(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	old := configManager
	configManager = config.NewConfigManager()
	defer func() { configManager = old }()

	if res := applySettings(currentSettings()); res.Error != "" {
		t.Fatalf("unchanged form: %s %s", res.Field, res.Error)
	}
	if got := readSettingsFile(t); len(got) != 0 {
		t.Fatalf("unchanged form wrote %v", got)
	}

	form := currentSettings()
	form.ShowResources = !form.ShowResources
	if res := applySettings(form); res.Error != "" {
		t.Fatalf("changed form: %s %s", res.Field, res.Error)
	}
	if got := readSettingsFile(t); len(got) != 1 || got["showResourcesInMenu"] != form.ShowResources {
		t.Fatalf("changed form wrote %v", got)
	}
}
